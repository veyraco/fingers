package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

// handleRows answers the first two tries to begin a run with an error of the case.
type handleRows struct {
	runstate.Store
	begins *int
	other  error // when set, BeginRun answers with it instead of the store, for the first two times
}

func (s handleRows) BeginRun(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID) (runstate.RunRow, error) {
	*s.begins++
	if s.other != nil && *s.begins <= 2 {
		return runstate.RunRow{}, s.other
	}
	return s.Store.BeginRun(ctx, f, org, run)
}

// A run whose handle does not open gives its place back: at once when it is lost, else after Config.HandleFor. It parks by
// its row alone, so nothing of its journal is written, and with a new handle it goes on.
func TestARunWhoseHandleDoesNotOpenParks(t *testing.T) {
	for name, c := range map[string]struct {
		why           error
		before, after time.Duration // the run is still placed at before, and parked at after
	}{
		"not now": {runstate.ErrHandle, 50 * time.Second, 62 * time.Second},
		"never":   {runstate.ErrHandleLost, 0, time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 1, 3*time.Minute, nil, func(r *rig) func() {
				m := r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.db.SetHandleFault(r.org, j.rc.Run, c.why))
				check(r.script.Add(r.says("done")))
				rt := r.w.Runtime("test")
				rt.Go("handle", func() {
					if c.before > 0 {
						rt.Sleep(c.before)
						if s := j.row().State; s != core.RunPlaced {
							t.Errorf("after %v the run is %s", c.before, s)
						}
					}
					rt.Sleep(c.after - c.before)
					j.parked(core.ParkHandleUnavailable)
					if got := j.kinds(); got != "" {
						t.Errorf("the journal of the parked run is %q", got)
					}
					j.resume()
				})
				return func() {
					j.ended(core.OutcomeFinished)
					if n := m.e.Stats().HandleParks; n != 1 {
						t.Errorf("%d parks for a handle are counted", n)
					}
				}
			})
		})
	}
}

// A handle that opens again within the time does not park the run.
func TestAHandleThatOpensAgainKeepsTheRun(t *testing.T) {
	play(t, 1, 2*time.Minute, nil, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.db.SetHandleFault(r.org, j.rc.Run, runstate.ErrHandle))
		check(r.script.Add(r.says("done")))
		rt := r.w.Runtime("test")
		rt.Go("handle", func() {
			rt.Sleep(30 * time.Second)
			check(r.db.SetHandleFault(r.org, j.rc.Run, nil))
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if n := m.e.Stats().HandleParks; n != 0 {
				t.Errorf("%d parks for a handle are counted", n)
			}
		}
	})
}

// A stop does not wait for the handle: the run ends by its row. So does a stop of a run that parked for its handle.
func TestAStopEndsARunWhoseHandleDoesNotOpen(t *testing.T) {
	for name, after := range map[string]time.Duration{"while it waits": 10 * time.Second, "while it is parked": 90 * time.Second} {
		t.Run(name, func(t *testing.T) {
			play(t, 1, 3*time.Minute, nil, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.db.SetHandleFault(r.org, j.rc.Run, runstate.ErrHandle))
				rt := r.w.Runtime("test")
				rt.Go("stop", func() {
					rt.Sleep(after)
					j.send(journal.SignalStop, 1, "")
					j.wake(WakeSignal)
					rt.Sleep(15 * time.Second)
					if s := j.row().State; s != core.RunEnded {
						t.Errorf("15 s after the stop the run is %s", s)
					}
				})
				return func() {
					// Not job.ended: a run that ends by its row alone has no close entry.
					if row := j.row(); row.State != core.RunEnded || row.Outcome != core.OutcomeStopped {
						t.Errorf("the run is %s with the outcome %s, want stopped", row.State, row.Outcome)
					}
					if got := j.kinds(); got != "" {
						t.Errorf("the journal is %q", got)
					}
				}
			})
		})
	}
}

// Every other error of the store is tried until it is over, however long the handle time is: it parks nothing.
func TestAnotherErrorOfTheStoreParksNothing(t *testing.T) {
	play(t, 1, time.Minute, nil, func(r *rig) func() {
		begins := 0
		r.config.HandleFor = time.Millisecond
		m := r.add("a", 1, Hooks{})
		m.e.d.State = handleRows{Store: m.e.d.State, begins: &begins, other: errors.New("away")}
		j := r.place(nil)
		check(r.script.Add(r.says("done")))
		return func() {
			j.ended(core.OutcomeFinished)
			if n := m.e.Stats().HandleParks; n != 0 || begins != 3 {
				t.Errorf("%d parks for a handle, %d tries to begin", n, begins)
			}
		}
	})
}
