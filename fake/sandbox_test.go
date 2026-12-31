package fake

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

func (b *bench) bind(rc port.RunContext, from string) port.SandboxRef {
	b.t.Helper()
	sb, err := b.ports.Sandbox.Bind(b.t.Context(), rc, from, false)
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
		checkpoint, err := b.ports.Sandbox.Save(t.Context(), first, false, 0)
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
		if _, err := b.ports.Sandbox.Exec(t.Context(), first, b.key(1, 4), b.plan("bash", `{}`)); !errors.Is(err, port.ErrSandboxGone) {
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
		if _, err := b.ports.Sandbox.Bind(t.Context(), stranger, checkpoint, false); !errors.Is(err, ErrNoCheckpoint) {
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
		if _, err := b.ports.Sandbox.Exec(t.Context(), sb, b.key(1, 1), b.plan("bash", `{}`)); !errors.Is(err, port.ErrSandboxGone) {
			t.Errorf("a command in a lost sandbox: %v", err)
		}
		if b.copy.Steady() != time.Second {
			t.Errorf("the loss was seen after %s", b.copy.Steady())
		}
		if _, err := b.ports.Sandbox.Release(t.Context(), sb); !errors.Is(err, port.ErrSandboxGone) {
			t.Errorf("a lost sandbox was given back: %v", err)
		}
		if next := b.bind(b.rc, ""); next == sb {
			t.Error("a lost sandbox came back")
		}
	})
}

// The broker says what it holds for a run, and opens nothing for the question (FG39).
func TestTheBrokerSaysWhatItHolds(t *testing.T) {
	b := newBench(t)
	b.play(func() {
		holds := func(what string, rc port.RunContext, want port.SandboxState) {
			t.Helper()
			if got, err := b.ports.Sandbox.Find(t.Context(), rc); err != nil || got != want {
				t.Errorf("%s the broker holds %+v, %v, want %+v", what, got, err, want)
			}
		}
		holds("before the first call", b.rc, port.SandboxState{})
		first := b.bind(b.rc, "")
		holds("with a sandbox", b.rc, port.SandboxState{Last: first, Open: true})
		names := make([]string, 2)
		for i := range names {
			var err error
			if names[i], err = b.ports.Sandbox.Save(t.Context(), first, i > 0, 0); err != nil {
				t.Fatal(err)
			}
		}
		b.host.Sandboxes.Lose(b.rc.Run)
		holds("after the loss", b.rc, port.SandboxState{Last: first, Checkpoint: names[1], Cause: port.SandboxCauseMachineTaken})
		next := b.bind(b.rc, names[1])
		holds("with the next sandbox", b.rc, port.SandboxState{Last: next, Open: true, Checkpoint: names[1]})
		if _, err := b.ports.Sandbox.Release(t.Context(), next); err != nil {
			t.Fatal(err)
		}
		holds("after the end", b.rc, port.SandboxState{Last: next, Checkpoint: names[1], Cause: port.SandboxCauseClosed})

		stranger := b.rc
		stranger.Org = core.OrgID{15: 8}
		holds("for another organization", stranger, port.SandboxState{})
		holds("for another run", b.run(), port.SandboxState{})
	})
}

// The model gets a part of a long output, and the details name the file with all of it, also after the files moved on (GR659).
func TestSandboxKeepsAWholeOutput(t *testing.T) {
	b := newBench(t)
	b.play(func() {
		long := func(sb port.SandboxRef, call uint16, text, path string) {
			t.Helper()
			p := b.plan("bash", `{"command":"`+text+`"}`)
			p.MaxBytes = 3
			r, err := b.ports.Sandbox.Exec(t.Context(), sb, b.key(1, call), p)
			want := fmt.Sprintf(`{"bytes":%d,"exitCode":0,"full":%q}`, len(text), path)
			if err != nil || !r.Truncated || string(r.Body) != text[:3] || string(r.Details) != want {
				t.Errorf("got %q with the details %s, %v, want the details %s", r.Body, r.Details, err, want)
			}
		}
		sb := b.bind(b.rc, "")
		long(sb, 1, "first", "/tool-output/1.txt")
		name, err := b.ports.Sandbox.Save(t.Context(), sb, true, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.ports.Sandbox.Release(t.Context(), sb); err != nil {
			t.Fatal(err)
		}
		sb = b.bind(b.rc, name)
		long(sb, 2, "second", "/tool-output/2.txt")
		read := b.plan("read", `{"path":"/tool-output/1.txt"}`)
		if r, err := b.ports.Sandbox.Exec(t.Context(), sb, b.key(1, 3), read); err != nil || string(r.Body) != "first" {
			t.Errorf("the first output is %q, %v", r.Body, err)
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
