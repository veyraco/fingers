package external

import (
	"context"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// The example of docs/architecture/external-loop.md. The first copy dies with a call that it has not sent, and the loop dies with
// its worker. The second copy starts a loop, and dies or stands still at one of the places around that start. The loop asks for
// the same change under a new id. Wherever it happened, one loop was started and the change is made once.
func TestTwoCopiesDieAndTheChangeIsMadeOnce(t *testing.T) {
	for name, c := range map[string]struct {
		point string
		fault kernel.Fault
	}{
		"before the entry of the start":   {"engine/journaled", kernel.KillHere()}, // the first entry closes the old call
		"between the entry and the start": {"external/Start", kernel.KillHere()},
		"after the start":                 {"external/Start/answer", kernel.KillHere()},
		"the start comes late":            {"external/Start", kernel.FreezeHere(time.Minute)},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 8, 5*time.Minute, tools(), func(r *rig) func() {
				r.add("a", 1)
				rc := r.place(turn("", "set>a"), done())
				r.w.OnPoint("a", "tools/Execute", kernel.KillHere())
				r.w.OnPoint("b", c.point, c.fault.OnlyNth(1))
				r.later(5*time.Second, func() {
					r.w.Kill("worker")
					r.newWorker("worker-2")
					r.fake.Script(rc.Run, turn("again ", "set>a"), done())
					r.add("b", 2)
				})
				r.later(40*time.Second, func() { r.add("c", 3) })
				return func() {
					if !r.w.Killed("a") {
						t.Error("the first copy did not die")
					}
					if len(r.runs) != 1 {
						t.Fatalf("there were %d attempts", len(r.runs))
					}
					r.ended(r.runs[0], core.OutcomeFinished)
					r.changedOnce("a")
					if n := len(r.fake.Starts()); n != 1 {
						t.Errorf("the second worker started %d loops, want 1", n)
					}
				}
			})
		})
	}
}

// The first copy dies when the change was made, and the loop with it, before a batch had the result. A loop that goes on would
// make the change again, so the attempt ends as soon as the worker says that no loop runs, and the next one gets the result of
// the first (FG58).
func TestAMadeChangeEndsTheAttemptAtOnce(t *testing.T) {
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		r.place(turn("", "set>a"), done())
		r.next = func(run core.RunID) { r.fake.Script(run, turn("second ", "set>a"), done()) }
		r.w.OnPoint("a", "tools/Execute/answer", kernel.KillHere())
		r.later(5*time.Second, func() {
			r.w.Kill("worker")
			r.newWorker("worker-2")
			r.add("b", 2)
		})
		return func() {
			if len(r.runs) != 2 {
				t.Fatalf("there were %d attempts, want 2", len(r.runs))
			}
			r.ended(r.runs[0], core.OutcomeFailed)
			r.ended(r.runs[1], core.OutcomeFinished)
			r.changedOnce("a")
		}
	})
}

// A person has said yes, the copy starts the loop again and dies. The next copy knows the yes: nobody is asked twice.
func TestAYesIsKnownToTheNextCopy(t *testing.T) {
	price := tool("price", core.EffectRepeatableWithKey, 0)
	price.AskPerson = true
	play(t, 3, 40*time.Minute, append(tools(), price), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place(turn("", "look>a"), turn("", "price>b"), done())
		yes := core.DigestOf("price", []byte(arguments("b")))
		r.w.OnPoint("a", "external/Start/answer", kernel.KillHere().OnlyNth(2))
		r.later(15*time.Minute, func() {
			r.approve = []core.Digest{yes}
			r.host.Tools.Approve(rc, port.ToolPlan{Digest: yes})
			check(r.db.ResumeRun(rc.Org, rc.Run, rc.Handle))
		})
		r.later(16*time.Minute, func() { r.add("b", 2) })
		return func() {
			if !r.w.Killed("a") {
				t.Error("the copy did not die")
			}
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("b")
			if n := r.parks(r.runs[0]); n != 1 {
				t.Errorf("the run waited for a person %d times", n)
			}
		}
	})
}

// A loop that failed says so until the run has written what came of it. The copy dies before that: the next one hears it too, and
// does not take the loop for one that went away.
func TestAFailureIsNotForgotten(t *testing.T) {
	play(t, 8, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		r.later(5*time.Second, func() {
			r.w.OnPoint("a", "engine/journal", kernel.KillHere()) // the entry that closes the attempt
			for h.End(context.Background(), rc, fake.ExternalEnd{Outcome: fake.ExternalFailed}) != nil {
				h.rt.Sleep(time.Second)
			}
			h.runs = false
		})
		r.later(20*time.Second, func() { r.add("b", 2) })
		return func() {
			if !r.w.Killed("a") {
				t.Error("the copy did not die")
			}
			r.ended(r.runs[0], core.OutcomeFailed)
			if n := len(h.starts); n != 1 {
				t.Errorf("the loop was started %d times", n)
			}
		}
	})
}

// A loop that has to end for a message of a person and does not is ended by the engine after ten seconds, so the message does not
// wait for it.
func TestAMessageDoesNotWaitForTheLoop(t *testing.T) {
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		r.later(5*time.Second, func() {
			r.signal(r.runs[0], journal.SignalSteer, "Look at the autumn too.")
			h.rt.Sleep(3 * time.Second)
			if got := h.asks(rc, "look>1"); !got[0].Stop {
				t.Error("the loop was not told to end")
			}
			h.rt.Sleep(15 * time.Second)
			if len(h.starts) != 2 || r.stops != 1 {
				t.Errorf("the loop was started %d times and stopped %d times", len(h.starts), r.stops)
				return
			}
			h.asks(rc, "set>2")
			_, _ = h.mirrors(rc, 1, false, "e1")
			h.ends(rc, fake.ExternalFinished, "All records agree.")
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("2")
		}
	})
}

// box is a sandbox that carries out every call and counts them.
type box struct {
	rt    core.Runtime
	calls *int
}

func (b box) Exec(context.Context, engine.Run, port.ToolPlan, core.ToolKey) (port.ToolResult, error) {
	*b.calls++
	b.rt.Point("box/Exec")
	return port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte("ok")}, nil
}

func (box) Flags(context.Context, engine.Run, bool, []string) error { return nil }
func (box) EndOfTurn(context.Context, engine.Run) error             { return nil }
func (box) Release(context.Context, engine.Run) error               { return nil }

// The copy dies while a command works in the sandbox. The next one plans the call as one of an external loop, finds that it is one
// for the sandbox, and runs it again under a new key. The tool gateway knows no such key.
func TestACommandInTheSandboxGoesOn(t *testing.T) {
	command := tool("run", core.EffectRepeatableWithKey, 0)
	command.Sandbox = true
	play(t, 3, 5*time.Minute, append(tools(), command), func(r *rig) func() {
		calls := 0
		r.box = &calls
		r.add("a", 1)
		r.place(turn("", "run>a"), done())
		r.w.OnPoint("a", "box/Exec", kernel.KillHere())
		r.later(10*time.Second, func() { r.add("b", 2) })
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			if calls != 2 {
				t.Errorf("the command was started %d times, want 2", calls)
			}
		}
	})
}

// parks returns how often a run parked.
func (r *rig) parks(ref journal.Ref) int {
	r.t.Helper()
	n := 0
	for _, b := range r.bodies(ref) {
		if _, ok := b.(*journalv1.Park); ok {
			n++
		}
	}
	return n
}
