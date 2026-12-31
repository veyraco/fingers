package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

var testRun = port.RunContext{Org: core.OrgID{1}, Run: core.RunID{2}}

func keyOf(call uint16) core.ToolKey {
	return core.ToolKey{Org: testRun.Org, Run: testRun.Run, Epoch: 1, Turn: 1, Call: call}
}

// planned returns the plan of a call.
func planned(t *testing.T, g port.ToolGateway, name, args string) port.ToolPlan {
	t.Helper()
	p, err := g.Plan(t.Context(), testRun, port.ToolCall{Tool: name, Arguments: []byte(args)})
	if err != nil {
		t.Fatalf("Plan(%s, %s): %v", name, args, err)
	}
	return p
}

// TestCatalogueIsTheRecordedOne: the model gets the names, texts and schemas that the old code gave it.
func TestCatalogueIsTheRecordedOne(t *testing.T) {
	raw, err := os.ReadFile("../conformance/prompt/tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Vectors []struct {
			Expect struct {
				Name, Description string
				Parameters        any
			}
		}
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	h, _ := connect(t, func(*fakeHost, request) {})
	c, err := NewToolGateway(h).Catalogue(t.Context(), port.ManifestRef{})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Core) != 7 || len(file.Vectors) != 7 || len(c.Limits) != 7 || len(c.Deferred) != 0 {
		t.Fatalf("%d tools and %d limits for %d vectors", len(c.Core), len(c.Limits), len(file.Vectors))
	}
	for _, v := range file.Vectors {
		found := false
		for _, def := range c.Core {
			if def.Name != v.Expect.Name {
				continue
			}
			found = true
			var schema any
			if err := json.Unmarshal(def.Schema, &schema); err != nil {
				t.Fatalf("%s: %v", def.Name, err)
			}
			if def.Description != v.Expect.Description || !reflect.DeepEqual(schema, v.Expect.Parameters) {
				t.Errorf("%s is\n%s\n%s\nwant\n%s\n%v", def.Name, def.Description, def.Schema, v.Expect.Description, v.Expect.Parameters)
			}
		}
		if !found {
			t.Errorf("there is no tool %s", v.Expect.Name)
		}
	}
	if again, _ := NewToolGateway(h).Catalogue(t.Context(), port.ManifestRef{}); again.Registry != c.Registry || c.Registry == [32]byte{} {
		t.Errorf("the registry digest is %x and then %x", c.Registry, again.Registry)
	}
}

func TestPlan(t *testing.T) {
	h, f := connect(t, func(*fakeHost, request) {})
	g := NewToolGateway(h)
	for _, c := range []struct {
		tool, args string
		effect     core.EffectKind
		target     string
	}{
		{"read", `{"path":"a"}`, core.EffectReads, ""},
		{"write", `{"path":"a","content":""}`, core.EffectRepeatable, "a"},
		{"edit", `{"path":"b","edits":[]}`, core.EffectRepeatableWithKey, "b"},
		{"edit", `{"path":7}`, core.EffectRepeatableWithKey, ""},
		{"bash", `{"command":"export KEY=secret"}`, core.EffectNotRepeatable, "/work"},
	} {
		p := planned(t, g, c.tool, c.args)
		if p.Effect != c.effect || p.Target != c.target || p.Approval != port.ApprovalNone || p.Scope != core.ScopeInside || p.Sandbox {
			t.Errorf("%s %s is planned as %+v", c.tool, c.args, p)
		}
	}
	a, b := planned(t, g, "ls", `{ "path": "x", "limit": 1.0 }`), planned(t, g, "ls", `{"limit":1,"path":"x"}`)
	if a.Digest != b.Digest || string(a.Canonical) != `{"limit":1,"path":"x"}` {
		t.Errorf("one call has the plans %s and %s", a.Canonical, b.Canonical)
	}
	for name, want := range map[string]error{"mcp__x__y": ErrNoSuchTool, "": ErrNoSuchTool} {
		if _, err := g.Plan(t.Context(), testRun, port.ToolCall{Tool: name, Arguments: []byte(`{}`)}); !errors.Is(err, want) {
			t.Errorf("the tool %q: %v", name, err)
		}
	}
	for _, args := range []string{`{"a":1,"a":2}`, `[]`, `x`, ``} {
		if _, err := g.Plan(t.Context(), testRun, port.ToolCall{Tool: "ls", Arguments: []byte(args)}); !errors.Is(err, core.ErrBadJSON) {
			t.Errorf("the arguments %q: %v", args, err)
		}
	}
	if n := len(f.requests("exec")); n != 0 {
		t.Errorf("planning sent %d calls", n)
	}
}

// TestKeysAreHonoured: one key is one run of a changing call, whatever comes after it.
func TestKeysAreHonoured(t *testing.T) {
	h, f := connect(t, func(f *fakeHost, r request) {
		if strings.Contains(string(r.Args), "bad") {
			f.say(result(r.ID, "error", "no"))
			return
		}
		f.say(result(r.ID, "ok", "done "+r.ID))
	})
	g := NewToolGateway(h)
	run := func(call uint16, p port.ToolPlan, want port.ToolStatus, body string) {
		t.Helper()
		got, err := g.Execute(t.Context(), testRun, p, keyOf(call))
		if err != nil || got.Status != want || string(got.Body) != body {
			t.Errorf("call %d: got %v %q and %v, want %v %q", call, got.Status, got.Body, err, want, body)
		}
	}
	good, bad := planned(t, g, "bash", `{"command":"good"}`), planned(t, g, "bash", `{"command":"bad"}`)
	done := "done " + keyOf(1).String()
	run(1, good, port.ToolOK, done)
	run(1, good, port.ToolReplayed, done)
	run(1, bad, port.ToolDigestMismatch, "")
	run(2, bad, port.ToolError, "no")
	run(2, bad, port.ToolError, "no") // a failure is not told as a success
	if n := len(f.requests("exec")); n != 2 {
		t.Errorf("the host ran %d calls", n)
	}

	for call, want := range map[uint16]port.CloseState{1: port.CloseDone, 2: port.CloseDone, 3: port.CloseRefused} {
		for range 2 {
			out, err := g.CloseKey(t.Context(), testRun, "bash", keyOf(call))
			if err != nil || out.State != want {
				t.Errorf("closing call %d: %+v, %v", call, out, err)
			}
		}
	}
	run(3, good, port.ToolKeyClosed, "")
	if n := len(f.requests("exec")); n != 2 {
		t.Errorf("a closed key ran: %d calls", n)
	}

	// A reading call may go to the host again, but never as another call under the same key.
	list := planned(t, g, "ls", `{}`)
	run(4, list, port.ToolOK, "done "+keyOf(4).String())
	run(4, list, port.ToolOK, "done "+keyOf(4).String())
	run(4, planned(t, g, "ls", `{"path":"other"}`), port.ToolDigestMismatch, "")
	if n := len(f.requests("exec")); n != 4 {
		t.Errorf("the host ran %d calls, want 4", n)
	}
}

// TestOneKeyFromManyTasks: calls with one key that come at once are one call, and closing waits for it.
func TestOneKeyFromManyTasks(t *testing.T) {
	started, finish := make(chan struct{}, 8), make(chan struct{})
	h, f := connect(t, func(f *fakeHost, r request) {
		started <- struct{}{}
		<-finish
		f.say(result(r.ID, "ok", "x"))
	})
	g := NewToolGateway(h)
	p := planned(t, g, "write", `{"path":"a","content":"x"}`)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if r, err := g.Execute(t.Context(), testRun, p, keyOf(1)); err != nil || string(r.Body) != "x" {
				t.Errorf("got %+v, %v", r, err)
			}
		})
	}
	<-started
	wg.Go(func() {
		if out, err := g.CloseKey(t.Context(), testRun, "write", keyOf(1)); err != nil || out.State != port.CloseDone || string(out.Result.Body) != "x" {
			t.Errorf("closing: %+v, %v", out, err)
		}
	})
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := g.CloseKey(ended, testRun, "write", keyOf(1)); !errors.Is(err, context.Canceled) {
		t.Errorf("closing with an ended context: %v", err)
	}
	close(finish)
	wg.Wait()
	if n := len(f.requests("exec")); n != 1 {
		t.Errorf("the host ran %d calls", n)
	}
}

// TestLostHost: when the host dies in the middle of a change, nobody knows, and the change never runs again.
// A change that was not sent did not happen, so its key can be closed.
func TestLostHost(t *testing.T) {
	h, _ := connect(t, func(f *fakeHost, _ request) { f.ends() })
	g := NewToolGateway(h)
	p := planned(t, g, "bash", `{"command":"x"}`)
	for range 2 {
		if _, err := g.Execute(t.Context(), testRun, p, keyOf(1)); !errors.Is(err, ErrHostGone) || errors.Is(err, ErrNotSent) {
			t.Errorf("got %v", err)
		}
	}
	if out, err := g.CloseKey(t.Context(), testRun, "bash", keyOf(1)); err != nil || out.State != port.CloseUnknown {
		t.Errorf("closing the lost call: %+v, %v", out, err)
	}
	if _, err := g.Execute(t.Context(), testRun, p, keyOf(2)); !errors.Is(err, ErrNotSent) {
		t.Errorf("a call after the end: %v", err)
	}
	if out, err := g.CloseKey(t.Context(), testRun, "bash", keyOf(2)); err != nil || out.State != port.CloseRefused {
		t.Errorf("closing the call that was not sent: %+v, %v", out, err)
	}
}

// TestResults: what the engine gets of a result.
func TestResults(t *testing.T) {
	var line string
	h, _ := connect(t, func(f *fakeHost, r request) { f.say(strings.Replace(line, "ID", r.ID, 1)) })
	g := NewToolGateway(h)
	read := planned(t, g, "read", `{"path":"a"}`)

	line = `{"id":"ID","t":"result","status":"ok","text":"Read image","images":[{"mediaType":"image/png","data":"aGk="}],"details":{"contentHash":"h"}}`
	r, err := g.Execute(t.Context(), testRun, read, keyOf(1))
	if err != nil || r.Body != nil || len(r.Content) != 2 || string(r.Content[0].Text) != "Read image" {
		t.Fatalf("got %+v, %v", r, err)
	}
	if i := r.Content[1]; i.Kind != dialect.ContentImage || string(i.Image.Data) != "hi" || i.Image.Size != 2 || i.Image.Hash == [32]byte{} {
		t.Errorf("the picture is %+v", i)
	}
	if r.Label != port.LabelOutsideContent || string(r.Details) != `{"contentHash":"h"}` {
		t.Errorf("label %v, details %s", r.Label, r.Details)
	}

	line = `{"id":"ID","t":"result","status":"ok","text":"` + strings.Repeat("ä", maxOutput) + `","truncated":false,"full":"/tmp/<all>"}`
	r, err = g.Execute(t.Context(), testRun, read, keyOf(2))
	if err != nil || !r.Truncated || len(r.Body) > read.MaxBytes || len(r.Body) < read.MaxBytes-1 || !bytes.HasSuffix(r.Body, []byte("ä")) {
		t.Errorf("%d bytes, truncated %v, %v", len(r.Body), r.Truncated, err)
	}
	var details struct{ Full string }
	if err := json.Unmarshal(r.Details, &details); err != nil || details.Full != "/tmp/<all>" {
		t.Errorf("the details are %s: %v", r.Details, err)
	}
}

// TestOnlyPlannedCalls: a key of another run, a changed plan and a reading tool to close are refused.
func TestOnlyPlannedCalls(t *testing.T) {
	h, f := connect(t, func(f *fakeHost, r request) { f.say(result(r.ID, "ok", "")) })
	g := NewToolGateway(h)
	p := planned(t, g, "write", `{"path":"a"}`)
	other := keyOf(1)
	other.Run = core.RunID{3}
	if _, err := g.Execute(t.Context(), testRun, p, other); !errors.Is(err, ErrBadPlan) {
		t.Errorf("the key of another run: %v", err)
	}
	if _, err := g.CloseKey(t.Context(), testRun, "write", other); !errors.Is(err, ErrBadPlan) {
		t.Errorf("closing the key of another run: %v", err)
	}
	changed := p
	changed.Canonical = []byte(`{"path":"b"}`)
	softer := p
	softer.Effect = core.EffectReads
	for _, bad := range []port.ToolPlan{changed, softer} {
		if _, err := g.Execute(t.Context(), testRun, bad, keyOf(1)); !errors.Is(err, ErrBadPlan) {
			t.Errorf("the plan %+v: %v", bad, err)
		}
	}
	if _, err := g.CloseKey(t.Context(), testRun, "ls", keyOf(1)); !errors.Is(err, ErrBadPlan) {
		t.Errorf("closing a reading call: %v", err)
	}
	if n := len(f.requests("exec")); n != 0 {
		t.Errorf("%d calls were sent", n)
	}
}

func TestSandboxBroker(t *testing.T) {
	h, f := connect(t, func(f *fakeHost, r request) { f.say(result(r.ID, "ok", "x")) })
	b := NewSandboxBroker(h)
	p := planned(t, NewToolGateway(h), "write", `{"path":"a"}`)
	if _, err := b.Exec(t.Context(), port.SandboxRef{Org: testRun.Org, Run: testRun.Run, ID: sandboxID}, keyOf(1), p); !errors.Is(err, ErrNoSandbox) {
		t.Errorf("a call before Bind: %v", err)
	}
	if _, err := b.Bind(t.Context(), testRun, "checkpoint", false); err == nil {
		t.Error("a checkpoint was taken as restored")
	}
	if state, err := b.Find(t.Context(), testRun); err != nil || state != (port.SandboxState{}) {
		t.Errorf("before Bind the broker holds %+v, %v", state, err)
	}
	sb, err := b.Bind(t.Context(), testRun, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if state, err := b.Find(t.Context(), testRun); err != nil || state != (port.SandboxState{Last: sb, Open: true}) {
		t.Errorf("the broker holds %+v, %v", state, err)
	}
	if state, err := b.Find(t.Context(), port.RunContext{Org: testRun.Org, Run: core.RunID{9}}); err != nil || state != (port.SandboxState{}) {
		t.Errorf("for another run the broker holds %+v, %v", state, err)
	}
	if again, err := b.Bind(t.Context(), testRun, "", false); err != nil || again != sb {
		t.Errorf("the second Bind gives %+v, %v", again, err)
	}
	if _, err := b.Bind(t.Context(), port.RunContext{Org: testRun.Org, Run: core.RunID{9}}, "", false); !errors.Is(err, ErrNoSandbox) {
		t.Errorf("another run: %v", err)
	}
	for _, want := range []port.ToolStatus{port.ToolOK, port.ToolReplayed} {
		if r, err := b.Exec(t.Context(), sb, keyOf(1), p); err != nil || r.Status != want {
			t.Errorf("got %+v, %v, want %v", r, err, want)
		}
	}
	if n := len(f.requests("exec")); n != 1 {
		t.Errorf("the host ran %d calls", n)
	}
	if ref, err := b.Save(t.Context(), sb, true, 0); err != nil || ref != "" {
		t.Errorf("Save gives %q, %v", ref, err)
	}
	if err := b.SetFlags(t.Context(), sb, true, nil); err != nil {
		t.Error(err)
	}
	seconds, err := b.Release(t.Context(), sb)
	if err != nil || seconds < 0 {
		t.Errorf("Release gives %d, %v", seconds, err)
	}
	if again, err := b.Release(t.Context(), sb); err != nil || again != seconds {
		t.Errorf("a second Release gives %d, %v, want the %d of the first", again, err, seconds)
	}
	if _, err := b.Exec(t.Context(), sb, keyOf(2), p); !errors.Is(err, port.ErrSandboxGone) {
		t.Errorf("a call after Release: %v", err)
	}
	if state, err := b.Find(t.Context(), testRun); err != nil || state != (port.SandboxState{Last: sb}) {
		t.Errorf("after Release the broker holds %+v, %v", state, err)
	}
}
