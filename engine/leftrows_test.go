package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// A replay that ends early closes the rows that it did not run when its call gets its result, not only when the loop ends: a
// later turn can park, and whoever takes the run up after that looks only at the questions of its own turn (FG33).
func TestScriptRowClosedWhenItsReplayEnds(t *testing.T) {
	play(t, 3, 3*time.Hour, []fake.Tool{scripted(), asks()}, func(r *rig) func() {
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		runs := 0
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			if runs++; runs > 1 {
				return "early", ""
			}
			return printed(ask(question("setprice", "a"))), ""
		}
		check(r.script.Add(
			r.runs([]string{"setprice"}, "try"),
			fake.Answer{Parts: []fake.Part{fake.Call("call_next", "setprice", arguments("b"))}, Usage: port.Usage{Input: 100, Output: 10}},
			r.says("Done.")))
		r.when("park approval", time.Hour, func() {
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			j.resume()
		})
		r.when("park approval", 2*time.Hour, func() { // the second park, of the call of the next turn
			j.parked(core.ParkApproval)
			want := []core.ChangeState{core.ChangeRefused, core.ChangePlanned}
			if rows := j.rows(); !slices.Equal(rows, want) || len(r.changes()) != 0 {
				t.Errorf("the rows are %v, want %v; the changes are %v", rows, want, r.changes())
			}
		})
		return nil
	})
}

// A run that parked by its row alone and parks again has a park entry that shows nothing about the park before it. A question
// that the run was in the middle of may have been sent, so when the script does not ask it any more its owner is asked, and
// nobody says it was never sent (FG33).
func TestScriptRowAfterAParkByTheRowAlone(t *testing.T) {
	play(t, 3, 4*time.Hour, []fake.Tool{scripted(), asks()}, func(r *rig) func() {
		life := &proving{r: r, resumed: func(Run) {}}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		runs := 0
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			if runs++; runs > 2 {
				return "early", ""
			}
			return printed(ask(question("setprice", "a"))), ""
		}
		check(r.script.Add(r.runs([]string{"setprice"}, "try"), r.says("Done.")))
		r.when("row setprice planned", time.Second, func() {
			for n := 1; n <= 23; n++ { // the park entry for the yes is not written: the row alone parks the run
				r.w.OnPoint("a", "engine/journal", kernel.Fail().OnlyNth(n))
			}
		})
		r.when("park journal_unavailable", time.Minute, j.resume)
		r.when("park approval", time.Hour, func() {
			r.w.OnPoint("a", "tools/CloseKey", kernel.Fail()) // the owner cannot be asked, so nobody knows
			j.resume()
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if rows := j.rows(); !slices.Equal(rows, []core.ChangeState{core.ChangeUnknown}) || len(r.changes()) != 0 {
				t.Errorf("the row is %v, want unknown; the changes are %v", rows, r.changes())
			}
		}
	})
}
