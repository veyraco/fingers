package engine

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
)

// sends returns a changing tool whose calls the host can hold.
func sends() fake.Tool { return tool("send", core.EffectRepeatableWithKey, 0) }

// lines returns what the people of the task read about the run.
func (j *job) lines() string {
	var out []string
	for _, e := range j.r.host.Updates.Of(j.r.org, j.rc.Task) {
		out = append(out, e.Text)
	}
	return strings.Join(out, " | ")
}

// planned returns the key of the one change that the run has a row for.
func (j *job) planned() core.ToolKey {
	rows := must(j.r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order))
	if len(rows) != 1 {
		j.r.t.Errorf("the changes of the order are %+v", rows)
		return core.ToolKey{}
	}
	return rows[0].Key
}

// once fails the test unless the first call of the first turn made its change exactly once, and returns its key.
func (j *job) once() core.ToolKey {
	j.r.t.Helper()
	changes := j.r.host.Owner.Changes()
	if len(changes) != 1 || changes[0].Key.Run != j.rc.Run || changes[0].Key.Turn != 1 || changes[0].Key.Call != 1 {
		j.r.t.Errorf("the changes are %+v", changes)
		return core.ToolKey{}
	}
	return changes[0].Key
}

// A call that the host holds, for a connection that is away or a limit that is closed, travels the path of an approval
// (S-101, U18): the run keeps its place for a while and then parks, the yes comes from the host, through Engine.Approve or
// through the answers of a run that goes on, and the call is made once with its key. Its line and its park reason are its
// own, so nobody reads that a person has to approve it. A call that a person has to approve as well reads and parks as one
// that waits for a person.
func TestACallTheHostHolds(t *testing.T) {
	const done = "Waiting: send a | Started: send a | Done: send a"

	t.Run("a yes while the run keeps its place", func(t *testing.T) {
		play(t, 3, 10*time.Minute, []fake.Tool{sends()}, func(r *rig) func() {
			m := r.add("a", 1, Hooks{})
			r.host.Tools.Hold("send", true)
			j := r.place(nil)
			check(r.script.Add(r.says("send>a"), r.says(allDone)))
			r.when("journal answer", 30*time.Second, func() {
				if len(r.changes()) != 0 {
					t.Error("a held call was made")
				}
				r.host.Tools.Hold("send", false) // the connection is back
				r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("send", "a")})
				if !m.e.Approve(r.org, j.rc.Run, digest("send", "a")) {
					t.Error("the run does not wait for this call")
				}
			})
			return func() {
				j.ended(core.OutcomeFinished)
				j.once()
				if r.count("park") != 0 || j.lines() != done {
					t.Errorf("%d parks, and the lines are %q", r.count("park"), j.lines())
				}
			}
		})
	})

	t.Run("parked, and woken with the yes", func(t *testing.T) {
		play(t, 3, 40*time.Minute, []fake.Tool{sends()}, func(r *rig) func() {
			life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("send", "a")) }}
			life.m = r.add("a", 1, Hooks{Lifecycle: life})
			r.host.Tools.Hold("send", true)
			j := r.place(nil)
			check(r.script.Add(r.says("send>a"), r.says(allDone)))
			var before core.ToolKey
			r.when("park host_holds", 20*time.Minute, func() {
				j.parked(core.ParkHostHolds)
				if got := j.lines(); got != "Waiting: send a" || len(r.changes()) != 0 {
					t.Errorf("the lines are %q, and the changes are %v", got, r.changes())
				}
				before = j.planned()
				r.host.Tools.Hold("send", false)
				r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("send", "a")})
				j.resume()
			})
			return func() {
				j.ended(core.OutcomeFinished)
				j.grows()
				if key := j.once(); key != before {
					t.Errorf("the call was planned with the key %s and made with %s", before, key)
				}
				if got := j.kinds(); got != "open answer park open results answer close" || j.lines() != done {
					t.Errorf("the journal is %s, and the lines are %q", got, j.lines())
				}
				held := r.db.Intervals(r.org, j.rc.Run)
				if len(held) != 2 {
					t.Fatalf("the place was held in %+v", held)
				}
				if d := held[0].Held() - 3*time.Minute; d < -3*time.Second || d > 3*time.Second {
					t.Errorf("the run kept its place for %v, want three minutes", held[0].Held())
				}
				var record bytes.Buffer
				check(journal.Pack(context.Background(), r.kept, r.sealer(), j.ref, &record))
				if strings.Contains(record.String(), `"type":"approval"`) {
					t.Errorf("the record says that a person answered:\n%s", record.String())
				}
			}
		})
	})

	t.Run("woken with the yes, and taken over", func(t *testing.T) {
		play(t, 5, 15*time.Minute, []fake.Tool{sends()}, func(r *rig) func() {
			yes := func(run Run) { run.Approve(digest("send", "a")) }
			one, two := &proving{r: r, resumed: yes}, &proving{r: r, resumed: yes}
			one.m = r.add("a", 1, Hooks{Lifecycle: one})
			r.host.Tools.Hold("send", true)
			j := r.place(nil)
			check(r.script.Add(r.says("send>a"), r.says(allDone)))
			r.when("park host_holds", time.Minute, func() {
				r.w.OnPoint("a", "runstate/BeginRun/answer", kernel.KillHere())
				r.host.Tools.Hold("send", false)
				r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("send", "a")})
				j.resume()
			})
			test := r.w.Runtime("test")
			test.Go("next", func() {
				for !r.w.Killed("a") {
					test.Sleep(time.Second)
				}
				two.m = r.add("b", 2, Hooks{Lifecycle: two})
			})
			return func() {
				j.ended(core.OutcomeFinished)
				j.once()
				if r.count("park") != 1 || j.lines() != done {
					t.Errorf("%d parks, and the lines are %q", r.count("park"), j.lines())
				}
			}
		})
	})

	t.Run("a person has to approve it too", func(t *testing.T) {
		play(t, 3, 40*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
			life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
			life.m = r.add("a", 1, Hooks{Lifecycle: life})
			r.host.Tools.Hold("setprice", true)
			j := r.place(nil)
			check(r.script.Add(r.says("setprice>a"), r.says(allDone)))
			r.when("park approval", 20*time.Minute, func() {
				j.parked(core.ParkApproval)
				if got := j.lines(); got != "Needs approval: setprice a" {
					t.Errorf("the lines are %q", got)
				}
				r.host.Tools.Hold("setprice", false)
				r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
				j.resume()
			})
			return func() {
				j.ended(core.OutcomeFinished)
				j.once()
				if got := j.lines(); got != "Needs approval: setprice a | Started: setprice a | Done: setprice a" {
					t.Errorf("the lines are %q", got)
				}
			}
		})
	})

	// The plan of the second attempt says only that the host holds the call. The engine adds the person, and the line and
	// the park reason follow what the engine adds, so the host does not give its own yes to a call that needs a person.
	t.Run("another outside change than the one of an earlier attempt", func(t *testing.T) {
		send := sends()
		send.Scope = core.ScopeOutside
		play(t, 3, 40*time.Minute, []fake.Tool{send}, func(r *rig) func() {
			life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("send", "a")) }}
			life.m = r.add("a", 1, Hooks{Lifecycle: life})
			j := r.place(nil)
			// The first attempt sends something else to the same target, and then its model step breaks.
			sent, broken := r.says(), r.says("I go on.")
			sent.Parts = append(sent.Parts, fake.Call("call_earlier", "send", `{"id":"a","v":1}`))
			broken.Break = errors.New("the line is dead")
			check(r.script.Add(sent, broken, r.says("send>a"), r.says(allDone)))
			var next *job
			r.when("fail", time.Second, func() {
				j.ended(core.OutcomeFailed)
				r.host.Tools.Hold("send", true)
				old, rc := j.row(), j.rc
				rc.Run = must(r.ids.New())
				check(r.db.MoveOrder(r.org, rc.Order, core.OrderQueued))
				check(r.db.PlaceRun(runstate.RunRow{
					Org: r.org, ID: rc.Run, Order: rc.Order, Loop: old.Loop, Manifest: old.Manifest, ManifestHash: old.ManifestHash,
					JobHandle: rc.Handle,
				}))
				next = &job{r: r, rc: rc, ref: journal.Ref{Org: r.org, Run: rc.Run}}
			})
			const asked = "Started: send a | Done: send a | Needs approval: send a"
			r.when("park ", 20*time.Minute, func() {
				next.parked(core.ParkApproval)
				if got := next.lines(); got != asked || len(r.host.Owner.Changes()) != 1 {
					t.Errorf("the lines are %q, and the changes are %v", got, r.changes())
				}
				r.host.Tools.Hold("send", false)
				r.host.Tools.Approve(next.rc, port.ToolPlan{Digest: digest("send", "a")})
				next.resume()
			})
			return func() {
				if next == nil {
					t.Fatal("there was no second attempt")
				}
				next.ended(core.OutcomeFinished)
				changes := r.host.Owner.Changes()
				if len(changes) != 2 || changes[1].Key.Run != next.rc.Run || next.lines() != asked {
					t.Errorf("the changes are %+v, and the lines are %q", changes, next.lines())
				}
			}
		})
	})
}
