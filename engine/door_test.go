package engine

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
)

// The tests of this file are about the end of a yes that a run gets while it keeps its place (Engine.Approve, GR667).

// A run waits for a yes and gets one, and the answers about its rights take 20 seconds each, two of them in front of the
// call. A yes that ends before the last answer lets nothing start: the run waits for a new yes, and that one starts the call
// once. A yes whose end is later, or that has none, starts the call.
func TestAYesThatCameWithAnEnd(t *testing.T) {
	const never = time.Duration(0)
	for name, c := range map[string]struct {
		ends  []time.Duration // how long each yes that is handed in together lasts; never is a yes without an end
		takes bool            // the door takes one of them
		runs  bool            // the call starts on it
	}{
		"ends while the run waits for the answer": {ends: []time.Duration{30 * time.Second}, takes: true},
		"ends later":                       {ends: []time.Duration{time.Hour}, takes: true, runs: true},
		"has no end":                       {ends: []time.Duration{never}, takes: true, runs: true},
		"has ended already":                {ends: []time.Duration{-time.Second}},
		"one of two has ended already":     {ends: []time.Duration{-time.Second, time.Hour}, takes: true, runs: true},
		"the one that ends first is taken": {ends: []time.Duration{never, 30 * time.Second}, takes: true},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, time.Hour, []fake.Tool{asks()}, func(r *rig) func() {
				m := r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(r.says("setprice>a"), r.says(allDone)))
				d := digest("setprice", "a")
				went := false
				r.when("journal answer", 10*time.Second, func() {
					rt := r.w.Runtime("test")
					r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: d})
					r.host.Access.Late(20 * time.Second)
					var yeses []port.Yes
					for _, lasts := range c.ends {
						yes := port.Yes{Digest: d}
						if lasts != never {
							yes.Until = rt.Now().Add(lasts)
						}
						yeses = append(yeses, yes)
					}
					if took := m.e.Approve(r.org, j.rc.Run, yeses...); took != c.takes {
						t.Errorf("the door took a yes: %t", took)
					}
					rt.Sleep(50 * time.Second)
					r.host.Access.Late(0)
					if c.runs {
						went = true
						return
					}
					if n := len(r.changes()); n != 0 {
						t.Errorf("%d calls started on a yes that had ended", n)
					}
					// The person is asked again.
					if !m.e.Approve(r.org, j.rc.Run, port.Yes{Digest: d}) {
						t.Error("the run does not wait for a new yes")
					}
					went = true
				})
				return func() {
					if !went || !maps.Equal(r.changes(), once([]string{"a"})) {
						t.Errorf("went %t, and the changes are %v", went, r.changes())
					}
					j.ended(core.OutcomeFinished)
				}
			})
		})
	}
}

// The copy dies while it waits for the answer about the rights, with a yes that it got through the door. The next copy gets
// the same yes with the same end from the host and decides by it: the journal holds no result of the call, so the yes is not
// used, and it counts until its end.
func TestATakeoverDecidesTheSameAboutAYesWithAnEnd(t *testing.T) {
	for name, c := range map[string]struct {
		lasts time.Duration
		runs  bool
	}{
		"its end came":    {lasts: 30 * time.Second},
		"it still counts": {lasts: time.Hour, runs: true},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, time.Hour, []fake.Tool{asks()}, func(r *rig) func() {
				var stored port.Yes
				two := &proving{r: r, resumed: func(run Run) { run.(YesRun).ApproveUntil(stored) }}
				m := r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(r.says("setprice>a"), r.says(allDone)))
				d := digest("setprice", "a")
				went := false
				r.when("journal answer", 10*time.Second, func() {
					rt := r.w.Runtime("test")
					r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: d})
					r.host.Access.Late(20 * time.Second)
					stored = port.Yes{Digest: d, Until: rt.Now().Add(c.lasts)}
					if !m.e.Approve(r.org, j.rc.Run, stored) {
						t.Error("the run did not wait for the yes")
					}
					rt.Sleep(5 * time.Second)
					r.host.Access.Late(0)
					m.rt.Go("close", func() {
						ended, end := context.WithCancel(context.Background())
						end()
						_ = m.k.Drain(ended) // the copy stops at once: no shard is given away
					})
					rt.Sleep(40 * time.Second)
					two.m = r.add("b", 2, Hooks{Lifecycle: two})
					went = true
				})
				return func() {
					if c.runs {
						j.ended(core.OutcomeFinished)
					} else {
						j.parked(core.ParkApproval)
					}
					want := 0
					if c.runs {
						want = 1
					}
					if !went || len(r.changes()) != want || j.row().LastEpoch != 2 {
						t.Errorf("went %t, epoch %d, and the changes are %v", went, j.row().LastEpoch, r.changes())
					}
				}
			})
		})
	}
}
