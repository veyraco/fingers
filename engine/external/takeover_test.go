package external

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	takeover "github.com/veyraco/fingers/engine/recovery"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// The tests of this file are about runs with an external loop that engine/recovery takes over, or that nobody can take over.

// takes makes the recovery of a copy.
type takes func(r *rig, m *member, id core.CopyID, held engine.LeaseView, sealer journal.Sealer) engine.Recovery

// built is engine/recovery, with the gateway that refuses a question which does not name the external loop.
func built(r *rig, m *member, id core.CopyID, held engine.LeaseView, sealer journal.Sealer) engine.Recovery {
	return takeover.New(takeover.Deps{
		RT: m.rt, Copy: id, Lease: held, Journal: r.kept, Signals: r.kept, Sealer: sealer, State: r.db.Connect(m.rt),
		Tools: strict{m.ports.Tools}, Lifecycle: life{r, m},
	})
}

// nobody leaves a copy without a recovery: the engine then parks every run that another copy was in the middle of.
func nobody(*rig, *member, core.CopyID, engine.LeaseView, journal.Sealer) engine.Recovery { return nil }

// rows returns the states of the change rows of an order, oldest first.
func (r *rig) rows(rc port.RunContext) []string {
	var out []string
	for _, row := range must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), rc.Org, rc.Order)) {
		out = append(out, row.State.String())
	}
	return out
}

// lose leaves only the first entries of a run in the store, as a store does that lost its newest writes.
func (r *rig) lose(ref journal.Ref, keep int) {
	ctx := context.Background()
	var all []journal.Entry
	check(r.kept.Read(ctx, ref, journal.Pos{}, func(e journal.Entry) error {
		all = append(all, e)
		return nil
	}))
	check(r.kept.Drop(ctx, ref))
	for _, e := range all[:keep] {
		check(r.kept.Append(ctx, ref, e))
	}
}

// parkedFor fails the test when the run is not parked for this reason.
func (r *rig) parkedFor(rc port.RunContext, why core.ParkReason) {
	r.t.Helper()
	if row, _ := r.db.Run(rc.Org, rc.Run); row.State != core.RunParked || row.ParkReason != why {
		r.t.Errorf("the run is %s for %s, want it parked for %s", row.State, row.ParkReason, why)
	}
}

// A change row stands there without its answer. When the journal has lost the answer, the entry of the start is still there and
// no call is open, so nothing that external-loop.md says about starts keeps the loop from making the change again: it repeats its
// request, or a new one asks under another id. The rule about such a row does (FG58): the attempt ends, and the next one gets the
// result of the first call. When the answer never came in, the owner says that nothing was made, and the run goes on.
func TestAnAnswerThatTheJournalLost(t *testing.T) {
	for name, c := range map[string]struct {
		begin func(r *rig, rc port.RunContext)
		runs  int
		rows  []string
	}{
		"the next copy finds the row": {
			func(r *rig, _ port.RunContext) {
				r.w.OnPoint("a", "tools/Execute/answer", kernel.KillHere())
				r.later(6*time.Second, func() {
					if !r.w.Killed("a") {
						r.t.Error("the copy did not die")
					}
					r.lose(r.runs[0], 2)
					r.add("b", 2)
				})
			}, 2, []string{"done"},
		},
		"the same copy finds it when the run comes back": {
			func(r *rig, rc port.RunContext) {
				for n := 4; n < 26; n++ { // three entries are written, and then none for more than half a minute
					r.w.OnPoint("a", "engine/journal", kernel.Fail().OnlyNth(n))
				}
				r.later(2*time.Minute, func() {
					r.parkedFor(rc, core.ParkJournalUnavailable)
					r.lose(r.runs[0], 2)
					check(r.db.ResumeRun(rc.Org, rc.Run, rc.Handle))
				})
			}, 2, []string{"done"},
		},
		"the answer never came in": {
			func(r *rig, rc port.RunContext) {
				r.w.OnPoint("a", "engine/journal", kernel.Delay(time.Minute).OnlyNth(3))
				r.later(6*time.Second, func() {
					if got := r.rows(rc); !slices.Equal(got, []string{"planned"}) {
						r.t.Errorf("the rows are %v before the copy dies", got)
					}
					r.w.Kill("a")
					r.add("b", 2)
				})
			}, 1, []string{"refused", "done"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 8*time.Minute, tools(), func(r *rig) func() {
				r.takes = built
				r.add("a", 1)
				rc := r.place(turn("", "set>a"), done())
				r.next = func(run core.RunID) { r.fake.Script(run, turn("second ", "set>a"), done()) }
				c.begin(r, rc)
				return func() {
					r.changedOnce("a")
					if got := r.rows(rc); !slices.Equal(got, c.rows) {
						t.Errorf("the rows are %v, want %v", got, c.rows)
					}
					if len(r.runs) != c.runs {
						t.Fatalf("there were %d attempts, want %d", len(r.runs), c.runs)
					}
					if c.runs > 1 {
						r.ended(r.runs[0], core.OutcomeFailed)
					}
					r.ended(r.runs[len(r.runs)-1], core.OutcomeFinished)
				}
			})
		})
	}
}

// The run parked in front of a call that a person has to allow, and came back with the yes. The new start closed that call as
// aborted, and the copy died. Recovery takes the run over: the aborted call has not used the yes, so the new loop makes the change
// on it, and nobody is asked twice (GR667).
func TestAnAbortedCallLeavesItsYesAfterATakeover(t *testing.T) {
	play(t, 3, 40*time.Minute, append(tools(), price()), func(r *rig) func() {
		r.takes = built
		r.add("a", 1)
		rc := r.place(turn("", "look>a"), turn("", "price>b"), done())
		yes := core.DigestOf("price", []byte(arguments("b")))
		r.w.OnPoint("a", "external/Start/answer", kernel.KillHere().OnlyNth(2))
		r.later(15*time.Minute, func() {
			r.parkedFor(rc, core.ParkApproval)
			r.approve = []core.Digest{yes}
			r.host.Tools.Approve(rc, port.ToolPlan{Digest: yes})
			check(r.db.ResumeRun(rc.Org, rc.Run, rc.Handle))
		})
		r.later(15*time.Minute+20*time.Second, func() {
			if !r.w.Killed("a") {
				t.Error("the copy did not die")
			}
			r.add("b", 2)
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("b")
			if n := r.parks(r.runs[0]); n != 1 {
				t.Errorf("the run waited for a person %d times", n)
			}
			aborted := 0
			for _, b := range r.bodies(r.runs[0]) {
				if m, ok := b.(*journalv1.Results); ok {
					for _, one := range m.GetResults() {
						if one.GetAborted() {
							aborted++
						}
					}
				}
			}
			if aborted != 1 {
				t.Errorf("%d calls were aborted, want the one that the run parked with", aborted)
			}
		}
	})
}

// A copy dies when the change was made, and one without a recovery parks the run. That park entry says nothing about a call of the
// dead copy: its owner is asked, and says that the change was made. No batch knows it, so no loop is started again in this attempt,
// and the next one gets the result of the first (FG33, FG58).
func TestAParkOfAnotherCopyInAnExternalRun(t *testing.T) {
	play(t, 5, 8*time.Minute, tools(), func(r *rig) func() {
		r.takes = nobody
		r.add("a", 1)
		rc := r.place(turn("", "set>a"), done())
		r.next = func(run core.RunID) { r.fake.Script(run, turn("second ", "set>a"), done()) }
		r.w.OnPoint("a", "tools/Execute/answer", kernel.KillHere())
		r.later(6*time.Second, func() { r.add("b", 2) })
		r.later(time.Minute, func() {
			r.parkedFor(rc, core.ParkChangeUnknown)
			check(r.db.ResumeRun(rc.Org, rc.Run, rc.Handle))
		})
		return func() {
			r.changedOnce("a")
			if got := r.rows(rc); !slices.Equal(got, []string{"done"}) {
				t.Errorf("the rows are %v, want one that is done", got)
			}
			if len(r.runs) != 2 {
				t.Fatalf("there were %d attempts, want 2", len(r.runs))
			}
			r.ended(r.runs[0], core.OutcomeFailed)
			r.ended(r.runs[1], core.OutcomeFinished)
		}
	})
}

// A change was made and its row is done, the copy dies before a batch covers it, and the owner forgets what came of it. A
// person says to go on without the result. That answer is a change that the session does not know of: no loop is started
// again in this attempt, and the next one gets the answer without a second change (FG33, FG58).
func TestAPersonsGoOnStartsNoSecondLoop(t *testing.T) {
	play(t, 5, 8*time.Minute, tools(), func(r *rig) func() {
		r.takes = nobody
		r.add("a", 1)
		rc := r.place(turn("", "set>a"), done())
		r.next = func(run core.RunID) { r.fake.Script(run, turn("second ", "set>a"), done()) }
		r.w.OnPoint("a", "runstate/SettleChange/answer", kernel.KillHere().OnlyNth(1))
		r.later(6*time.Second, func() {
			r.host.Owner.Forget()
			r.add("b", 2)
		})
		r.later(time.Minute, func() { // the park of the copy that could not take the run over
			r.parkedFor(rc, core.ParkChangeUnknown)
			check(r.db.ResumeRun(rc.Org, rc.Run, rc.Handle))
		})
		r.later(2*time.Minute, func() { // the owner does not know the result, so a person is asked
			r.parkedFor(rc, core.ParkChangeUnknown)
			row := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), rc.Org, rc.Order))[0]
			if err := r.db.DecideChange(rc.Org, row.Key, true, ""); err != nil {
				t.Errorf("the answer of the person is refused: %v", err)
			}
			check(r.db.ResumeRun(rc.Org, rc.Run, rc.Handle))
		})
		return func() {
			r.changedOnce("a")
			starts := 0
			for _, b := range r.bodies(r.runs[0]) {
				if _, ok := b.(*journalv1.LoopStart); ok {
					starts++
				}
			}
			if starts != 1 {
				t.Errorf("the first attempt started %d loops, want 1", starts)
			}
			if got := r.rows(rc); !slices.Equal(got, []string{"done"}) {
				t.Errorf("the rows are %v, want one that is done", got)
			}
			if len(r.runs) != 2 {
				t.Fatalf("there were %d attempts, want 2", len(r.runs))
			}
			r.ended(r.runs[0], core.OutcomeFailed)
			r.ended(r.runs[1], core.OutcomeFinished)
		}
	})
}
