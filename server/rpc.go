package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"

	"connectrpc.com/connect"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	enginev1 "github.com/veyraco/fingers/gen/veyra/fingers/engine/v1"
	"github.com/veyraco/fingers/gen/veyra/fingers/engine/v1/enginev1connect"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// maxRequest is the largest request that is read: guess. An entry of the journal is at most 1 MiB, and so is what a call or a
// batch can leave there.
const maxRequest = 4 << 20

// Handler serves EngineService. identify says who sent a request; without it nobody may call anything.
func (s *Server) Handler(identify Identify) http.Handler {
	if identify == nil {
		identify = func(*http.Request) (Role, error) { return RoleNone, nil }
	}
	path, handler := enginev1connect.NewEngineServiceHandler(service{s: s},
		connect.WithInterceptors(connect.UnaryInterceptorFunc(onlyRoles)), connect.WithReadMaxBytes(maxRequest))
	mux := http.NewServeMux()
	mux.Handle(path, withRole(identify, handler))
	return mux
}

// service carries the operations over to the engine: it checks the form of a request, and gives errors their codes.
type service struct{ s *Server }

var _ enginev1connect.EngineServiceHandler = service{}

// Wake implements EngineService. It asks the engine and returns: the work itself is done by a task of the run. Only when the
// copy does not hold the shard the run store is asked, for the address of the copy that does.
func (v service) Wake(ctx context.Context, req *connect.Request[enginev1.WakeRequest]) (*connect.Response[enginev1.WakeResponse], error) {
	in := req.Msg
	org, run, err := ids(in.GetOrganizationId(), in.GetRunId())
	if err != nil {
		return nil, err
	}
	// The shard is the one that the run's row holds, as the caller read it there. It is not computed again: the number of
	// shards can be larger than it was when the run was admitted.
	if in.GetRunShard() > math.MaxUint16 {
		return nil, invalid("run_shard is not a run shard")
	}
	shard := core.RunShard(in.GetRunShard())
	why := engine.WakeReason(in.GetReason())
	if in.GetReason() < enginev1.WakeReason_WAKE_REASON_PLACED || in.GetReason() > enginev1.WakeReason_WAKE_REASON_SIGNAL {
		return nil, invalid("unknown reason")
	}
	out := &enginev1.WakeResponse{Status: enginev1.WakeStatus(v.s.d.Engine.Wake(org, run, shard, why))}
	if out.Status != enginev1.WakeStatus_WAKE_STATUS_NOT_HOLDER {
		if fence, ok := v.s.d.Keeper.Fence(shard); ok {
			out.Epoch = uint32(fence.Epoch)
		}
		return connect.NewResponse(out), nil
	}
	// Leaving is also true of a shard that was never here; the keeper knows the difference.
	if _, held := v.s.d.Keeper.Fence(shard); held && v.s.d.Engine.Leaving(shard) {
		out.Status = enginev1.WakeStatus_WAKE_STATUS_DRAINING
		return connect.NewResponse(out), nil
	}
	lease, epoch, err := v.s.holder(ctx, shard)
	if err != nil { // the address only saves time: the caller, or the sweep of the holder, finds the run without it
		v.s.d.Log("holder of a shard", err)
		return connect.NewResponse(out), nil
	}
	out.Epoch = uint32(epoch)
	if lease.Copy != v.s.d.Copy { // the own row can still be there right after the shard was lost
		out.HolderAddress = lease.Address
	}
	return connect.NewResponse(out), nil
}

// ExternalToolCall implements EngineService.
func (v service) ExternalToolCall(ctx context.Context, req *connect.Request[enginev1.ExternalToolCallRequest]) (*connect.Response[enginev1.ExternalToolCallResponse], error) {
	in := req.Msg
	org, run, err := ids(in.GetOrganizationId(), in.GetRunId())
	if err != nil {
		return nil, err
	}
	var parent core.ToolKey
	switch in.GetOrigin() {
	case enginev1.CallOrigin_CALL_ORIGIN_SDK_LOOP:
		if in.GetStartId() == "" || len(in.GetParentKey()) > 0 {
			return nil, invalid("a call of a loop has a start_id and no parent_key")
		}
	case enginev1.CallOrigin_CALL_ORIGIN_SANDBOX_SCRIPT:
		key, err := core.ToolKeyFromBytes(in.GetParentKey())
		if err != nil || in.GetStartId() != "" {
			return nil, invalid("a call of a script has a parent_key and no start_id")
		}
		if key.Org != org || key.Run != run {
			return nil, invalid("parent_key is a call of another run")
		}
		parent = key
	default:
		return nil, invalid("unknown origin")
	}
	if in.GetExternalCallId() == "" || in.GetTool() == "" {
		return nil, invalid("a call needs its id and a tool")
	}
	if !json.Valid(in.GetArguments()) {
		return nil, invalid("the arguments are not JSON")
	}
	_ = parent
	out, err := v.s.d.Engine.ExternalToolCall(ctx, org, run, engine.ExternalCall{
		Origin: port.CallOrigin(in.GetOrigin()), StartID: in.GetStartId(), ID: in.GetExternalCallId(), Tool: in.GetTool(),
		Arguments: in.GetArguments(), Parent: core.ToolKey{},
	})
	if err != nil {
		return nil, v.failed("external tool call", err)
	}
	return connect.NewResponse(&enginev1.ExternalToolCallResponse{
		Status: enginev1.ToolStatus(out.Result.Status), Result: textOf(out.Result), Label: enginev1.TrustLabel(out.Result.Label),
		Truncated: out.Result.Truncated, Stop: out.Stop,
	}), nil
}

// textOf is a result for a caller that takes bytes only. In the place of a picture stands the text that the engine uses for a
// loop that takes no pictures.
func textOf(r port.ToolResult) []byte {
	if len(r.Content) == 0 {
		return r.Body
	}
	var parts [][]byte
	for _, p := range r.Content {
		if p.Kind == dialect.ContentImage {
			p.Text = []byte(texts.Get("engine/session_image_missing.txt"))
		}
		parts = append(parts, p.Text)
	}
	return bytes.Join(parts, []byte("\n\n"))
}

// MirrorSession implements EngineService.
func (v service) MirrorSession(ctx context.Context, req *connect.Request[enginev1.MirrorSessionRequest]) (*connect.Response[enginev1.MirrorSessionResponse], error) {
	in := req.Msg
	org, run, err := ids(in.GetOrganizationId(), in.GetRunId())
	if err != nil {
		return nil, err
	}
	if in.GetStartId() == "" || in.GetSequence() == 0 {
		return nil, invalid("a batch needs a start_id and a number from 1 on")
	}
	accepted, err := v.s.d.Engine.MirrorSession(ctx, org, run, engine.ExternalBatch{
		StartID: in.GetStartId(), Sequence: in.GetSequence(), Entries: in.GetEntries(), DroppedBefore: in.GetDroppedBefore(),
		OpenCallIDs: in.GetOpenCallIds(),
	})
	if err != nil {
		return nil, v.failed("mirrored batch", err)
	}
	return connect.NewResponse(&enginev1.MirrorSessionResponse{AcceptedSequence: accepted}), nil
}

// EndExternalLoop implements EngineService.
func (v service) EndExternalLoop(ctx context.Context, req *connect.Request[enginev1.EndExternalLoopRequest]) (*connect.Response[enginev1.EndExternalLoopResponse], error) {
	in := req.Msg
	org, run, err := ids(in.GetOrganizationId(), in.GetRunId())
	if err != nil {
		return nil, err
	}
	if in.GetStartId() == "" {
		return nil, invalid("the end of a loop needs its start_id")
	}
	if in.GetOutcome() < enginev1.ExternalOutcome_EXTERNAL_OUTCOME_FINISHED || in.GetOutcome() > enginev1.ExternalOutcome_EXTERNAL_OUTCOME_FAILED {
		return nil, invalid("unknown outcome")
	}
	if err := v.s.d.Engine.EndExternalLoop(ctx, org, run, engine.ExternalOutcome{
		StartID: in.GetStartId(), Kind: uint8(in.GetOutcome()), FinalText: in.GetFinalText(), Turns: in.GetTurns(),
	}); err != nil {
		return nil, v.failed("end of an external loop", err)
	}
	return connect.NewResponse(&enginev1.EndExternalLoopResponse{}), nil
}

// Describe implements EngineService. It reads memory only.
func (v service) Describe(context.Context, *connect.Request[enginev1.DescribeRequest]) (*connect.Response[enginev1.DescribeResponse], error) {
	d := v.s.d
	_, memory, draining := d.Engine.Load()
	out := &enginev1.DescribeResponse{
		CopyId: d.Copy[:], Zone: d.Zone, RunsByState: map[string]uint32{}, MemoryFraction: float32(memory),
		Draining: draining || v.s.isDraining(), Version: d.Version, ContractVersion: runstate.ContractVersion,
	}
	for shard := range d.Shards {
		if fence, ok := d.Keeper.Fence(core.RunShard(shard)); ok {
			out.Shards = append(out.Shards, &enginev1.HeldShard{RunShard: uint32(shard), Epoch: uint32(fence.Epoch)})
		}
	}
	for phase, n := range d.Engine.Stats().Phases {
		out.RunsByState[phase] = uint32(n)
	}
	return connect.NewResponse(out), nil
}

// ids reads the two ids that every request about a run has.
func ids(org, run []byte) (o core.OrgID, r core.RunID, err error) {
	if len(org) != len(o) || len(run) != len(r) {
		return o, r, invalid("an id has 16 bytes")
	}
	copy(o[:], org)
	copy(r[:], run)
	if o.IsZero() || r.IsZero() {
		return o, r, invalid("an id is empty")
	}
	return o, r, nil
}

func invalid(why string) error { return connect.NewError(connect.CodeInvalidArgument, errors.New(why)) }

// failed gives an error of the engine its code. The three errors of an external loop have a code each, because the worker does
// something else after each of them (docs/architecture/external-loop.md):
//
//	ErrOldStart  failed_precondition  the loop ends without a report, and nothing is sent again
//	ErrNoLoop    unavailable          the same request is sent again, here
//	ErrLost      aborted              the same request is sent again, to the holder of the run
//	ErrNoCommand unavailable          sent again while the command runs
//
// The text of any other error can hold what a tool or a person wrote, so only its type is logged.
func (v service) failed(what string, err error) error {
	for _, known := range [...]struct {
		err  error
		code connect.Code
	}{
		{engine.ErrOldStart, connect.CodeFailedPrecondition}, {engine.ErrNoLoop, connect.CodeUnavailable},
		{engine.ErrLost, connect.CodeAborted}, {engine.ErrNotBuilt, connect.CodeUnimplemented},
		{engine.ErrNoCommand, connect.CodeUnavailable},
		{context.Canceled, connect.CodeCanceled}, {context.DeadlineExceeded, connect.CodeDeadlineExceeded},
	} {
		if errors.Is(err, known.err) {
			return connect.NewError(known.code, known.err)
		}
	}
	v.s.d.Log(what, fmt.Errorf("an error of type %T", err))
	return connect.NewError(connect.CodeInternal, errors.New("the engine could not do this"))
}
