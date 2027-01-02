package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// The tests of this file are about the three answers about the rights of a run (port.Rights, RC93): only an allowed run
// goes on, a refused one waits for a person, and one about which nobody can tell waits for the service.

// untilParked waits in a task of the test until the run has parked n times in all and is parked. It gives up when the
// run has ended, or after an hour.
func (j *job) untilParked(rt core.Runtime, n int) {
	for range 3600 {
		if state := j.row().State; state == core.RunEnded || state == core.RunParked && len(j.r.parks) >= n {
			return
		}
		rt.Sleep(time.Second)
	}
}

// placeWhenDue gives a parked run a place at its due time and not before, as the platform does. It returns how long the
// run was to wait.
func (j *job) placeWhenDue(rt core.Runtime) time.Duration {
	row := j.row()
	if row.DueAt.IsZero() || !runstate.NeedsHolder(row, row.DueAt) {
		j.r.t.Errorf("no wake of its own finds the run: due %v", row.DueAt)
	}
	wait := row.DueAt.Sub(rt.Now())
	rt.Sleep(wait)
	j.resume()
	return wait
}

// serviceParks fails the test when one of the parks of the run was for another reason than a service that is away.
func (r *rig) serviceParks() {
	r.t.Helper()
	for i, p := range r.parks {
		if p.Reason != core.ParkServiceDown {
			r.t.Errorf("park %d is for %s", i+1, p.Reason)
		}
	}
}

// A host that cannot tell parks the run with a due time that grows, before anything leaves. When the host says yes, the
// run goes on once, and no person was asked.
func TestAHostThatCannotTellThenAllows(t *testing.T) {
	play(t, 3, time.Hour, []fake.Tool{looks(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.host.Access.Force(port.RightsNotKnown)
		check(r.script.Add(r.says("look>a"), r.says(allDone)))
		went := false
		rt := r.w.Runtime("test")
		rt.Go("platform", func() {
			j.untilParked(rt, 1)
			j.parked(core.ParkServiceDown)
			first := j.placeWhenDue(rt) // the host still cannot tell: it is asked anew, and nothing begins
			j.untilParked(rt, 2)
			if n := r.count("model ") + r.count("call look"); n != 0 {
				t.Errorf("%d model steps and calls began without an answer", n)
			}
			r.host.Access.Unforce()
			if second := j.placeWhenDue(rt); second < first+30*time.Second {
				t.Errorf("the pauses %v and %v do not grow", first, second)
			}
			went = true
		})
		return func() {
			j.ended(core.OutcomeFinished)
			r.serviceParks()
			if m, c := r.count("model "), r.count("call look"); !went || len(r.parks) != 2 || m != 2 || c != 1 {
				t.Errorf("went %t: %d parks, %d model steps, %d calls", went, len(r.parks), m, c)
			}
		}
	})
}

// A run that waited for a host that could not tell is refused when the host says no after all: it then waits for a person.
func TestAHostThatCannotTellThenRefuses(t *testing.T) {
	play(t, 3, time.Hour, nil, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.host.Access.Force(port.RightsNotKnown)
		check(r.script.Add(r.says(allDone)))
		went := false
		rt := r.w.Runtime("test")
		rt.Go("platform", func() {
			j.untilParked(rt, 1)
			j.parked(core.ParkServiceDown)
			r.host.Access.TakeAway(j.rc.Run, "the person left")
			r.host.Access.Unforce()
			j.placeWhenDue(rt)
			j.untilParked(rt, 2)
			went = true
		})
		return func() {
			j.parked(core.ParkNeedsApprovalAgain)
			if n := r.count("model "); !went || n != 0 {
				t.Errorf("went %t, and %d model steps began", went, n)
			}
		}
	})
}

// The zero value of an answer, and a number that has no name, count as not known: nothing leaves.
func TestOnlyAllowedLetsARunGoOn(t *testing.T) {
	var unset port.Rights
	for name, may := range map[string]port.Rights{"the zero value": unset, "a number without a name": 200} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 30*time.Second, []fake.Tool{looks(0)}, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				r.host.Access.Force(may)
				check(r.script.Add(r.says("look>a"), r.says(allDone)))
				return func() {
					j.parked(core.ParkServiceDown)
					if j.row().DueAt.IsZero() {
						t.Error("the run has no due time")
					}
					if n := r.count("model ") + r.count("call look"); n != 0 {
						t.Errorf("%d model steps and calls began", n)
					}
				}
			})
		})
	}
}

// In the middle of a turn, an answer that is not a yes holds back what comes next: the second change, or the next model
// step. A refusal waits for a person. A host that cannot tell is asked again, and the run does the rest once.
func TestNoYesInTheMiddleOfATurn(t *testing.T) {
	for name, c := range map[string]struct {
		refuse bool
		says   []string
		after  string // the entry of the log behind which the answer changes
		held   string // what must not have begun while the run is parked
		began  int    // how often held had begun then
	}{
		"refused before a change":            {refuse: true, says: []string{"set>a", "set>b"}, after: "call set", held: "call set", began: 1},
		"not known before a change":          {says: []string{"set>a", "set>b"}, after: "call set", held: "call set", began: 1},
		"not known before the next step":     {says: []string{"look>a"}, after: "call look", held: "model ", began: 1},
		"refused before the next model step": {refuse: true, says: []string{"look>a"}, after: "call look", held: "model ", began: 1},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, time.Hour, []fake.Tool{looks(2 * time.Second), sets(2 * time.Second)}, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(r.says(c.says...), r.says(allDone)))
				r.when(c.after, 500*time.Millisecond, func() {
					if c.refuse {
						r.host.Access.TakeAway(j.rc.Run, "the person left")
					} else {
						r.host.Access.Force(port.RightsNotKnown)
					}
				})
				went := false
				rt := r.w.Runtime("test")
				rt.Go("platform", func() {
					j.untilParked(rt, 1)
					if n := r.count(c.held); n != c.began {
						t.Errorf("%d times %q, want %d", n, c.held, c.began)
					}
					if !c.refuse {
						j.parked(core.ParkServiceDown)
						r.host.Access.Unforce()
						j.placeWhenDue(rt)
					}
					went = true
				})
				return func() {
					if !went {
						t.Error("the run never parked")
					}
					if c.refuse {
						j.parked(core.ParkNeedsApprovalAgain)
						return
					}
					j.ended(core.OutcomeFinished)
					r.serviceParks()
					if n := r.count("call"); n != len(c.says) {
						t.Errorf("%d calls ran, want %d", n, len(c.says))
					}
					if n := r.count("model "); n != 2 {
						t.Errorf("%d model steps were taken, want 2", n)
					}
				}
			})
		})
	}
}

// A hook is told that a run about which nobody can tell may not act now. No other park for a service says that.
func TestAHookHearsNotAllowedWhenNobodyCanTell(t *testing.T) {
	if !errors.Is(parks(core.ParkServiceDown, NoteRightsUnknown), ErrNotAllowed) {
		t.Error("a run about which nobody can tell is not ErrNotAllowed")
	}
	if errors.Is(parks(core.ParkServiceDown, NoteDefinitionsAway), ErrNotAllowed) {
		t.Error("a park for the definitions is ErrNotAllowed")
	}
}
