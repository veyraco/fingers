package fake

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// changing returns a tool that numbers its results, so that a second run of the change would show.
func changing(name string, scope core.Scope, takes time.Duration) (Tool, *int) {
	runs := 0
	return Tool{
		Def:    port.ToolDef{Name: name, Description: "Change something", Schema: []byte(`{"type":"object"}`)},
		Effect: core.EffectRepeatableWithKey, Scope: scope, Target: "id", Takes: takes,
		Do: func([]byte) port.ToolResult {
			runs++
			return port.ToolResult{Body: []byte{'0' + byte(runs)}}
		},
	}, &runs
}

func (b *bench) execute(p port.ToolPlan, key core.ToolKey) port.ToolResult {
	b.t.Helper()
	r, err := b.ports.Tools.Execute(b.t.Context(), b.rc, p, key)
	if err != nil {
		b.t.Fatalf("execute %s under %s: %v", p.Tool, key, err)
	}
	return r
}

func (b *bench) closeKey(tool string, key core.ToolKey) port.CloseOutcome {
	b.t.Helper()
	out, err := b.ports.Tools.CloseKey(b.t.Context(), b.rc, tool, key)
	if err != nil {
		b.t.Fatalf("close %s: %v", key, err)
	}
	return out
}

// want checks a result, and that the key changed something exactly so many times.
func (b *bench) want(what string, r port.ToolResult, status port.ToolStatus, body string, key core.ToolKey, changes int) {
	b.t.Helper()
	if r.Status != status || body != "" && string(r.Body) != body {
		b.t.Errorf("%s: status %d with %q, want status %d with %q", what, r.Status, r.Body, status, body)
	}
	if n := b.host.Owner.ChangesOf(key); n != changes {
		b.t.Errorf("%s: %d real changes, want %d", what, n, changes)
	}
}

// The seven rules of docs/architecture/tools-and-changes.md, one after another.
func TestOwnerRule(t *testing.T) {
	inside, _ := changing("records__set", core.ScopeInside, 0)
	outside, _ := changing("post__send", core.ScopeOutside, 0)
	b := newBench(t, inside, outside)
	b.play(func() {
		first, second := b.plan("records__set", `{"id":"a"}`), b.plan("records__set", `{"id":"b"}`)

		// 1 and 2: the first call makes the change, under its key and digest.
		key := b.key(1, 1)
		b.want("first call", b.execute(first, key), port.ToolOK, "1", key, 1)
		if c := b.host.Owner.Changes()[0]; c.Key != key || c.Digest != first.Digest || c.Target != "a" {
			t.Errorf("the change was stored as %+v", c)
		}

		// 3: the same key and digest get the first result; nothing changes.
		b.want("repeated call", b.execute(first, key), port.ToolReplayed, "1", key, 1)

		// 4: the same key with another digest is refused.
		b.want("other call under the key", b.execute(second, key), port.ToolDigestMismatch, "", key, 1)

		// 5: closing a key that is done gives its result; any other key is refused from then on.
		if out := b.closeKey("records__set", key); out.State != port.CloseDone || string(out.Result.Body) != "1" {
			t.Errorf("closing a done key: %+v", out)
		}
		b.want("call after the close of a done key", b.execute(first, key), port.ToolReplayed, "1", key, 1)
		unseen := b.key(1, 2)
		for range 2 {
			if out := b.closeKey("records__set", unseen); out.State != port.CloseRefused {
				t.Errorf("closing an unseen key: %+v", out)
			}
		}
		b.want("late call", b.execute(first, unseen), port.ToolKeyClosed, "", unseen, 0)
		b.want("another late call", b.execute(second, unseen), port.ToolKeyClosed, "", unseen, 0)

		// 7: unknown, only for a call that went outside. It is never sent again.
		b.host.Owner.Silence("post__send", SilentChanged)
		b.host.Owner.Silence("records__set", SilentChanged)
		letter, sent := b.plan("post__send", `{"id":"c"}`), b.key(2, 1)
		b.want("silent call", b.execute(letter, sent), port.ToolUnknown, "", sent, 1)
		b.want("silent call again", b.execute(letter, sent), port.ToolUnknown, "", sent, 1)
		if out := b.closeKey("post__send", sent); out.State != port.CloseUnknown {
			t.Errorf("closing a silent call: %+v", out)
		}
		b.host.Owner.Silence("post__send", SilentUnchanged)
		lost := b.key(2, 2)
		b.want("lost call", b.execute(letter, lost), port.ToolUnknown, "", lost, 0)
		known := b.key(2, 3)
		b.want("a change inside is never unknown", b.execute(first, known), port.ToolOK, "2", known, 1)

		// 6: past the window the owner says so and guesses nothing. A closed key stays closed.
		b.copy.Sleep(OwnerWindow + time.Second)
		b.want("old key", b.execute(first, key), port.ToolKeyExpired, "", key, 1)
		b.want("old key with another call", b.execute(second, key), port.ToolKeyExpired, "", key, 1)
		b.want("old closed key", b.execute(first, unseen), port.ToolKeyClosed, "", unseen, 0)
	})
}

// A run that never writes for real gets a stand-in, and its keys follow the same rules (RC73).
func TestStandInKeepsTheOwnerRule(t *testing.T) {
	inside, changed := changing("records__set", core.ScopeInside, 0)
	outside, sent := changing("post__send", core.ScopeOutside, 0)
	b := newBench(t, inside, outside)
	b.rc.OrderKind = core.OrderKindTrial
	b.host.Owner.Silence("post__send", SilentChanged)
	b.play(func() {
		for i, tool := range []string{"records__set", "post__send"} {
			first, second := b.plan(tool, `{"id":"a"}`), b.plan(tool, `{"id":"b"}`)
			key, unseen := b.key(core.Turn(i+1), 1), b.key(core.Turn(i+1), 2)
			b.want("first call", b.execute(first, key), port.ToolOK, "ok", key, 0)
			b.want("repeated call", b.execute(first, key), port.ToolReplayed, "ok", key, 0)
			b.want("other call under the key", b.execute(second, key), port.ToolDigestMismatch, "", key, 0)
			if out := b.closeKey(tool, key); out.State != port.CloseDone || string(out.Result.Body) != "ok" {
				t.Errorf("%s: closing a done key: %+v", tool, out)
			}
			if out := b.closeKey(tool, unseen); out.State != port.CloseRefused {
				t.Errorf("%s: closing an unseen key: %+v", tool, out)
			}
			b.want("late call", b.execute(first, unseen), port.ToolKeyClosed, "", unseen, 0)
		}
	})
	if n := len(b.host.Tools.StandIns()); n != 2 || *changed+*sent != 0 || len(b.host.Owner.Changes()) != 0 {
		t.Errorf("%d stand-ins, the tools ran %d times, %d changes", n, *changed+*sent, len(b.host.Owner.Changes()))
	}
}

func TestFirstResultIsKeptWhenItIsAnError(t *testing.T) {
	tool, runs := changing("records__set", core.ScopeInside, 0)
	tool.Do = func([]byte) port.ToolResult {
		*runs++
		return port.ToolResult{Status: port.ToolError, Body: []byte("no such record")}
	}
	b := newBench(t, tool)
	b.play(func() {
		p, key := b.plan("records__set", `{"id":"a"}`), b.key(1, 1)
		b.want("failed call", b.execute(p, key), port.ToolError, "no such record", key, 0)
		b.want("failed call again", b.execute(p, key), port.ToolError, "no such record", key, 0)
	})
	if *runs != 1 {
		t.Errorf("the tool ran %d times", *runs)
	}
}

// A change goes on at its owner when the engine copy that asked for it dies, and the next holder finds its result.
func TestChangeOutlivesTheCopy(t *testing.T) {
	tool, _ := changing("records__set", core.ScopeInside, 3*time.Second)
	b := newBench(t, tool)
	next := b.w.Copy("engine-2")
	b.w.Run(b.copy, func() {
		p, key := b.plan("records__set", `{"id":"a"}`), b.key(1, 1)
		b.copy.Go("dies", func() {
			b.execute(p, key)
			t.Error("a dead copy got an answer")
		})
		next.Go("takes over", func() {
			next.Sleep(time.Second)
			b.copy.Kill()
			b.ports = b.host.Connect(next)
			b.want("before the end", port.ToolResult{}, 0, "", key, 0)
			b.want("call of the next holder", b.execute(p, key), port.ToolReplayed, "1", key, 1)
			if next.Steady() != 3*time.Second {
				t.Errorf("the result came after %s", next.Steady())
			}
		})
		b.copy.Sleep(time.Minute)
	})
	if n := len(b.host.Owner.Changes()); n != 1 {
		t.Errorf("%d changes", n)
	}
}

// CloseKey wins over a change that has not been made, and loses to a call that is on its way outside.
func TestCloseKeyDuringTheChange(t *testing.T) {
	inside, _ := changing("records__set", core.ScopeInside, 3*time.Second)
	outside, _ := changing("post__send", core.ScopeOutside, 3*time.Second)
	b := newBench(t, inside, outside)
	b.play(func() {
		done := b.copy.NewQueue(2)
		change, letter := b.plan("records__set", `{"id":"a"}`), b.plan("post__send", `{"id":"b"}`)
		b.copy.Go("change", func() {
			b.want("closed under way", b.execute(change, b.key(1, 1)), port.ToolKeyClosed, "", b.key(1, 1), 0)
			done.Put(nil)
		})
		b.copy.Go("letter", func() {
			b.want("sent", b.execute(letter, b.key(1, 2)), port.ToolOK, "1", b.key(1, 2), 1)
			done.Put(nil)
		})
		b.copy.Sleep(time.Second)
		if out := b.closeKey("records__set", b.key(1, 1)); out.State != port.CloseRefused {
			t.Errorf("closing a change under way: %+v", out)
		}
		if out := b.closeKey("post__send", b.key(1, 2)); out.State != port.CloseUnknown {
			t.Errorf("closing a letter under way: %+v", out)
		}
		done.Take(-1)
		done.Take(-1)
		if out := b.closeKey("post__send", b.key(1, 2)); out.State != port.CloseDone {
			t.Errorf("closing an answered letter: %+v", out)
		}
	})
}

func TestCancelledCallStillHappens(t *testing.T) {
	tool, _ := changing("records__set", core.ScopeInside, 3*time.Second)
	b := newBench(t, tool)
	b.play(func() {
		p, key := b.plan("records__set", `{"id":"a"}`), b.key(1, 1)
		ctx, cancel := context.WithCancel(t.Context())
		b.copy.After(time.Second, cancel)
		if _, err := b.ports.Tools.Execute(ctx, b.rc, p, key); !errors.Is(err, context.Canceled) {
			t.Errorf("a cancelled call ended with %v", err)
		}
		if waited := b.copy.Steady(); waited > time.Second+waitSlice {
			t.Errorf("the cancel was seen after %s", waited)
		}
		b.copy.Sleep(3 * time.Second)
		b.want("after the cancel", b.execute(p, key), port.ToolReplayed, "1", key, 1)
	})
}

// A failing point before the call loses the request; one after it loses the answer.
func TestLostRequestAndLostAnswer(t *testing.T) {
	tool, _ := changing("records__set", core.ScopeInside, 0)
	b := newBench(t, tool)
	failure, lose := errors.New("the network failed"), ""
	b.w.OnPoint = func(_, point string) error {
		if point == lose {
			return failure
		}
		return nil
	}
	b.play(func() {
		p := b.plan("records__set", `{"id":"a"}`)
		for call, c := range []struct {
			point   string
			changes int
			next    port.ToolStatus
		}{{"tools/Execute", 0, port.ToolOK}, {"tools/Execute/answer", 1, port.ToolReplayed}} {
			key := b.key(1, uint16(call+1))
			lose = c.point
			if _, err := b.ports.Tools.Execute(t.Context(), b.rc, p, key); !errors.Is(err, failure) {
				t.Errorf("%s: %v", c.point, err)
			}
			lose = ""
			b.want("after "+c.point, port.ToolResult{}, 0, "", key, c.changes)
			b.want("again", b.execute(p, key), c.next, "", key, 1)
		}
	})
}
