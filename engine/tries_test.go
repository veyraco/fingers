package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// tallied counts a takeover of every run before it is recovered, as engine/recovery does.
type tallied struct{ r *rig }

// Adopt implements Recovery.
func (h tallied) Adopt(ctx context.Context, e *Engine, g runstate.ShardGrant, previous *runstate.Lease) error {
	rows, err := e.LeftOver(ctx, g.Shard)
	if err != nil {
		return err
	}
	s := e.shard(g.Shard)
	if s == nil {
		return ErrLost
	}
	for _, row := range rows {
		if _, _, err := e.d.State.CountTry(ctx, e.fence(s), row.Org, row.ID); err != nil {
			return err
		}
		h.r.note("counted")
	}
	return recovering{}.Adopt(ctx, e, g, previous)
}

func (s loggedRows) ClearTries(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID) error {
	s.r.note("further")
	return s.Store.ClearTries(ctx, f, org, run)
}

// gated counts a takeover of every run, as engine/recovery does. After it, it recovers them or parks them for another
// reason, and it gives the turn of a run that is taken up alone only when the test says so.
type gated struct {
	r    *rig
	park bool
}

// Adopt implements Recovery.
func (g gated) Adopt(ctx context.Context, e *Engine, grant runstate.ShardGrant, previous *runstate.Lease) error {
	rows, err := e.LeftOver(ctx, grant.Shard)
	if err != nil {
		return err
	}
	s := e.shard(grant.Shard)
	if s == nil {
		return ErrLost
	}
	for _, row := range rows {
		if _, _, err := e.d.State.CountTry(ctx, e.fence(s), row.Org, row.ID); err != nil {
			return err
		}
		g.r.note("counted")
		if g.park {
			if err := e.park(ctx, row, previous, core.ParkModelConnection, ""); err != nil {
				return err
			}
		}
	}
	if g.park {
		return nil
	}
	return recovering{}.Adopt(ctx, e, grant, previous)
}

// Alone is the gate of the runs that are taken up alone: it opens when the test notes "turn".
func (g gated) Alone(_ int16, start func() (over func() bool)) {
	rt := g.r.w.Runtime("test")
	rt.Go("gate", func() {
		for g.r.count("turn") == 0 {
			rt.Sleep(100 * time.Millisecond)
		}
		for over := start(); !over(); {
			rt.Sleep(100 * time.Millisecond)
		}
		g.r.note("through")
	})
}

// A run that stands at two takeovers and gets its place again is not begun before its turn among the runs that are taken up
// alone. A stop does not wait for the turn.
func TestPlacedRunWithTriesWaitsForItsTurn(t *testing.T) {
	for name, stop := range map[string]bool{"goes on at its turn": false, "is stopped before its turn": true} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 20*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				// The first two copies die while the model is asked, so only the third answer comes.
				answer := r.says("Done.")
				answer.Wait = 30 * time.Second
				check(r.script.Add(answer, answer))
				if !stop {
					check(r.script.Add(r.says("Done.")))
				}
				r.when("model ", 5*time.Second, func() {
					r.w.Kill("a")
					r.add("b", 2, Hooks{Recovery: gated{r: r}})
				})
				r.when("counted", 5*time.Second, func() {
					r.w.Kill("b")
					r.add("c", 3, Hooks{Recovery: gated{r: r, park: true}})
				})
				asked, early, tries := 0, 0, int16(0)
				// A run that ends by its row alone has no close entry in its journal, so job.ended does not fit.
				stopped := func() {
					if row := j.row(); row.State != core.RunEnded || row.Outcome != core.OutcomeStopped {
						t.Errorf("the run is %s with the outcome %s, want it stopped", row.State, row.Outcome)
					}
				}
				r.when("park ", time.Second, func() {
					rt := r.w.Runtime("test")
					asked, tries = r.count("model "), j.row().Tries
					j.resume()
					rt.Sleep(time.Minute)
					early = r.count("model ") - asked
					if stop {
						j.send(journal.SignalStop, 1, "")
						j.wake(WakeSignal)
						rt.Sleep(time.Minute)
						stopped() // before its turn
					}
					r.note("turn")
				})
				return func() {
					if tries != runstate.AloneFrom || early != 0 {
						t.Errorf("the run had %d tries and asked the model %d times before its turn: %v", tries, early, r.log)
					}
					var held time.Duration
					for _, iv := range r.db.Intervals(j.rc.Org, j.ref.Run) {
						held += iv.Held()
					}
					if held >= 30*time.Second {
						t.Errorf("the run waited a minute for its turn and held its place for %s", held)
					}
					if stop {
						stopped()
						if kinds := j.kinds(); strings.Contains(kinds, "close") {
							t.Errorf("a run that was stopped before its turn was begun: its journal holds %q", kinds)
						}
						return
					}
					j.ended(core.OutcomeFinished)
					if r.count("through") == 0 || j.row().Tries != 0 {
						t.Errorf("the run has %d tries, and its turn was not given back: %v", j.row().Tries, r.log)
					}
				}
			})
		})
	}
}

// An answer to a question of a script that was there before is replayed, and does not count as getting further. The first
// answer that was not there does.
func TestReplayedAnswerIsNotGettingFurther(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{scripted(), sets(3 * time.Second)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("set", "a")))
			if !r.w.Killed("a") {
				r.w.Kill("a") // the answer to the first question is kept, and the second one was not asked yet
			}
			return one + printed(ask(question("set", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"set"}, "try"), r.says("Done.")))
		r.when("answer set", time.Minute, func() { r.add("b", 2, Hooks{Recovery: tallied{r}}) })
		return func() {
			j.ended(core.OutcomeFinished)
			from := slices.Index(r.log, "counted")
			if from < 0 {
				t.Fatalf("nothing was counted: %v", r.log)
			}
			after := r.log[from:]
			call, further := slices.Index(after, "call set"), slices.Index(after, "further")
			if call < 0 || further < call {
				t.Errorf("the run got further before its first new answer: %v", after)
			}
			if n := j.row().Tries; n != 0 {
				t.Errorf("the run has %d tries", n)
			}
		}
	})
}
