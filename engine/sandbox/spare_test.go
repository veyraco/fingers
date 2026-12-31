package sandbox

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// rowsNoted and actsNoted put the rows and the calls of acts outside into the log of the broker, so that a test sees
// what happened in which order.
type rowsNoted struct {
	runstate.Store
	w *watched
}

func (s rowsNoted) PlanChanges(
	ctx context.Context, f core.Fence, org core.OrgID, plans []runstate.ChangePlan, flags runstate.Flags,
) ([]runstate.PlanOutcome, error) {
	out, err := s.Store.PlanChanges(ctx, f, org, plans, flags)
	for _, p := range plans {
		if err == nil && strings.HasPrefix(p.Tool, "mcp__") {
			s.w.did("row")
		}
	}
	return out, err
}

type actsNoted struct {
	port.ToolGateway
	w *watched
}

func (a actsNoted) Execute(ctx context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	if strings.HasPrefix(p.Tool, "mcp__") {
		a.w.did("act")
	}
	return a.ToolGateway.Execute(ctx, rc, p, key)
}

func sends() [2]string {
	return [2]string{"mcp__post__send", `{"to":"office","text":"seeds are here"}`}
}

// order returns the steps of a log that say something about leaving a machine.
func order(log []string) []string {
	return slices.DeleteFunc(slices.Clone(log), func(s string) bool {
		return !slices.Contains([]string{"bind", "save all", "release", "row", "act"}, s)
	})
}

// starts fails when the steps of the log do not begin with want.
func starts(t *testing.T, log []string, want ...string) {
	t.Helper()
	got := order(log)
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Errorf("the broker and the run did %q, want them to begin with %q", got, want)
	}
}

// Before an act outside, a run on a machine that may be taken back stores its files and gives the machine back; only then
// has the act its row, and only then does it happen. The next sandbox stays.
func TestRunLeavesBeforeAnActOutside(t *testing.T) {
	inOffice(t, 5, func(o *office) func() {
		o.host.Sandboxes.Spare()
		a := o.add("a", 1)
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		j.says(0, sends())
		j.says(0, reads("notes"))
		j.says(0)
		return func() {
			messages := j.finished()
			starts(t, a.broker.log, "bind", "save all", "release", "row", "act", "bind")
			j.told(messages, "closes at six", 2)
			boxes := j.boxes()
			if len(boxes) != 2 || !boxes[0].Ref.Spare || boxes[1].Ref.Spare || !boxes[1].Ref.Restored {
				t.Errorf("the run had the sandboxes %+v", boxes)
			}
		}
	})
}

// When the files cannot be stored, the machine is given back all the same, and the act waits for a sandbox that stays.
func TestActWaitsForAMachineThatStays(t *testing.T) {
	for name, lose := range map[string]bool{"the files are not stored": false, "the machine is taken before": true} {
		t.Run(name, func(t *testing.T) {
			inOffice(t, 5, func(o *office) func() {
				o.host.Sandboxes.Spare()
				a := o.add("a", 1)
				j := o.place(7200)
				j.says(0, writes("notes", "closes at six"))
				if lose {
					j.says(10*time.Second, sends())
					o.after(func() bool { return len(j.boxes()) == 1 && len(j.boxes()[0].Ran) == 1 }, time.Second, func() {
						o.host.Sandboxes.Lose(j.rc.Run)
					})
				} else {
					a.broker.fails["save all"] = leaveSaves
					j.says(0, sends())
				}
				j.says(0)
				return func() {
					messages := j.finished()
					want := []string{"bind", "release", "bind", "row", "act"}
					if lose { // the machine that is gone was not released by the run
						want = []string{"bind", "bind", "row", "act"}
					}
					starts(t, a.broker.log, want...)
					j.told(messages, replaced, 1)
					boxes := j.boxes()
					if len(boxes) != 2 || boxes[1].Ref.Spare {
						t.Errorf("the run had the sandboxes %+v", boxes)
					}
					if n := a.s.stats.FailedSaves; !lose && n != leaveSaves {
						t.Errorf("%d saves failed", n)
					}
				}
			})
		})
	}
}

// A run that has acted outside is not given a machine that may be taken back again, also by the next copy, which learns it
// from the rows.
func TestNoMachineThatMayBeTakenAfterAnAct(t *testing.T) {
	engine.ProofNoActed = true
	t.Cleanup(func() { engine.ProofNoActed = false })
	inOffice(t, 5, func(o *office) func() {
		o.host.Sandboxes.Spare()
		o.add("a", 1)
		o.add("b", 2)
		j := o.place(7200)
		j.says(0, sends())
		j.says(10*time.Second, writes("notes", "closes at six")) // lost with the copy that asked for it
		j.says(0, writes("notes", "closes at seven"))
		j.says(0)
		before := -1 // the sandboxes of the run when the first copy was killed
		o.after(func() bool { c := j.holder(); return c != nil && c.did("act") == 1 }, 2*time.Second, func() {
			before = len(j.boxes())
			o.w.Kill(j.holder().name)
		})
		return func() {
			j.finished()
			boxes := j.boxes()
			if before < 0 || len(boxes) <= before {
				t.Fatalf("the next copy opened no sandbox: %d at the kill, %+v in the end", before, boxes)
			}
			for _, b := range boxes {
				if b.Ref.Spare {
					t.Errorf("after the act the run had the sandbox %+v", b.Ref)
				}
			}
		}
	})
}

// A copy that takes a run over leaves a sandbox that the older one left open before it acts, also when that one only read
// there and so planned no change.
func TestNextCopyLeavesASandboxThatWasOnlyRead(t *testing.T) {
	engine.ProofOldTakenUp = true
	t.Cleanup(func() { engine.ProofOldTakenUp = false })
	inOffice(t, 5, func(o *office) func() {
		o.host.Sandboxes.Spare()
		copies := []*engineCopy{o.add("a", 1), o.add("b", 2)}
		j := o.place(7200)
		j.says(0, reads("notes"))
		j.says(10*time.Second, reads("notes")) // lost with the copy that asked for it
		j.says(0, sends())
		j.says(0, reads("notes"))
		j.says(0)
		killed := ""
		o.after(func() bool { c := j.holder(); return c != nil && c.did("read") == 1 }, 2*time.Second, func() {
			killed = j.holder().name
			o.w.Kill(killed)
		})
		return func() {
			j.finished()
			next := copies[0]
			if next.name == killed {
				next = copies[1]
			}
			starts(t, next.broker.log, "save all", "release", "row", "act", "bind")
			boxes := j.boxes()
			if len(boxes) != 2 || !boxes[0].Ref.Spare || boxes[0].Open || len(boxes[0].Ran) != 1 || boxes[1].Ref.Spare {
				t.Errorf("the run had the sandboxes %+v", boxes)
			}
		}
	})
}

// ends reports whether the run task has come to the end of the run, where it asks for the sandbox to be given back.
func ends(c *engineCopy, j *job) bool {
	c.s.mu.Lock()
	b := c.s.boxes[place{j.rc.Org, j.rc.Run}]
	c.s.mu.Unlock()
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ended
}

// A stop ends the wait of the run for a broker that hangs while the run leaves its machine, before an act or before a wait
// for a person: the run goes on within the stop grace, and nothing acts.
func TestStopWhileTheMachineIsLeft(t *testing.T) {
	engine.ProofSync = true
	t.Cleanup(func() { engine.ProofSync = false })
	for name, call := range map[string][2]string{"before an act": sends(), "before a person is asked": waits()} {
		t.Run(name, func(t *testing.T) {
			inOffice(t, 5, func(o *office) func() {
				o.host.Sandboxes.Spare()
				a := o.add("a", 1)
				a.broker.takes["save all"] = forEver
				j := o.place(7200)
				j.says(0, writes("notes", "closes at six"))
				j.says(0, call)
				j.says(0)
				var stopped, ended time.Duration
				o.after(func() bool { return len(j.boxes()) == 1 && len(j.boxes()[0].Ran) == 1 }, 5*time.Second, func() {
					stopped = a.rt.Steady()
					j.stops()
					o.after(func() bool { return ends(a, j) }, 0, func() { ended = a.rt.Steady() })
				})
				return func() {
					// The sweep finds the signal within a second, and the stop grace is two.
					if ended == 0 || ended-stopped > 5*time.Second {
						t.Errorf("stopped at %v, and the run came to its end at %v", stopped, ended)
					}
					if got := order(a.broker.log); slices.Contains(got, "row") || slices.Contains(got, "act") {
						t.Errorf("after the stop the broker and the run did %q", got)
					}
					if row := j.row(); row.State != core.RunEnded || row.Outcome == core.OutcomeFinished {
						t.Errorf("the run is %s with the outcome %s", row.State, row.Outcome)
					}
				}
			})
		})
	}
}

// A person is waited for: the sandbox on a machine that may be taken back is stored and given back at once, while the run
// still has its place.
func TestNoHoldWhileAPersonIsAsked(t *testing.T) {
	engine.ProofNoRest = true
	t.Cleanup(func() { engine.ProofNoRest = false })
	inOffice(t, 5, func(o *office) func() {
		o.host.Sandboxes.Spare()
		a := o.add("a", 1)
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		j.says(0, waits())
		j.says(0)
		var at core.RunState
		var asked, released time.Duration
		// The person is asked right after the answer of the write.
		o.after(func() bool { return len(j.boxes()) == 1 && len(j.boxes()[0].Ran) == 1 }, 0, func() { asked = a.rt.Steady() })
		o.after(func() bool { return a.did("release") > 0 }, 0, func() { at, released = j.row().State, a.rt.Steady() })
		return func() {
			if at != core.RunRunning {
				t.Errorf("the sandbox was given back when the run was %s", at)
			}
			// Far below the time for which the sandbox of an idle run, and the place of a run that waits, are kept.
			if asked == 0 || released-asked > 5*time.Second {
				t.Errorf("the person was asked at %v, and the sandbox was given back at %v", asked, released)
			}
			if n := a.s.Stats().Idle; n != 0 {
				t.Errorf("%d sandboxes were given back after the hold time", n)
			}
			starts(t, a.broker.log, "bind", "save all", "release")
		}
	})
}
