package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// The tests of this file are about a right that is taken away, and an emergency stop that comes, while a turn runs (AD21, RC93):
// no call and no try of a model step begins after it.

const whyNot = "nobody may do this now"

// no is a way in which a run loses what it may do.
type no struct {
	stop, right bool
	why         core.ParkReason
}

var noes = map[string]no{
	"an emergency stop": {stop: true, why: core.ParkEmergencyStop},
	"a right":           {right: true, why: core.ParkNeedsApprovalAgain},
	"both":              {stop: true, right: true, why: core.ParkEmergencyStop},
}

func (n no) comes(j *job) {
	if n.right {
		j.r.host.Access.TakeAway(j.rc.Run, whyNot)
	}
	if n.stop {
		j.r.host.Definitions.Stop(fake.AgentGardener, whyNot)
	}
}

func (n no) goes(j *job) {
	j.r.host.Access.GiveBack(j.rc.Run)
	j.r.host.Definitions.Stop(fake.AgentGardener, "")
}

// everyNo plays a scenario with each of them.
func everyNo(t *testing.T, until time.Duration, tools []fake.Tool, build func(r *rig, n no) (after func())) {
	for name, n := range noes {
		t.Run(name, func(t *testing.T) {
			play(t, 5, until, tools, func(r *rig) func() { return build(r, n) })
		})
	}
}

// held fails the test when the run is not parked for this reason with this journal and so many calls, or when a row of a call
// that did not start says anything else than planned. After a takeover a call has a row of each copy, and the last one counts.
func (j *job) held(n no, kinds string, calls, planned int) {
	j.r.t.Helper()
	j.parked(n.why)
	if got := j.kinds(); got != kinds {
		j.r.t.Errorf("the journal is %s, want %s", got, kinds)
	}
	if got := j.r.count("call"); got != calls {
		j.r.t.Errorf("%d calls began, want %d", got, calls)
	}
	last := map[uint16]runstate.ChangeRow{}
	for _, row := range must(j.r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order)) {
		if row.Key.Epoch >= last[row.Key.Call].Key.Epoch {
			last[row.Key.Call] = row
		}
	}
	got := 0
	for _, row := range last {
		switch row.State {
		case core.ChangePlanned:
			got++
		case core.ChangeDone:
		default:
			j.r.t.Errorf("the row of call %d is %s", row.Key.Call, row.State)
		}
	}
	if got != planned {
		j.r.t.Errorf("%d rows are planned, want %d", got, planned)
	}
}

// goesOn lifts the no at a time, and brings the run back.
func (j *job) goesOn(n no, at time.Duration, held func()) {
	rt := j.r.w.Runtime("test")
	rt.Go("goes on", func() {
		rt.Sleep(at)
		held()
		n.goes(j)
		j.resume()
	})
}

// Of an answer with a read and two changes the read runs when the no comes. Its result is written; neither change is sent, and
// the model hears nothing of it. When the run comes back, the two changes are made, each once.
func TestANoDuringTheCallsOfAnAnswer(t *testing.T) {
	everyNo(t, 3*time.Minute, []fake.Tool{looks(2 * time.Second), sets(2 * time.Second)}, func(r *rig, n no) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("look>a", "set>a", "set>b"), r.says(allDone)))
		r.when("call look", 500*time.Millisecond, func() { n.comes(j) })
		j.goesOn(n, time.Minute, func() { j.held(n, "open answer results park", 1, 2) })
		return func() {
			j.ended(core.OutcomeFinished)
			j.grows()
			if got := r.changes(); r.count("call look") != 1 || got["a"] != 1 || got["b"] != 1 {
				t.Errorf("%d reads, changes %v", r.count("call look"), got)
			}
			if strings.Contains(j.texts(), whyNot) {
				t.Errorf("the model was told: %s", j.texts())
			}
		}
	})
}

// The calls that change something stand in front of each other as well: the first change runs to its end and its row says so.
func TestANoDuringAChange(t *testing.T) {
	everyNo(t, time.Minute, []fake.Tool{sets(2 * time.Second), looks(0)}, func(r *rig, n no) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("set>a", "set>b", "look>a")))
		r.when("call set", 500*time.Millisecond, func() { n.comes(j) })
		return func() {
			j.held(n, "open answer results park", 1, 1)
			if got := r.changes(); got["a"] != 1 || len(got) != 1 {
				t.Errorf("the changes are %v", got)
			}
		}
	})
}

// Four reads share two places. The no comes while two run: they end and are written, and the two that wait do not start.
func TestANoWhileReadsWaitForAPlace(t *testing.T) {
	everyNo(t, 3*time.Minute, []fake.Tool{looks(2 * time.Second)}, func(r *rig, n no) func() {
		r.config.Tools.ParallelReads = 2
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("look>a", "look>b", "look>c", "look>d"), r.says(allDone)))
		r.when("call look", 500*time.Millisecond, func() { n.comes(j) })
		j.goesOn(n, time.Minute, func() { j.held(n, "open answer results park", 2, 0) })
		return func() {
			j.ended(core.OutcomeFinished)
			if r.count("call look") != 4 {
				t.Errorf("%d reads began, want each of the four once", r.count("call look"))
			}
		}
	})
}

// around stands in front of every call and runs fn there.
type around struct {
	n  int // the calls that were asked about
	fn func()
}

func (a *around) Before(context.Context, Run, toolcall.Planned) (*Refusal, error) {
	a.n++
	a.fn()
	return nil, nil
}

func (*around) After(_ context.Context, _ Run, _ toolcall.Planned, r port.ToolResult) (port.ToolResult, error) {
	return r, nil
}

// The no comes after the first question about a call, while the hook looks at it. The second question, the last thing before the
// call, holds it back. A call that may not run is not shown to the hook, so nobody is asked for a yes to it.
func TestANoBetweenTheCheckAndTheCall(t *testing.T) {
	for name, what := range map[string]string{"a change": "set", "a reading call": "look"} {
		t.Run(name, func(t *testing.T) {
			everyNo(t, time.Minute, []fake.Tool{looks(0), sets(0)}, func(r *rig, n no) func() {
				var j *job
				hook := &around{fn: func() { n.comes(j) }}
				r.add("a", 1, Hooks{Calls: hook})
				j = r.place(nil)
				check(r.script.Add(r.says(what+">a", "set>b")))
				return func() {
					j.held(n, "open answer park", 0, strings.Count(what+" set", "set"))
					if hook.n != 1 {
						t.Errorf("the hook was asked about %d calls, want the first one only", hook.n)
					}
				}
			})
		})
	}
}

// A call that would wait for a yes comes after the one that runs when the no comes. It is not shown to the hook, and nobody is asked
// for a yes: the run parks for the no.
func TestNobodyIsAskedForAYesAfterANo(t *testing.T) {
	everyNo(t, time.Minute, []fake.Tool{looks(2 * time.Second), asks()}, func(r *rig, n no) func() {
		hook := &around{fn: func() {}}
		r.add("a", 1, Hooks{Calls: hook})
		j := r.place(nil)
		check(r.script.Add(r.says("look>a", "setprice>a")))
		r.when("call look", 500*time.Millisecond, func() { n.comes(j) })
		return func() {
			j.held(n, "open answer results park", 1, 1)
			if hook.n != 1 {
				t.Errorf("the hook was asked about %d calls, want the read only", hook.n)
			}
		}
	})
}

// A yes that comes after the no does not let the call run.
func TestAYesAfterTheRightIsGone(t *testing.T) {
	everyNo(t, 2*time.Minute, []fake.Tool{asks()}, func(r *rig, n no) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("setprice>a")))
		said := false
		r.when("journal answer", 10*time.Second, func() {
			n.comes(j)
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			said = m.e.Approve(r.org, j.rc.Run, port.Yes{Digest: digest("setprice", "a")})
		})
		return func() {
			if !said {
				t.Error("the run did not wait for the yes")
			}
			j.held(n, "open answer park", 0, 1)
		}
	})
}

// The calls that a dead copy left are asked for like every other one, whether the no comes before the next copy takes the run or
// while it makes the first of them.
func TestANoForTheCallsAfterATakeover(t *testing.T) {
	for name, c := range map[string]struct {
		during bool
		kinds  string
		calls  int
	}{
		"before the takeover": {false, "open answer open park", 1},
		"during a call of it": {true, "open answer open results park", 2},
	} {
		t.Run(name, func(t *testing.T) {
			everyNo(t, 3*time.Minute, []fake.Tool{looks(5 * time.Second), sets(0)}, func(r *rig, n no) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(r.says("look>a", "set>a", "set>b")))
				r.when("call look", 500*time.Millisecond, func() {
					r.w.Kill("a")
					if !c.during {
						n.comes(j)
					}
					r.add("b", 2, Hooks{})
				})
				rt := r.w.Runtime("test")
				rt.Go("during", func() {
					for c.during && r.count("call look") < 2 {
						rt.Sleep(20 * time.Millisecond)
					}
					if c.during {
						n.comes(j)
					}
				})
				return func() { j.held(n, c.kinds, c.calls, 2) }
			})
		})
	}
}

// The waits between the tries of a model step can take minutes. A no that comes in one of them ends the tries (RC74).
func TestANoBetweenTheTriesOfAStep(t *testing.T) {
	everyNo(t, 3*time.Minute, []fake.Tool{looks(0)}, func(r *rig, n no) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(fake.Answer{Refuse: port.ErrBusy{RetryAfter: 20 * time.Second}}, r.says(allDone)))
		r.when("model", 5*time.Second, func() { n.comes(j) })
		j.goesOn(n, time.Minute, func() {
			j.held(n, "open park", 0, 0)
			if got := r.count("model"); got != 1 {
				t.Errorf("the model was asked %d times, want once", got)
			}
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if got := j.kinds(); got != "open park open answer close" {
				t.Errorf("the journal is %s", got)
			}
		}
	})
}

// compacting is a context hook that takes its time in front of a step, as a compaction does. The no comes meanwhile.
type compacting struct {
	plainContext
	fn func()
}

func (c compacting) BeforeStep(context.Context, ContextRun) error {
	c.fn()
	return nil
}

// The first try of a step is asked for as well.
func TestANoBeforeTheFirstTryOfAStep(t *testing.T) {
	everyNo(t, time.Minute, []fake.Tool{looks(0)}, func(r *rig, n no) func() {
		var j *job
		r.add("a", 1, Hooks{Context: compacting{fn: func() { n.comes(j) }}})
		j = r.place(nil)
		check(r.script.Add(r.says(allDone)))
		return func() {
			j.held(n, "open park", 0, 0)
			if got := r.count("model"); got != 0 {
				t.Errorf("the model was asked %d times", got)
			}
		}
	})
}
