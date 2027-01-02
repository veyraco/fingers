package sandbox

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// The tests of the wait for room for a sandbox (port.ErrNoCapacity) and of the longest time of a command.

// roomy is a run that can leave a wait for room out of its clock and that says when it is halted.
type roomy struct {
	*working
	noted time.Duration
	most  time.Duration
	halt  func(error)
}

func (r *roomy) NoteNoRoom(_ context.Context, waited time.Duration) error {
	r.noted += waited
	return nil
}

func (r *roomy) MaxCallTime() time.Duration { return r.most }

func (r *roomy) OnHalt(fn func(error)) (off func()) {
	r.halt = fn
	return func() { r.halt = nil }
}

func (r *roomy) does(ctx context.Context, tool, arguments string) (port.ToolResult, error) {
	r.turn++
	p := must(r.b.ports.Tools.Plan(context.Background(), r.rc, port.ToolCall{
		Number: 1, ProviderID: "call_1", Tool: tool, Arguments: []byte(arguments), Origin: port.OriginEngineLoop,
	}))
	return r.b.s.Exec(ctx, r, p, r.key())
}

// later runs fn after a while.
func (b *bench) later(d time.Duration, fn func()) {
	b.rt.Go("later", func() {
		b.rt.Sleep(d)
		fn()
	})
}

func TestNoRoomIsWaitedFor(t *testing.T) {
	onBench(t, func(b *bench) {
		r := &roomy{working: b.run()}
		b.host.Sandboxes.Full(30 * time.Second)
		b.later(4*time.Minute, b.host.Sandboxes.Room)
		began := b.rt.Steady()
		got, err := r.does(context.Background(), "write", `{"path":"notes","content":"x"}`)
		took := b.rt.Steady() - began
		if err != nil || got.Status != port.ToolOK {
			t.Errorf("the call gives %q and the error %v", got.Body, err)
		}
		if took < 4*time.Minute || took > 4*time.Minute+31*time.Second {
			t.Errorf("the call took %v", took)
		}
		if r.noted < 4*time.Minute || r.noted > took || b.s.Waited(r) != r.noted {
			t.Errorf("of %v the run was given %v and the box says %v", took, r.noted, b.s.Waited(r))
		}
		if n := b.host.Sandboxes.Refused(); n < 8 || n > 9 {
			t.Errorf("the broker was asked in vain %d times", n)
		}
	})
}

// After 5 minutes the refusal goes to the engine. No text says that the tool failed: nothing of the call ran.
func TestNoRoomForTooLong(t *testing.T) {
	onBench(t, func(b *bench) {
		r := &roomy{working: b.run()}
		b.host.Sandboxes.Full(0) // the broker does not say when
		began := b.rt.Steady()
		got, err := r.does(context.Background(), "write", `{"path":"notes","content":"x"}`)
		took := b.rt.Steady() - began
		if _, full := errors.AsType[port.ErrNoCapacity](err); !full || len(got.Body) != 0 {
			t.Errorf("the call gives %q and the error %v", got.Body, err)
		}
		if took < roomFor || took > roomFor+roomPause {
			t.Errorf("the box waited %v", took)
		}
		if r.noted < roomFor || len(r.boxes()) != 0 {
			t.Errorf("the run was given %v and has the sandboxes %+v", r.noted, r.boxes())
		}
	})
}

func TestHaltEndsTheWaitForRoom(t *testing.T) {
	for name, cause := range map[string]error{"a stop": port.ErrStopped, "a loss": port.ErrLost} {
		t.Run(name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				r := &roomy{working: b.run()}
				b.host.Sandboxes.Full(2 * time.Minute)
				var asked int
				b.later(time.Minute, func() {
					asked = b.host.Sandboxes.Refused()
					b.host.Sandboxes.Room()
					r.halt(cause)
				})
				began := b.rt.Steady()
				got, err := r.does(context.Background(), "write", `{"path":"notes","content":"x"}`)
				if took := b.rt.Steady() - began; took > time.Minute+time.Second {
					t.Errorf("the wait ended after %v", took)
				}
				if !errors.Is(err, cause) || len(got.Body) != 0 {
					t.Errorf("the call gives %q and the error %v, want %v", got.Body, err, cause)
				}
				if len(r.boxes()) != 0 || b.host.Sandboxes.Refused() != asked {
					t.Errorf("after the halt the broker was asked: sandboxes %+v", r.boxes())
				}
			})
		})
	}
}

func TestEndOfTheCallEndsTheWaitForRoom(t *testing.T) {
	onBench(t, func(b *bench) {
		r := &roomy{working: b.run()}
		b.host.Sandboxes.Full(2 * time.Minute)
		ctx, cancel := context.WithCancelCause(context.Background())
		b.later(time.Minute, func() { cancel(port.ErrStopped) })
		began := b.rt.Steady()
		_, err := r.does(ctx, "write", `{"path":"notes","content":"x"}`)
		if took := b.rt.Steady() - began; took > time.Minute+time.Second || err == nil {
			t.Errorf("the wait ended after %v with %v", took, err)
		}
	})
}

// A wait that ends without handing the refusal to the engine starts no 5 minutes for a later one.
func TestLaterRefusalIsWaitedForAnew(t *testing.T) {
	for name, stopped := range map[string]bool{"another error": false, "a stop": true} {
		t.Run(name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				r := &roomy{working: b.run()}
				b.host.Sandboxes.Full(0)
				ctx, cancel := context.WithCancelCause(context.Background())
				b.later(5*time.Second, func() {
					if stopped {
						cancel(port.ErrStopped)
						return
					}
					b.host.Sandboxes.Room()
					b.broker.fails["bind"] = -1
				})
				_, _ = r.does(ctx, "write", `{"path":"notes","content":"x"}`)
				if b.host.Sandboxes.Refused() == 0 || len(r.boxes()) != 0 {
					t.Fatalf("the first call was not refused, or has the sandboxes %+v", r.boxes())
				}
				b.rt.Sleep(roomFor + time.Minute)
				b.broker.fails["bind"] = 0
				b.host.Sandboxes.Full(0)
				b.later(2*time.Minute, b.host.Sandboxes.Room)
				began := b.rt.Steady()
				got, err := r.does(context.Background(), "write", `{"path":"notes","content":"x"}`)
				if took := b.rt.Steady() - began; err != nil || got.Status != port.ToolOK || took < 2*time.Minute {
					t.Errorf("after %v the later call gives %q and the error %v", took, got.Body, err)
				}
			})
		})
	}
}

// A command that may not run twice and was sent to a sandbox that is gone is not called "never sent" by a park.
func TestNoRoomAfterACommandWasSent(t *testing.T) {
	onBench(t, func(b *bench) {
		l := b.losing()
		lost := false
		b.broker.execs = func(context.Context) error {
			if lost {
				return nil
			}
			lost = true
			b.host.Sandboxes.Lose(l.rc.Run)
			b.host.Sandboxes.Full(time.Minute)
			return port.ErrSandboxGone
		}
		got, err := l.does("bash", `{"command":"pay"}`)
		if err != nil || len(got.Body) == 0 || string(got.Body) == "pay" {
			t.Errorf("the call gives %q and the error %v", got.Body, err)
		}
		if b.host.Sandboxes.Refused() == 0 {
			t.Errorf("the broker was not full")
		}
		// The engine was not given the refusal, so no 5 minutes of it are left for a later call.
		b.rt.Sleep(roomFor + time.Minute)
		b.later(2*time.Minute, b.host.Sandboxes.Room)
		began := b.rt.Steady()
		got, err = l.does("bash", `{"command":"next"}`)
		if took := b.rt.Steady() - began; err != nil || got.Status != port.ToolOK || string(got.Body) != "next" || took < 2*time.Minute {
			t.Errorf("after %v the later call gives %q and the error %v", took, got.Body, err)
		}
	})
}

// The same when an older holder sent the command, its spare sandbox is gone, and the first Bind for the next one gets no
// answer before the broker is full.
func TestNoRoomAfterAnOlderHoldersCommand(t *testing.T) {
	onBench(t, func(b *bench) {
		l := b.losing()
		if _, err := l.does("bash", `{"command":"first"}`); err != nil {
			t.Fatal(err)
		}
		l.turn++
		key := l.key() // under this key the command may have been sent
		b.host.Sandboxes.Lose(l.rc.Run)
		n := &losing{working: l.next(), made: l.made}
		b.broker.fails["bind"] = 1
		b.host.Sandboxes.Full(0)
		sends := func(key core.ToolKey, command string) (port.ToolResult, error) {
			p := must(n.b.ports.Tools.Plan(context.Background(), n.rc, port.ToolCall{
				Number: 1, ProviderID: "call_1", Tool: "bash", Arguments: []byte(`{"command":"` + command + `"}`), Origin: port.OriginEngineLoop,
			}))
			return n.b.s.Exec(context.Background(), n, p, key)
		}
		began := b.rt.Steady()
		got, err := sends(key, "pay")
		if took := b.rt.Steady() - began; err != nil || len(got.Body) == 0 || string(got.Body) == "pay" || took < roomFor {
			t.Errorf("after %v the call gives %q and the error %v", took, got.Body, err)
		}
		if b.broker.fails["bind"] != 0 || b.host.Sandboxes.Refused() == 0 {
			t.Errorf("the first Bind had an answer, or the broker was not full")
		}
		b.rt.Sleep(roomFor + time.Minute)
		b.later(2*time.Minute, b.host.Sandboxes.Room)
		n.turn++
		began = b.rt.Steady()
		got, err = sends(n.key(), "next")
		if took := b.rt.Steady() - began; err != nil || got.Status != port.ToolOK || string(got.Body) != "next" || took < 2*time.Minute {
			t.Errorf("after %v the later call gives %q and the error %v", took, got.Body, err)
		}
	})
}

// The broker is told with each command how long it may take, also when the run stood still before.
func TestCommandKnowsItsTime(t *testing.T) {
	onBench(t, func(b *bench) {
		var told []time.Duration
		b.host.Sandboxes.Use(nil, func(p port.ToolPlan) time.Duration {
			told = append(told, p.MaxTime)
			return 0
		})
		r := &roomy{working: b.run(), most: 40 * time.Second}
		if _, err := r.does(context.Background(), "bash", `{"command":"one"}`); err != nil {
			t.Fatal(err)
		}
		// A run that cannot say leaves it unsaid.
		r.turn = core.Turn(10)
		r.gives("two", "bash", `{"command":"two"}`)
		if len(told) != 2 || told[0] != 40*time.Second || told[1] != 0 {
			t.Errorf("the commands were told %v", told)
		}
	})
}
