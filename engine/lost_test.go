package engine

import (
	"context"
	"errors"
	"slices"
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

// A change whose row is done and whose result nobody knows any more parks the run, and the person who is asked can answer:
// go on without the result (FG33). The call is never made again, the change counts once, the model is told that the result
// is lost, one answer is taken, and an owner that knows the result again after the answer changes nothing (FG58, FG59). The
// same holds for a call of the model and for a question of a script.
func TestAPersonGoesOnWithoutALostResult(t *testing.T) {
	child := core.OrderID{0xc1}
	for name, c := range map[string]struct {
		tool            fake.Tool
		script, ownerOn bool
	}{
		"a call of the model":                          {tool: sets(0)},
		"a call that placed a sub-job":                 {tool: places(child)},
		"a question of a script":                       {tool: sets(0), script: true},
		"a question that placed a sub-job":             {tool: places(child), script: true},
		"a call, and the owner answers afterwards":     {tool: sets(0), ownerOn: true},
		"a question, and the owner answers afterwards": {tool: sets(0), script: true, ownerOn: true},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 30*time.Minute, []fake.Tool{scripted(), c.tool}, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				asked := c.tool.Def.Name
				if asked == "order" {
					j.subJob(child)
				}
				first := r.says(asked + ">a")
				if c.script {
					r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
						return printed(ask(question(asked, "a"))), ""
					}
					first = r.runs([]string{asked}, "try")
				}
				check(r.script.Add(first, r.says("Done.")))
				r.w.OnPoint("a", "runstate/SettleChange/answer", kernel.KillHere().OnlyNth(1))
				r.when("call "+asked, time.Minute, func() {
					r.host.Owner.Forget()
					r.add("b", 2, Hooks{})
				})
				r.when("park change_unknown", time.Minute, func() {
					row := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order))[0]
					if err := r.db.DecideChange(j.rc.Org, row.Key, true, ""); err != nil {
						t.Errorf("the answer of the person is refused: %v", err)
						j.send(journal.SignalStop, 1, "")
						return
					}
					if err := r.db.DecideChange(j.rc.Org, row.Key, true, ""); !errors.Is(err, runstate.ErrState) {
						t.Errorf("a second answer: %v", err)
					}
					if c.ownerOn {
						r.host.Owner.Remember()
					}
					j.resume()
				})
				return func() {
					j.ended(core.OutcomeFinished)
					if got := r.changes(); got["a"] != 1 || r.count("call ") != 1 && !c.script {
						t.Errorf("the changes are %v", got)
					}
					if rows := j.rows(); !slices.Equal(rows, []core.ChangeState{core.ChangeDone}) {
						t.Errorf("the rows are %v", rows)
					}
					if n := r.count("park change_unknown"); n != 1 {
						t.Errorf("the run parked %d times to ask a person, want 1; the journal is %s", n, j.kinds())
					}
					if n := r.count("park sub_job"); n != 0 {
						t.Errorf("the run waited for a sub-job that nobody can name")
					}
					if n := j.changesCounted(); n != 1 {
						t.Errorf("the run counts %d changes, want 1", n)
					}
					for _, told := range []string{"What it returned is lost", "not known whether it runs"} {
						if n := strings.Count(j.texts(), told); n != 1 {
							t.Errorf("the model was told %q %d times:\n%s", told, n, j.texts())
						}
					}
				}
			})
		})
	}
}

// "The change was not made" is no answer about a change whose row says that it was made: taken, it would let the call run a
// second time (FG33). A result of the platform is refused as well, because the engine tells the model what is known.
func TestALostResultIsNeverTurnedIntoNotMade(t *testing.T) {
	play(t, 3, 30*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("set>a"), r.says("set>a"), r.says("Done.")))
		r.w.OnPoint("a", "runstate/SettleChange/answer", kernel.KillHere().OnlyNth(1))
		r.when("call set", time.Minute, func() {
			r.host.Owner.Forget()
			r.add("b", 2, Hooks{})
		})
		r.when("park change_unknown", time.Minute, func() {
			row := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order))[0]
			if err := r.db.DecideChange(j.rc.Org, row.Key, false, ""); err != nil {
				j.send(journal.SignalStop, 1, "")
				return
			}
			t.Errorf("a change that was made was answered as not made")
			j.resume()
		})
		return func() {
			if got := r.changes(); got["a"] != 1 {
				t.Errorf("the changes are %v", got)
			}
		}
	})
}

// A lost result that a later attempt gets tells of a change that was counted before, so it counts none again. One of the
// attempt itself counts.
func TestAReusedLostResultCountsNoChange(t *testing.T) {
	if questionChanged(core.EffectRepeatableWithKey, port.ToolUnknown, true) {
		t.Error("a reused unknown result counts a change")
	}
	if !questionChanged(core.EffectRepeatableWithKey, port.ToolUnknown, false) {
		t.Error("an unknown result of the attempt counts no change")
	}
}

// A script is code that was written before anybody knew that the result of one of its changes would be lost. After the person
// said "go on" it is not run again: a script that repeats a call whose answer it cannot read would make the change a second
// time (FG33). The model is told once that the result is lost.
func TestAScriptWithALostResultIsNotRunAgain(t *testing.T) {
	play(t, 3, 30*time.Minute, []fake.Tool{scripted(), sets(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			got := ask(question("set", "a"))
			if got[0].Failed || len(got[0].Body) == 0 {
				got = ask(question("set", "a"))
			}
			return printed(got), ""
		}
		check(r.script.Add(r.runs([]string{"set"}, "try"), r.says("Done.")))
		r.w.OnPoint("a", "runstate/SettleChange/answer", kernel.KillHere().OnlyNth(1))
		r.when("call set", time.Minute, func() {
			r.host.Owner.Forget()
			r.add("b", 2, Hooks{})
		})
		r.when("park change_unknown", time.Minute, func() {
			row := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order))[0]
			if err := r.db.DecideChange(j.rc.Org, row.Key, true, ""); err != nil {
				t.Errorf("the answer of the person is refused: %v", err)
				j.send(journal.SignalStop, 1, "")
				return
			}
			j.resume()
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.changes(); got["a"] != 1 {
				t.Errorf("the changes are %v", got)
			}
			if n := j.changesCounted(); n != 1 {
				t.Errorf("the run counts %d changes, want 1", n)
			}
			if n := strings.Count(j.texts(), "What it returned is lost"); n != 1 {
				t.Errorf("the model was told %d times that the result is lost:\n%s", n, j.texts())
			}
		}
	})
}
