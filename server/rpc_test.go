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

// callRequest is the good request of a script: it names a call of its own run.
func callRequest() *enginev1.ExternalToolCallRequest {
	key := core.ToolKey{Org: testOrg, Run: testRun}.Bytes()
	return &enginev1.ExternalToolCallRequest{
		OrganizationId: testOrg[:], RunId: testRun[:], Origin: enginev1.CallOrigin_CALL_ORIGIN_SANDBOX_SCRIPT, ParentKey: key[:],
		ExternalCallId: "call-1", Tool: "read", Arguments: []byte(`{}`),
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
	"Describe": func(ctx context.Context, c enginev1connect.EngineServiceClient) error {
		_, err := c.Describe(ctx, connect.NewRequest(&enginev1.DescribeRequest{}))
		return err
	},
}

// TestCallers: each operation is open to one role, and a refused caller reaches nothing behind it. An error of the check counts
// more than the role beside it, and without a check nobody is known.
func TestCallers(t *testing.T) {
	open := map[string]Role{
		"Wake": RolePlacer, "ExternalToolCall": RoleRunDoor,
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
			if len(r.wakes)+len(r.scripted) > 0 {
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
			if len(r.wakes)+len(r.scripted) > 0 {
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
		"no origin":           func(q *enginev1.ExternalToolCallRequest) { q.Origin = 0 },
		"the engine's origin": func(q *enginev1.ExternalToolCallRequest) { q.Origin = enginev1.CallOrigin_CALL_ORIGIN_ENGINE_LOOP },
		"the loop of a provider's SDK": func(q *enginev1.ExternalToolCallRequest) {
			q.Origin, q.ParentKey = enginev1.CallOrigin_CALL_ORIGIN_SDK_LOOP, nil
		},
		"a loop that names a parent":       func(q *enginev1.ExternalToolCallRequest) { q.Origin = enginev1.CallOrigin_CALL_ORIGIN_SDK_LOOP },
		"a script without a parent":        func(q *enginev1.ExternalToolCallRequest) { q.ParentKey = nil },
		"a script of another organization": func(q *enginev1.ExternalToolCallRequest) { q.ParentKey = otherOrg[:] },
		"a script of another run":          func(q *enginev1.ExternalToolCallRequest) { q.ParentKey = otherRun[:] },
		"no call id":                       func(q *enginev1.ExternalToolCallRequest) { q.ExternalCallId = "" },
		"no tool":                          func(q *enginev1.ExternalToolCallRequest) { q.Tool = "" },
		"arguments not in JSON":            func(q *enginev1.ExternalToolCallRequest) { q.Arguments = []byte("{") },
	} {
		q := callRequest()
		spoil(q)
		_, err := door.ExternalToolCall(t.Context(), connect.NewRequest(q))
		check(name, err)
	}
	if len(r.wakes)+len(r.scripted) > 0 {
		t.Error("a bad request reached the engine")
	}
	good := callRequest()
	if _, err := door.ExternalToolCall(t.Context(), connect.NewRequest(good)); err != nil {
		t.Errorf("a script that names a call of its own run: %v", err)
	}
	want := engine.ScriptToolCall{
		ID: "call-1", Tool: good.GetTool(), Arguments: good.GetArguments(), Parent: core.ToolKey{Org: testOrg, Run: testRun},
	}
	if len(r.scripted) != 1 || !reflect.DeepEqual(r.scripted[0], want) {
		t.Errorf("the engine got %+v", r.scripted)
	}
}

// TestErrorCodes: the caller does something else after each error, so each has its code; and the text of an unknown error goes
// neither to the caller nor into the log.
func TestErrorCodes(t *testing.T) {
	for _, c := range []struct {
		err  error
		code connect.Code
	}{
		{engine.ErrNoCommand, connect.CodeUnavailable}, {engine.ErrLost, connect.CodeAborted},
		{engine.ErrNotBuilt, connect.CodeUnimplemented}, {errPrivate, connect.CodeInternal},
	} {
		r := newRig()
		r.err = fmt.Errorf("%w: %w", errPrivate, c.err)
		_, err := r.client(t, RoleRunDoor).ExternalToolCall(t.Context(), connect.NewRequest(callRequest()))
		if connect.CodeOf(err) != c.code {
			t.Errorf("after %v: %v", c.err, err)
		}
		if said := fmt.Sprint(err, r.logs); strings.Contains(said, "letter") {
			t.Errorf("after %v it tells what somebody wrote: %s", c.err, said)
		}
		if logged := len(r.logs) == 1; logged != (c.err == errPrivate) {
			t.Errorf("after %v the log says %q", c.err, r.logs)
		}
	}
	r := newRig()
	r.result = engine.ScriptToolResult{Stop: true, Result: port.ToolResult{
		Status: port.ToolOK, Label: port.LabelOutsideContent, Truncated: true, Body: []byte("seen"),
	}}
	res, err := r.client(t, RoleRunDoor).ExternalToolCall(t.Context(), connect.NewRequest(callRequest()))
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
	r.result = engine.ScriptToolResult{Stop: true, Result: port.ToolResult{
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
