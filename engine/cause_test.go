package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// A context of a run says why it ended (port.SandboxBroker.Exec), and keeps the cause that came first.
func TestHaltGivesTheCause(t *testing.T) {
	stop, loss := byStop, byLoss
	for name, c := range map[string]struct {
		words       []halted
		work, write error // context.Cause of the two, nil for a context that goes on
	}{
		"a stop":              {words: []halted{stop}, work: port.ErrStopped},
		"a loss":              {words: []halted{loss}, work: port.ErrLost, write: port.ErrLost},
		"a loss, then a stop": {words: []halted{loss, stop}, work: port.ErrLost, write: port.ErrLost},
		"a stop, then a loss": {words: []halted{stop, loss}, work: port.ErrStopped, write: port.ErrLost},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHalt(context.Background())
			defer h.close()
			call, cancel := context.WithCancel(h.work) // as the context of one call is made
			defer cancel()
			for _, why := range c.words {
				h.set(why)
			}
			for what, got := range map[string]struct {
				ctx  context.Context
				want error
			}{"work": {h.work, c.work}, "a call": {call, c.work}, "write": {h.write, c.write}} {
				if cause := context.Cause(got.ctx); cause != got.want {
					t.Errorf("the cause of %s is %v, want %v", what, cause, got.want)
				}
			}
		})
	}
	h := newHalt(context.Background())
	h.close()
	if cause := context.Cause(h.work); cause != context.Canceled {
		t.Errorf("the cause after the end of a run is %v", cause)
	}
}

// heldCommand is a sandbox whose first command runs until its context ends. It notes the cause of that.
type heldCommand struct {
	boxed
	rt      core.Runtime
	running bool
	causes  []error
}

func (h *heldCommand) Exec(ctx context.Context, _ Run, _ port.ToolPlan, _ core.ToolKey) (port.ToolResult, error) {
	if h.running {
		return port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte("done")}, nil
	}
	h.running = true
	for ctx.Err() == nil {
		h.rt.Sleep(time.Second)
	}
	h.causes = append(h.causes, context.Cause(ctx))
	return port.ToolResult{}, ctx.Err()
}

// The cause reaches the command of a sandbox through all that the engine puts around a call.
func TestCommandKnowsWhyItEnded(t *testing.T) {
	for name, c := range map[string]struct {
		limit time.Duration // of the one call
		end   func(j *job, m *member)
		want  error
	}{
		"a stop": {limit: 10 * time.Minute, want: port.ErrStopped, end: func(j *job, _ *member) {
			j.send(journal.SignalStop, 1, "")
			j.wake(WakeSignal)
		}},
		"a lost shard": {limit: 10 * time.Minute, want: port.ErrLost, end: func(_ *job, m *member) {
			for _, a := range m.e.actors() {
				a.halt.set(byLoss) // what the engine does when it loses the shard
			}
		}},
		// The time limit says nothing about the run: neither of the two.
		"the time limit of the call": {limit: time.Minute, want: context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			command := shell()
			command.Limit.Timeout = c.limit
			play(t, 2, 3*time.Minute, []fake.Tool{command}, func(r *rig) func() {
				held := &heldCommand{}
				m := r.add("a", 1, Hooks{Sandbox: held})
				held.rt = m.rt
				j := r.place(nil)
				check(r.script.Add(r.says("shell>one"), r.says(allDone)))
				if c.end != nil {
					rt := r.w.Runtime("test")
					rt.Go("end", func() {
						for !held.running {
							rt.Sleep(20 * time.Millisecond)
						}
						rt.Sleep(time.Second)
						c.end(j, m)
					})
				}
				return func() {
					if len(held.causes) != 1 || !errors.Is(held.causes[0], c.want) {
						t.Errorf("the command ended with the causes %v, want %v", held.causes, c.want)
					}
				}
			})
		})
	}
}
