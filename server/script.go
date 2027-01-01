package server

import (
	"context"
	"encoding/json"

	"connectrpc.com/connect"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	enginev1 "github.com/veyraco/fingers/gen/veyra/fingers/engine/v1"
	"github.com/veyraco/fingers/port"
)

// scriptToolCall serves a tool call of the code that runs in a sandbox (TL18).
//
// Invariants: the request names the command whose code asks in parent_key, a call of the organization and the run of the
// request, and no start_id. A request without that form never reaches the engine.
func (v service) scriptToolCall(
	ctx context.Context, org core.OrgID, run core.RunID, in *enginev1.ExternalToolCallRequest,
) (*connect.Response[enginev1.ExternalToolCallResponse], error) {
	parent, err := core.ToolKeyFromBytes(in.GetParentKey())
	if in.GetStartId() != "" {
		return nil, invalid("a call of a script has a parent_key and no start_id")
	}
	if err == nil && (parent.Org != org || parent.Run != run) {
		return nil, invalid("parent_key is a call of another run")
	}
	if err := callForm(in); err != nil {
		return nil, err
	}
	out, err := v.s.d.Engine.ScriptToolCall(ctx, org, run, engine.ScriptToolCall{
		ID: in.GetExternalCallId(), Tool: in.GetTool(), Arguments: in.GetArguments(), Parent: parent,
	})
	if err != nil {
		return nil, v.failed("script tool call", err)
	}
	return callAnswer(out.Result, out.Stop), nil
}

// callForm checks what every tool call has.
func callForm(in *enginev1.ExternalToolCallRequest) error {
	if in.GetExternalCallId() == "" || in.GetTool() == "" {
		return invalid("a call needs its id and a tool")
	}
	if !json.Valid(in.GetArguments()) {
		return invalid("the arguments are not JSON")
	}
	return nil
}

// callAnswer is the result of a tool call as it crosses the wire.
func callAnswer(r port.ToolResult, stop bool) *connect.Response[enginev1.ExternalToolCallResponse] {
	return connect.NewResponse(&enginev1.ExternalToolCallResponse{
		Status: enginev1.ToolStatus(r.Status), Result: textOf(r), Label: enginev1.TrustLabel(r.Label),
		Truncated: r.Truncated, Stop: stop,
	})
}
