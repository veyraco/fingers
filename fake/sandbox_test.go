package fake

import (
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

func (b *bench) bind(rc port.RunContext, from string) port.SandboxRef {
	b.t.Helper()
	sb, err := b.ports.Sandbox.Bind(b.t.Context(), rc, from)
	if err != nil {
		b.t.Fatalf("bind: %v", err)
	}
	return sb
}

func (b *bench) exec(sb port.SandboxRef, call uint16, tool, arguments string) port.ToolResult {
	b.t.Helper()
	r, err := b.ports.Sandbox.Exec(b.t.Context(), sb, b.key(1, call), b.plan(tool, arguments))
	if err != nil {
		b.t.Fatalf("exec %s: %v", tool, err)
	}
	return r
}

// The rules of docs/architecture/sandbox.md: one sandbox for one run, never used again, and saved files outlive it.
func TestSandboxBelongsToOneRun(t *testing.T) {
	b := newBench(t)
	other := b.run()
	b.play(func() {
		first := b.bind(b.rc, "")
		if again := b.bind(b.rc, ""); again != first {
			t.Errorf("the run got %v and then %v", first, again)
		}
		if second := b.bind(other, ""); second.ID == first.ID {
			t.Error("two runs share a sandbox")
		}
		b.exec(first, 1, "write", `{"path":"a.txt","content":"one"}`)
		if r := b.exec(first, 2, "read", `{"path":"a.txt"}`); string(r.Body) != "one" {
			t.Errorf("read %q", r.Body)
		}
		checkpoint, err := b.ports.Sandbox.Save(t.Context(), first, false)
		if err != nil {
			t.Fatal(err)
		}
		b.exec(first, 3, "write", `{"path":"b.txt","content":"not saved"}`)

		b.copy.Sleep(90*time.Second + time.Millisecond)
		for range 2 {
			if seconds, err := b.ports.Sandbox.Release(t.Context(), first); err != nil || seconds != 91 {
				t.Errorf("released after %d s, %v", seconds, err)
			}
		}
		if _, err := b.ports.Sandbox.Exec(t.Context(), first, b.key(1, 4), b.plan("bash", `{}`)); !errors.Is(err, ErrSandboxGone) {
			t.Errorf("a command in a released sandbox: %v", err)
		}

		next := b.bind(b.rc, checkpoint)
		if next.ID == first.ID || !next.Restored {
			t.Errorf("the next sandbox is %+v", next)
		}
		if r := b.exec(next, 5, "read", `{"path":"a.txt"}`); string(r.Body) != "one" {
			t.Errorf("restored %q", r.Body)
		}
		if r := b.exec(next, 6, "read", `{"path":"b.txt"}`); r.Status != port.ToolError {
			t.Errorf("a file that was not saved is there: %q", r.Body)
		}

		stranger := b.run()
		stranger.Org = core.OrgID{15: 8}
		if _, err := b.ports.Sandbox.Bind(t.Context(), stranger, checkpoint); !errors.Is(err, ErrNoCheckpoint) {
			t.Errorf("another organization opened the checkpoint: %v", err)
		}
	})
}

// A command goes on when its engine copy dies; the next holder gets its result under the same key, and it ran once.
func TestCommandOutlivesATakeover(t *testing.T) {
	b := newBench(t)
	b.host.Sandboxes.Use(nil, func(port.ToolPlan) time.Duration { return 10 * time.Second })
	next := b.w.Copy("engine-2")
	ended := false
	b.w.Run(b.copy, func() {
		sb := b.bind(b.rc, "")
		next.Go("takes over", func() {
			next.Sleep(4 * time.Second)
			b.copy.Kill()
			b.ports = b.host.Connect(next)
			if again := b.bind(b.rc, ""); again != sb {
				t.Errorf("the next holder got %v instead of %v", again, sb)
			}
			if r := b.exec(sb, 1, "bash", `{"command":"make"}`); r.Status != port.ToolOK || string(r.Body) != "make" {
				t.Errorf("the next holder got %+v", r)
			}
			if next.Steady() != 10*time.Second {
				t.Errorf("the result came after %s", next.Steady())
			}
			if r := b.exec(sb, 1, "bash", `{"command":"clean"}`); r.Status != port.ToolDigestMismatch {
				t.Errorf("another command under the key: %+v", r)
			}
			ended = true
		})
		b.exec(sb, 1, "bash", `{"command":"make"}`)
		t.Error("a dead copy got a result")
	})
	if state := b.host.Sandboxes.Of(b.rc.Run); !ended || len(state) != 1 || len(state[0].Ran) != 1 {
		t.Errorf("ended %t, sandboxes %+v", ended, state)
	}
}

// When a sandbox is lost, whoever waits for a command hears of it at once.
func TestLostSandboxEndsItsCommands(t *testing.T) {
	b := newBench(t)
	b.host.Sandboxes.Use(nil, func(port.ToolPlan) time.Duration { return time.Hour })
	b.play(func() {
		sb := b.bind(b.rc, "")
		b.copy.After(time.Second, func() { b.host.Sandboxes.Lose(b.rc.Run) })
		if _, err := b.ports.Sandbox.Exec(t.Context(), sb, b.key(1, 1), b.plan("bash", `{}`)); !errors.Is(err, ErrSandboxGone) {
			t.Errorf("a command in a lost sandbox: %v", err)
		}
		if b.copy.Steady() != time.Second {
			t.Errorf("the loss was seen after %s", b.copy.Steady())
		}
		if _, err := b.ports.Sandbox.Release(t.Context(), sb); !errors.Is(err, ErrSandboxGone) {
			t.Errorf("a lost sandbox was given back: %v", err)
		}
		if next := b.bind(b.rc, ""); next == sb {
			t.Error("a lost sandbox came back")
		}
	})
}

func TestSandboxGetsTheFlagsOfItsRun(t *testing.T) {
	b := newBench(t)
	b.play(func() {
		sb := b.bind(b.rc, "")
		if err := b.ports.Sandbox.SetFlags(t.Context(), sb, true, []string{"shop.example"}); err != nil {
			t.Fatal(err)
		}
		if err := b.ports.Sandbox.SetFlags(t.Context(), sb, false, nil); err == nil {
			t.Error("the flag was taken back")
		}
	})
	if s := b.host.Sandboxes.Of(b.rc.Run)[0]; !s.Private || len(s.Hosts) != 1 || s.Hosts[0] != "shop.example" {
		t.Errorf("the sandbox has %+v", s)
	}
}
