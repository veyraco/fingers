package server

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	enginev1 "github.com/veyraco/fingers/gen/veyra/fingers/engine/v1"
	"github.com/veyraco/fingers/gen/veyra/fingers/engine/v1/enginev1connect"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

func wakeRequest() *enginev1.WakeRequest {
	return &enginev1.WakeRequest{
		OrganizationId: testOrg[:], RunId: testRun[:], RunShard: uint32(core.ShardOf(testRun, testShards)),
		Reason: enginev1.WakeReason_WAKE_REASON_PLACED,
	}
}

func callRequest() *enginev1.ExternalToolCallRequest {
	return &enginev1.ExternalToolCallRequest{
		OrganizationId: testOrg[:], RunId: testRun[:], Origin: enginev1.CallOrigin_CALL_ORIGIN_SDK_LOOP, StartId: "start-1",
		ExternalCallId: "call-1", Tool: "read", Arguments: []byte(`{}`),
	}
}

func mirrorRequest() *enginev1.MirrorSessionRequest {
	return &enginev1.MirrorSessionRequest{OrganizationId: testOrg[:], RunId: testRun[:], StartId: "start-1", Sequence: 1}
}

func endRequest() *enginev1.EndExternalLoopRequest {
	return &enginev1.EndExternalLoopRequest{
		OrganizationId: testOrg[:], RunId: testRun[:], StartId: "start-1", Outcome: enginev1.ExternalOutcome_EXTERNAL_OUTCOME_FINISHED,
	}
}

// operations calls each operation with a good request.
var operations = map[string]func(context.Context, enginev1connect.EngineServiceClient) error{
	"Wake": func(ctx context.Context, c enginev1connect.EngineServiceClient) error {
		_, err := c.Wake(ctx, connect.NewRequest(wakeRequest()))
		return err
	},
	"ExternalToolCall": func(ctx context.Context, c enginev1connect.EngineServiceClient) error {
		_, err := c.ExternalToolCall(ctx, connect.NewRequest(callRequest()))
		return err
	},
	"MirrorSession": func(ctx context.Context, c enginev1connect.EngineServiceClient) error {
		_, err := c.MirrorSession(ctx, connect.NewRequest(mirrorRequest()))
		return err
	},
	"EndExternalLoop": func(ctx context.Context, c enginev1connect.EngineServiceClient) error {
		_, err := c.EndExternalLoop(ctx, connect.NewRequest(endRequest()))
		return err
	},
	"Describe": func(ctx context.Context, c enginev1connect.EngineServiceClient) error {
		_, err := c.Describe(ctx, connect.NewRequest(&enginev1.DescribeRequest{}))
		return err
	},
}

// TestCallers: each operation is open to one role, and a refused caller reaches nothing behind it. An error of the check counts
// more than the role beside it, and without a check nobody is known.
func TestCallers(t *testing.T) {
	open := map[string]Role{
		"Wake": RolePlacer, "ExternalToolCall": RoleRunDoor, "MirrorSession": RoleRunDoor, "EndExternalLoop": RoleRunDoor,
		"Describe": RoleOperator,
	}
	methods := enginev1.File_veyra_fingers_engine_v1_engine_proto.Services().ByName("EngineService").Methods()
	if methods.Len() != len(open) {
		t.Fatalf("the service has %d operations and this test %d", methods.Len(), len(open))
	}
	for name, call := range operations {
		for _, role := range []Role{RoleNone, RolePlacer, RoleRunDoor, RoleOperator, 200} {
			r := newRig()
			err := call(t.Context(), r.client(t, role))
			switch {
			case role == open[name]:
				if err != nil {
					t.Errorf("%s refuses its caller: %v", name, err)
				}
				continue
			case role == RoleNone && connect.CodeOf(err) != connect.CodeUnauthenticated:
				t.Errorf("%s without an identity: %v", name, err)
			case role != RoleNone && connect.CodeOf(err) != connect.CodePermissionDenied:
				t.Errorf("%s from role %d: %v", name, role, err)
			}
			if len(r.wakes)+r.external > 0 {
				t.Errorf("%s from role %d reached the engine", name, role)
			}
		}
		for why, identify := range map[string]Identify{
			"an error beside the role": func(*http.Request) (Role, error) { return open[name], errPrivate },
			"no check":                 nil,
		} {
			r := newRig()
			if err := call(t.Context(), r.clientOf(t, identify)); connect.CodeOf(err) != connect.CodeUnauthenticated {
				t.Errorf("%s with %s: %v", name, why, err)
			}
			if len(r.wakes)+r.external > 0 {
				t.Errorf("%s with %s reached the engine", name, why)
			}
		}
	}
}

// TestWake: the answer says what the engine did, and where the run is when it is not here.
func TestWake(t *testing.T) {
	other := runstate.Lease{Copy: otherCopy, Address: "http://other.example"}
	shard := core.ShardOf(testRun, testShards)
	for name, c := range map[string]struct {
		set    func(*rig)
		status enginev1.WakeStatus
		holder string
		epoch  uint32
	}{
		"here": {func(r *rig) { r.fences[shard] = 4 }, enginev1.WakeStatus_WAKE_STATUS_ACCEPTED, "", 4},
		"no room": {
			func(r *rig) { r.fences[shard], r.status = 4, engine.WakeOverCapacity }, enginev1.WakeStatus_WAKE_STATUS_OVER_CAPACITY, "", 4,
		},
		// The engine says that a shard leaves also when it never was here.
		"another copy holds it": {
			func(r *rig) { r.status, r.leaving, r.holder = engine.WakeNotHolder, true, other },
			enginev1.WakeStatus_WAKE_STATUS_NOT_HOLDER, other.Address, 5,
		},
		"the shard leaves": {
			func(r *rig) {
				r.fences[shard], r.status, r.leaving, r.holder = 4, engine.WakeNotHolder, true, runstate.Lease{Copy: ownCopy, Address: "http://own.example"}
			},
			enginev1.WakeStatus_WAKE_STATUS_DRAINING, "", 0,
		},
		"the own row is still there": {
			func(r *rig) {
				r.status, r.holder = engine.WakeNotHolder, runstate.Lease{Copy: ownCopy, Address: "http://own.example"}
			},
			enginev1.WakeStatus_WAKE_STATUS_NOT_HOLDER, "", 5,
		},
		"the store does not answer": {
			func(r *rig) { r.status, r.holder, r.holderErr = engine.WakeNotHolder, other, errPrivate },
			enginev1.WakeStatus_WAKE_STATUS_NOT_HOLDER, "", 0,
		},
	} {
		r := newRig()
		c.set(r)
		client := r.client(t, RolePlacer)
		for range 2 { // a wake that comes twice gets the same answer
			res, err := client.Wake(t.Context(), connect.NewRequest(wakeRequest()))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if m := res.Msg; m.GetStatus() != c.status || m.GetHolderAddress() != c.holder || m.GetEpoch() != c.epoch {
				t.Errorf("%s: got %v", name, m)
			}
		}
		if !slices.Equal(r.wakes, []engine.WakeReason{engine.WakePlaced, engine.WakePlaced}) {
			t.Errorf("%s: the engine got %v", name, r.wakes)
		}
	}
}

// TestBadRequests: a request without the right form never reaches the engine.
func TestBadRequests(t *testing.T) {
	r := newRig()
	placer, door := r.client(t, RolePlacer), r.client(t, RoleRunDoor)
	key := core.ToolKey{Org: testOrg, Run: testRun}.Bytes()
	otherOrg := core.ToolKey{Org: core.OrgID{8}, Run: testRun}.Bytes()
	otherRun := core.ToolKey{Org: testOrg, Run: core.RunID{8}}.Bytes()
	script := func(q *enginev1.ExternalToolCallRequest, parent []byte) {
		q.Origin, q.StartId, q.ParentKey = enginev1.CallOrigin_CALL_ORIGIN_SANDBOX_SCRIPT, "", parent
	}
	check := func(name string, err error) {
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, spoil := range map[string]func(*enginev1.WakeRequest){
		"no organization":    func(q *enginev1.WakeRequest) { q.OrganizationId = nil },
		"an empty id":        func(q *enginev1.WakeRequest) { q.RunId = make([]byte, 16) },
		"a long id":          func(q *enginev1.WakeRequest) { q.RunId = make([]byte, 17) },
		"a shard past 65535": func(q *enginev1.WakeRequest) { q.RunShard += 1 << 16 },
		"no reason":          func(q *enginev1.WakeRequest) { q.Reason = 0 },
		"unknown reason":     func(q *enginev1.WakeRequest) { q.Reason = 4 },
		"a reason past 255":  func(q *enginev1.WakeRequest) { q.Reason = 257 },
	} {
		q := wakeRequest()
		spoil(q)
		_, err := placer.Wake(t.Context(), connect.NewRequest(q))
		check(name, err)
	}
	for name, spoil := range map[string]func(*enginev1.ExternalToolCallRequest){
		"no origin":              func(q *enginev1.ExternalToolCallRequest) { q.Origin = 0 },
		"the engine's origin":    func(q *enginev1.ExternalToolCallRequest) { q.Origin = enginev1.CallOrigin_CALL_ORIGIN_ENGINE_LOOP },
		"a loop without a start": func(q *enginev1.ExternalToolCallRequest) { q.StartId = "" },
		"a loop with a parent":   func(q *enginev1.ExternalToolCallRequest) { q.ParentKey = key[:] },
		"a script with a start": func(q *enginev1.ExternalToolCallRequest) {
			q.Origin, q.ParentKey = enginev1.CallOrigin_CALL_ORIGIN_SANDBOX_SCRIPT, key[:]
		},
		"a script without a parent": func(q *enginev1.ExternalToolCallRequest) {
			q.Origin, q.StartId = enginev1.CallOrigin_CALL_ORIGIN_SANDBOX_SCRIPT, ""
		},
		"a script of another organization": func(q *enginev1.ExternalToolCallRequest) { script(q, otherOrg[:]) },
		"a script of another run":          func(q *enginev1.ExternalToolCallRequest) { script(q, otherRun[:]) },
		"no call id":                       func(q *enginev1.ExternalToolCallRequest) { q.ExternalCallId = "" },
		"no tool":                          func(q *enginev1.ExternalToolCallRequest) { q.Tool = "" },
		"arguments not in JSON":            func(q *enginev1.ExternalToolCallRequest) { q.Arguments = []byte("{") },
	} {
		q := callRequest()
		spoil(q)
		_, err := door.ExternalToolCall(t.Context(), connect.NewRequest(q))
		check(name, err)
	}
	batch := mirrorRequest()
	batch.Sequence = 0
	_, err := door.MirrorSession(t.Context(), connect.NewRequest(batch))
	check("a batch without a number", err)
	end := endRequest()
	end.Outcome = 0
	_, err = door.EndExternalLoop(t.Context(), connect.NewRequest(end))
	check("an end without an outcome", err)
	if len(r.wakes)+r.external > 0 {
		t.Error("a bad request reached the engine")
	}
	good := callRequest()
	script(good, key[:])
	if _, err := door.ExternalToolCall(t.Context(), connect.NewRequest(good)); err != nil {
		t.Errorf("a script that names a call of its own run: %v", err)
	}
	want := engine.ScriptToolCall{
		ID: "call-1", Tool: good.GetTool(), Arguments: good.GetArguments(), Parent: core.ToolKey{Org: testOrg, Run: testRun},
	}
	if r.external != 0 || len(r.scripted) != 1 || !reflect.DeepEqual(r.scripted[0], want) {
		t.Errorf("the engine got %+v, and %d requests of a loop", r.scripted, r.external)
	}
}

// TestGap: a batch behind a gap is an answer with the number of the last stored batch, not an error, and nothing is logged.
func TestGap(t *testing.T) {
	r := newRig()
	r.accepts = 3
	batch := mirrorRequest()
	batch.Sequence = 5
	answer, err := r.client(t, RoleRunDoor).MirrorSession(t.Context(), connect.NewRequest(batch))
	if err != nil {
		t.Fatal(err)
	}
	if n := answer.Msg.GetAcceptedSequence(); n != 3 || len(r.logs) != 0 {
		t.Errorf("the answer is %d, and the log says %q", n, r.logs)
	}
}

// TestErrorCodes: the worker of an external loop does something else after each of the three errors, so each has its code; and
// the text of an unknown error goes neither to the caller nor into the log.
func TestErrorCodes(t *testing.T) {
	for _, c := range []struct {
		err  error
		code connect.Code
	}{
		{engine.ErrOldStart, connect.CodeFailedPrecondition}, {engine.ErrNoLoop, connect.CodeUnavailable},
		{engine.ErrLost, connect.CodeAborted}, {engine.ErrNotBuilt, connect.CodeUnimplemented}, {errPrivate, connect.CodeInternal},
		{engine.ErrNoCommand, connect.CodeUnavailable},
	} {
		for _, name := range []string{"ExternalToolCall", "MirrorSession", "EndExternalLoop"} {
			r := newRig()
			r.err = fmt.Errorf("%w: %w", errPrivate, c.err)
			err := operations[name](t.Context(), r.client(t, RoleRunDoor))
			if connect.CodeOf(err) != c.code {
				t.Errorf("%s after %v: %v", name, c.err, err)
			}
			if said := fmt.Sprint(err, r.logs); strings.Contains(said, "letter") {
				t.Errorf("%s tells what somebody wrote: %s", name, said)
			}
			if logged := len(r.logs) == 1; logged != (c.err == errPrivate) {
				t.Errorf("%s after %v logs %q", name, c.err, r.logs)
			}
		}
	}
}

// TestScriptAnswers: a call of a script keeps the codes of the errors, and its result crosses the wire as one of a loop does.
func TestScriptAnswers(t *testing.T) {
	request := func() *enginev1.ExternalToolCallRequest {
		q := callRequest()
		q.Origin, q.StartId = enginev1.CallOrigin_CALL_ORIGIN_SANDBOX_SCRIPT, ""
		key := core.ToolKey{Org: testOrg, Run: testRun}.Bytes()
		q.ParentKey = key[:]
		return q
	}
	for _, c := range []struct {
		err  error
		code connect.Code
	}{
		{engine.ErrNoCommand, connect.CodeUnavailable}, {engine.ErrLost, connect.CodeAborted},
		{engine.ErrNotBuilt, connect.CodeUnimplemented}, {errPrivate, connect.CodeInternal},
	} {
		r := newRig()
		r.err = fmt.Errorf("%w: %w", errPrivate, c.err)
		_, err := r.client(t, RoleRunDoor).ExternalToolCall(t.Context(), connect.NewRequest(request()))
		if connect.CodeOf(err) != c.code || strings.Contains(fmt.Sprint(err, r.logs), "letter") {
			t.Errorf("after %v: %v, the log %q", c.err, err, r.logs)
		}
	}
	r := newRig()
	r.result = engine.ExternalResult{Stop: true, Result: port.ToolResult{
		Status: port.ToolOK, Label: port.LabelOutsideContent, Truncated: true, Body: []byte("seen"),
	}}
	res, err := r.client(t, RoleRunDoor).ExternalToolCall(t.Context(), connect.NewRequest(request()))
	if err != nil {
		t.Fatal(err)
	}
	m := res.Msg
	if !m.GetStop() || !m.GetTruncated() || string(m.GetResult()) != "seen" ||
		uint8(m.GetStatus()) != uint8(port.ToolOK) || uint8(m.GetLabel()) != uint8(port.LabelOutsideContent) {
		t.Errorf("got %v", m)
	}
}

// TestResults: a result crosses the wire as it is, and a picture leaves a text in its place.
func TestResults(t *testing.T) {
	r := newRig()
	r.result = engine.ExternalResult{Stop: true, Result: port.ToolResult{
		Status: port.ToolOK, Label: port.LabelOutsideContent, Truncated: true, Content: []dialect.ContentPart{
			{Kind: dialect.ContentText, Text: []byte("before")},
			{Kind: dialect.ContentImage, Image: dialect.ImageRef{MediaType: "image/png", Data: []byte("PNG")}},
		},
	}}
	res, err := r.client(t, RoleRunDoor).ExternalToolCall(t.Context(), connect.NewRequest(callRequest()))
	if err != nil {
		t.Fatal(err)
	}
	m := res.Msg
	if !m.GetStop() || !m.GetTruncated() || uint8(m.GetStatus()) != uint8(port.ToolOK) || uint8(m.GetLabel()) != uint8(port.LabelOutsideContent) {
		t.Errorf("got %v", m)
	}
	if text := string(m.GetResult()); !strings.HasPrefix(text, "before\n\n") || len(text) < len("before\n\n")+10 || strings.Contains(text, "PNG") {
		t.Errorf("the text is %q", text)
	}
}

// TestDescribe: the answer has the shards with their epochs and the runs by what they do.
func TestDescribe(t *testing.T) {
	r := newRig()
	r.fences[2], r.fences[7] = 11, 12
	res, err := r.client(t, RoleOperator).Describe(t.Context(), connect.NewRequest(&enginev1.DescribeRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	m := res.Msg
	if len(m.GetShards()) != 2 || m.GetShards()[1].GetRunShard() != 7 || m.GetShards()[1].GetEpoch() != 12 ||
		m.GetRunsByState()["model"] != 2 || string(m.GetCopyId()) != string(ownCopy[:]) || m.GetContractVersion() != runstate.ContractVersion {
		t.Errorf("got %v", m)
	}
}

// TestAWakeForAnOlderRun: the number of run shards is 8, and the run was admitted when it was 4.
func TestAWakeForAnOlderRun(t *testing.T) {
	old := core.ShardOf(testRun, testShards/2)
	if old == core.ShardOf(testRun, testShards) {
		t.Fatal("the run of the test stands in the same shard under both numbers")
	}
	r := newRig()
	r.fences[old] = 4
	q := wakeRequest()
	q.RunShard = uint32(old)
	res, err := r.client(t, RolePlacer).Wake(t.Context(), connect.NewRequest(q))
	if err != nil {
		t.Fatal(err)
	}
	if m := res.Msg; m.GetStatus() != enginev1.WakeStatus_WAKE_STATUS_ACCEPTED || m.GetEpoch() != 4 {
		t.Errorf("got %v", m)
	}
	if !slices.Equal(r.woken, []core.RunShard{old}) {
		t.Errorf("the engine got the shards %v, want the one of the call", r.woken)
	}
}
