package external

import (
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// noes are the ways in which a run loses what it may do, with the reason to park.
var noes = map[string]struct {
	comes func(r *rig, rc port.RunContext)
	why   core.ParkReason
}{
	"an emergency stop": {func(r *rig, _ port.RunContext) { r.host.Definitions.Stop(fake.AgentGardener, "it misbehaves") }, core.ParkEmergencyStop},
	"a right":           {func(r *rig, rc port.RunContext) { r.host.Access.TakeAway(rc.Run, "the owner left") }, core.ParkNeedsApprovalAgain},
}

// Three changes of a loop waited at the same moment, so they run one after the other as one answer. The no comes during the first:
// it ends and gets its result, the other two do not start, and the loop is told to end (AD21).
func TestANoDuringTheCallsOfALoop(t *testing.T) {
	for name, no := range noes {
		t.Run(name, func(t *testing.T) {
			play(t, 8, 2*time.Minute, tools(), func(r *rig) func() {
				r.add("a", 1)
				rc := r.place()
				h := r.hand()
				var got []engine.ExternalResult
				r.later(5*time.Second, func() { h.sends(rc, "look>x") }) // 300 ms, in which the changes come
				r.later(5050*time.Millisecond, func() { got = h.asks(rc, "set>a", "set>b", "set>c") })
				r.later(5500*time.Millisecond, func() { no.comes(r, rc) })
				return func() {
					r.parkedFor(rc, no.why)
					rows := r.rows(rc)
					slices.Sort(rows)
					if n := len(r.host.Owner.Changes()); n != 1 || !slices.Equal(rows, []string{"done", "planned", "planned"}) {
						t.Errorf("%d changes were made, and the rows are %v", n, rows)
					}
					made := 0
					for _, one := range got {
						if one.Result.Status == port.ToolOK {
							made++
						}
						if !one.Stop {
							t.Errorf("the loop was not told to end: %+v", one)
						}
					}
					if len(got) != 3 || made != 1 {
						t.Errorf("the loop got %+v", got)
					}
				}
			})
		})
	}
}

// The copy died before a call of the loop ran. The next one makes it, together with the call that the loop asks for now. The no comes
// during the first of the two: the second does not start.
func TestANoDuringTheCallsAfterATakeover(t *testing.T) {
	for name, no := range noes {
		t.Run(name, func(t *testing.T) {
			play(t, 8, 3*time.Minute, tools(), func(r *rig) func() {
				r.add("a", 1)
				rc := r.place()
				h := r.hand()
				r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(3)) // the answer entry with the first call
				var got []engine.ExternalResult
				r.later(5*time.Second, func() { h.sends(rc, "set>a") })
				r.later(6*time.Second, func() { r.add("b", 2) })
				r.later(50*time.Second, func() { got = h.asks(rc, "set>b") })
				r.later(50*time.Second+200*time.Millisecond, func() { no.comes(r, rc) })
				return func() {
					if !r.w.Killed("a") {
						t.Fatal("the copy did not die")
					}
					r.parkedFor(rc, no.why)
					r.changedOnce("a")
					if len(got) != 1 || got[0].Result.Status == port.ToolOK || !got[0].Stop {
						t.Errorf("the second call got %+v", got)
					}
				}
			})
		})
	}
}
