package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
	"github.com/veyraco/fingers/toolcall"
)

// scripted returns the tool script__run of a test.
func scripted() fake.Tool {
	return fake.Tool{
		Def:    port.ToolDef{Name: fake.ScriptTool, Description: "Runs a script", Schema: []byte(`{"type":"object"}`)},
		Effect: core.EffectReads, Scope: core.ScopeInside, Core: true,
	}
}

// runs returns an answer with one call of script__run for each name of a script, which says that it asks the tools.
func (r *rig) runs(tools []string, names ...string) fake.Answer {
	a := fake.Answer{Usage: port.Usage{Input: 100, Output: 10}}
	for _, name := range names {
		r.calls++
		args := must(json.Marshal(map[string]any{"code": name, "tools": tools}))
		a.Parts = append(a.Parts, fake.Call(fmt.Sprintf("call_%d", r.calls), fake.ScriptTool, string(args)))
	}
	return a
}

func question(tool, id string) port.ScriptQuestion {
	return port.ScriptQuestion{Tool: tool, Arguments: []byte(arguments(id))}
}

// printed writes what a script was answered, one line for each answer.
func printed(answers []port.ScriptAnswer) string {
	var out strings.Builder
	for _, a := range answers {
		state := "ok"
		if a.Failed {
			state = "no"
		}
		fmt.Fprintf(&out, "%s: %s\n", state, a.Body)
	}
	return out.String()
}

// said returns a text of the engine without its place holders, as a part of what the model is told.
func said(name string) string {
	text, _, _ := strings.Cut(strings.TrimSpace(texts.Get("engine/"+name)), "{{")
	return text
}

// changesCounted returns the changes that the close entry of the run counts.
func (j *job) changesCounted() uint32 {
	entries := j.entries()
	body := must(journal.DecodeBody(journal.KindClose, entries[len(entries)-1].Body))
	return body.(*journalv1.Close).GetTotals().GetChanges()
}

// The changes of two scripts run one after the other, each as a call of the run with its row, and the journal has the
// question before the change goes out.
func TestScriptChanges(t *testing.T) {
	play(t, 3, 10*time.Minute, []fake.Tool{scripted(), sets(time.Second), looks(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["first"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("look", "l")))
			return one + printed(ask(question("set", "a"))), ""
		}
		r.code["second"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			return printed(ask(question("set", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"look", "set"}, "first", "second"), r.says("Done.")))
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.changes(); len(got) != 2 || got["a"] != 1 || got["b"] != 1 {
				t.Errorf("the changes are %v", got)
			}
			if n := j.changesCounted(); n != 2 {
				t.Errorf("the run counts %d changes, want 2", n)
			}
			rows := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), r.org, j.rc.Order))
			if len(rows) != 2 || rows[0].State != core.ChangeDone || rows[1].State != core.ChangeDone {
				t.Errorf("the change rows are %+v", rows)
			}
			log := strings.Join(r.log, "\n")
			// In front of the first change stand the question and the result of "look", and the question of the change itself.
			before, _, sent := strings.Cut(log, "call set")
			if !sent || strings.Count(before, "journal script_calls") < 3 {
				t.Errorf("a change went out before its question was in the journal:\n%s", log)
			}
			if !strings.Contains(j.texts(), "ok: ok") {
				t.Errorf("the script's text is not in the conversation:\n%s", j.texts())
			}
		}
	})
}

// A script reaches no tool that the run may not use, none that it did not name, and neither a sandbox nor itself.
func TestScriptRefusals(t *testing.T) {
	boxed := tool("shell", core.EffectReads, 0)
	boxed.Sandbox = true
	play(t, 2, 10*time.Minute, []fake.Tool{scripted(), looks(0), sets(0), boxed}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			return printed(ask(
				question("set", "a"),           // not named
				question("shell", "b"),         // of a sandbox
				question(fake.ScriptTool, "c"), // a script in a script
				question("nosuch", "d"),        // not of this run
				question("look", "e"),
			)), ""
		}
		check(r.script.Add(r.runs([]string{"look", "shell", fake.ScriptTool, "nosuch"}, "try"), r.says("Done.")))
		return func() {
			j.ended(core.OutcomeFinished)
			got := j.texts()
			for _, want := range []string{
				said("script_tool_not_named.txt"), said("script_no_sandbox.txt"), said("script_no_nesting.txt"),
				strings.ReplaceAll(texts.Get("loop/tool_not_found.txt"), "{{name}}", "nosuch"),
			} {
				if !strings.Contains(got, want) {
					t.Errorf("the script was not told %q:\n%s", want, got)
				}
			}
			if r.count("call") != 1 || r.count("call look") != 1 || len(r.changes()) != 0 || len(r.runner.Jobs()) != 1 {
				t.Errorf("%d calls ran, %d scripts, changes %v", r.count("call"), len(r.runner.Jobs()), r.changes())
			}
		}
	})
}

// A question that needs the yes of a person parks the run. The yes runs that call whenever it comes, here after an hour: the
// script is run again from its first line, and what it was answered before runs no more.
func TestScriptNeedsYes(t *testing.T) {
	for name, moved := range map[string]bool{"same copy": false, "another copy": true} {
		t.Run(name, func(t *testing.T) { needsYes(t, moved) })
	}
}

// needsYes also resumes the parked run on another copy when moved: its epoch is new, and so is the key of the question.
func needsYes(t *testing.T, moved bool) {
	play(t, 3, 3*time.Hour, []fake.Tool{scripted(), asks(), looks(0), sets(0)}, func(r *rig) func() {
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("set", "s")))
			two := printed(ask(question("setprice", "a")))
			return one + two + printed(ask(question("look", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"set", "setprice", "look"}, "try"), r.says("Done.")))
		r.when("park approval", time.Hour, func() {
			j.parked(core.ParkApproval)
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			if !moved {
				j.resume()
				return
			}
			r.w.Kill("a")
			other := &proving{r: r, resumed: life.resumed}
			other.m = r.add("b", 2, Hooks{Lifecycle: other})
		})
		if moved {
			r.when("park approval", time.Hour+time.Minute, j.resume)
		}
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.changes(); got["s"] != 1 || got["a"] != 1 || len(got) != 2 {
				t.Errorf("the changes are %v", got)
			}
			if n := j.changesCounted(); n != 2 || r.count("call look") != 1 || r.count("park approval") != 1 {
				t.Errorf("%d changes are counted, %d looks, %d parks", n, r.count("call look"), r.count("park approval"))
			}
			sameStart(t, r.runner.Jobs(), 2)
			if rows := j.rows(); slices.Contains(rows, core.ChangePlanned) {
				t.Errorf("a row stayed planned: %v", rows)
			}
			if !strings.Contains(j.texts(), "ok: ok") {
				t.Errorf("the script's text is not in the conversation:\n%s", j.texts())
			}
		}
	})
}

// A yes is for the call with those arguments and for no other: the next question that needs one asks again.
func TestScriptYesCoversOneCall(t *testing.T) {
	play(t, 3, 3*time.Hour, []fake.Tool{scripted(), asks()}, func(r *rig) func() {
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("setprice", "a")))
			return one + printed(ask(question("setprice", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"setprice"}, "try"), r.says("Done.")))
		r.when("park approval", 20*time.Minute, func() {
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			j.resume()
		})
		r.when("park approval", time.Hour, func() {
			j.parked(core.ParkApproval)
			j.send(journal.SignalStop, 1, "")
			j.wake(WakeSignal)
		})
		return func() {
			j.ended(core.OutcomeStopped)
			if got := r.changes(); got["a"] != 1 || got["b"] != 0 {
				t.Errorf("the changes are %v", got)
			}
			if n := r.count("park approval"); n != 2 {
				t.Errorf("the run parked %d times", n)
			}
		}
	})
}

// A replay that changed course never asks the question that waited for the yes: its row does not stay planned.
func TestScriptClosesWhatItNeverAsksAgain(t *testing.T) {
	play(t, 3, 3*time.Hour, []fake.Tool{scripted(), asks(), looks(0)}, func(r *rig) func() {
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		runs := 0
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			if runs++; runs > 1 {
				return printed(ask(question("look", "b"))), ""
			}
			return printed(ask(question("setprice", "a"))), ""
		}
		check(r.script.Add(r.runs([]string{"setprice", "look"}, "try"), r.says("Done.")))
		r.when("park approval", time.Hour, func() {
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			j.resume()
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if rows := j.rows(); len(r.changes()) != 0 || !slices.Equal(rows, []core.ChangeState{core.ChangeRefused}) {
				t.Errorf("changes %v, rows %v", r.changes(), rows)
			}
		}
	})
}

// The journal takes no entry for longer than the engine tries: the run parks, and the call of script__run keeps no result.
// A change that had not been sent keeps its row planned, so that the replay runs it under the same key, and a change that
// had been sent is not made again. The call of the script has no result, so the park comes after one lost entry: a journal
// that stays down for longer parks the resumed run once more. With another call beside the script in the answer, the step
// has results, and they are lost too: the owner of the other tool is asked again under the same key.
func TestScriptJournalUnavailable(t *testing.T) {
	planned, done := core.ChangePlanned, core.ChangeDone
	for name, c := range map[string]struct {
		from   string // the journal fails from here on
		tries  int    // and for this many tries; one entry is tried about 20 times
		beside bool   // the answer has a change of its own before the script
		parks  int    // and the run is resumed as often
		rows   []core.ChangeState
		asked  []string // the questions, a tool and a target each; without them "set a" and "set b"
	}{
		"the questions are not recorded":          {"the script", 23, false, 1, []core.ChangeState{planned, planned}, nil},
		"still down when the run is resumed":      {"the script", 49, false, 2, []core.ChangeState{planned, planned}, nil},
		"nor are the results of the step":         {"the script", 49, true, 1, []core.ChangeState{done, planned, planned}, nil},
		"the results of the changes are lost":     {"call set", 23, false, 1, []core.ChangeState{done, done}, nil},
		"and down when the run is resumed, after": {"call set", 49, false, 2, []core.ChangeState{done, done}, nil},
		// The row alone parks these runs too, and the changes that were planned and never sent keep their keys.
		"the park for a yes is not recorded": {"row setprice planned", 23, false, 1, []core.ChangeState{planned},
			[]string{"setprice a"}},
		"the result in front of a yes is lost": {"call set", 23, false, 1, []core.ChangeState{done, planned, planned},
			[]string{"set a", "setprice b", "set c"}},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 30*time.Minute, []fake.Tool{scripted(), sets(3 * time.Second), asks()}, func(r *rig) func() {
				asked := c.asked
				if asked == nil {
					asked = []string{"set a", "set b"}
				}
				var questions []port.ScriptQuestion
				var tools []string
				var yes []port.ToolPlan // of the questions that need one, which a person gives before the run is resumed
				want := map[string]int{}
				for _, one := range asked {
					tool, id, _ := strings.Cut(one, " ")
					questions, want[id] = append(questions, question(tool, id)), 1
					if !slices.Contains(tools, tool) {
						tools = append(tools, tool)
					}
					if tool == "setprice" {
						yes = append(yes, port.ToolPlan{Digest: digest(tool, id)})
					}
				}
				life := &proving{r: r, resumed: func(run Run) {
					for _, p := range yes {
						run.Approve(p.Digest)
					}
				}}
				life.m = r.add("a", 1, Hooks{Lifecycle: life})
				j := r.place(nil)
				fail := func() {
					for n := 1; n <= c.tries; n++ { // for more than half a minute
						r.w.OnPoint("a", "engine/journal", kernel.Fail().OnlyNth(n))
					}
				}
				runs := 0
				r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
					if runs++; runs == 1 && c.from == "the script" {
						fail()
					}
					return printed(ask(questions...)), ""
				}
				if c.from != "the script" {
					r.when(c.from, time.Second, fail)
				}
				answer := r.runs(tools, "try")
				if c.beside {
					answer.Parts = append([]fake.Part{fake.Call("call_beside", "set", arguments("c"))}, answer.Parts...)
					want["c"] = 1
				}
				check(r.script.Add(answer, r.says("Done.")))
				r.when("park journal_unavailable", time.Minute, func() {
					j.parked(core.ParkJournalUnavailable)
					if rows := j.rows(); !slices.Equal(rows, c.rows) {
						t.Errorf("the parked run has the rows %v, want %v", rows, c.rows)
					}
					for _, p := range yes {
						r.host.Tools.Approve(j.rc, p)
					}
					j.resume()
					if c.parks > 1 {
						r.until("park journal_unavailable", c.parks)
						j.resume()
					}
				})
				return func() {
					j.ended(core.OutcomeFinished)
					if j.row().State != core.RunEnded {
						return // the close entry that the checks below read is not there
					}
					calls := len(want)
					if c.beside {
						calls++ // its result was lost with the step: it is asked for under its key, which changes nothing
					}
					if got := r.changes(); !maps.Equal(got, want) || r.count("call set") != calls {
						t.Errorf("%d calls, and the changes are %v, want %v", r.count("call set"), got, want)
					}
					if n := len(r.runner.Jobs()); n != 2 {
						t.Errorf("the script ran %d times, want 2", n)
					}
					if n := r.count("park journal_unavailable"); n != c.parks {
						t.Errorf("the run parked %d times, want %d", n, c.parks)
					}
					if said := j.texts(); strings.Contains(said, "no: ") || strings.Contains(said, "key of the call is closed") {
						t.Errorf("a question of the script failed:\n%s", said)
					}
					rows := j.rows()
					if !slices.Equal(rows, slices.Repeat([]core.ChangeState{done}, len(want))) || int(j.changesCounted()) != len(want) {
						t.Errorf("the rows are %v and the run counts %d changes", rows, j.changesCounted())
					}
				}
			})
		})
	}
}

// sameStart wants n instances of one script, each with the start values of the first.
func sameStart(t *testing.T, jobs []port.ScriptJob, n int) {
	t.Helper()
	if len(jobs) != n {
		t.Errorf("the script was started %d times, want %d", len(jobs), n)
		return
	}
	for _, j := range jobs[1:] {
		first := jobs[0]
		if j.NowMS != first.NowMS || j.Seed != first.Seed || j.Locale != first.Locale || j.TimeZone != first.TimeZone {
			t.Errorf("a replay started with %d %d %s %s, the first with %d %d %s %s",
				j.NowMS, j.Seed, j.Locale, j.TimeZone, first.NowMS, first.Seed, first.Locale, first.TimeZone)
		}
	}
}

// Answers that take longer than 10 seconds cost the script its place: it is run again, and the call ran once.
func TestScriptGivesItsPlaceBack(t *testing.T) {
	play(t, 3, 10*time.Minute, []fake.Tool{scripted(), sets(11 * time.Second), looks(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("set", "a")))
			return one + printed(ask(question("look", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"set", "look"}, "try"), r.says("Done.")))
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.changes(); got["a"] != 1 || r.count("call set") != 1 || r.count("call look") != 1 {
				t.Errorf("the changes are %v after %d calls", got, r.count("call set"))
			}
			sameStart(t, r.runner.Jobs(), 2)
		}
	})
}

// A replay that asks another question than was asked before, or that ends early, ends the script with an error result, and
// nothing of it reaches a tool.
func TestScriptChangedCourse(t *testing.T) {
	for name, early := range map[string]bool{"another question": false, "fewer questions": true} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 10*time.Minute, []fake.Tool{scripted(), sets(11 * time.Second)}, func(r *rig) func() {
				m := r.add("a", 1, Hooks{})
				j := r.place(nil)
				r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
					target := "a"
					if len(r.runner.Jobs()) > 1 {
						if early {
							return "early", ""
						}
						target = "z"
					}
					one := printed(ask(question("set", target)))
					return one + printed(ask(question("set", "b"))), ""
				}
				check(r.script.Add(r.runs([]string{"set"}, "try"), r.says("Done.")))
				return func() {
					j.ended(core.OutcomeFinished)
					if got := r.changes(); got["a"] != 1 || len(got) != 1 {
						t.Errorf("the changes are %v", got)
					}
					if !strings.Contains(j.texts(), said("script_changed_course.txt")) {
						t.Errorf("the model was not told:\n%s", j.texts())
					}
					if n := m.e.Stats().ScriptsDiverged; n != 1 {
						t.Errorf("%d scripts are counted as diverged", n)
					}
				}
			})
		})
	}
}

// The holder dies after each single question of a script, when its call has just answered and when its result is in the
// journal: whoever takes the run over runs the script again, and every change is made once.
func TestScriptCrashAfterEachQuestion(t *testing.T) {
	for k := 1; k <= 3; k++ {
		for _, later := range []time.Duration{0, time.Second} {
			t.Run(fmt.Sprintf("answer %d and %v", k, later), func(t *testing.T) {
				play(t, 3, 30*time.Minute, []fake.Tool{scripted(), sets(3 * time.Second)}, func(r *rig) func() {
					r.add("a", 1, Hooks{})
					j := r.place(nil)
					r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
						one := printed(ask(question("set", "a")))
						two := printed(ask(question("set", "b")))
						return one + two + printed(ask(question("set", "c"))), ""
					}
					check(r.script.Add(r.runs([]string{"set"}, "try"), r.says("Done.")))
					rt := r.w.Runtime("test")
					rt.Go("kill", func() {
						for r.count("answer set") < k {
							rt.Sleep(20 * time.Millisecond)
						}
						rt.Sleep(later)
						r.w.Kill("a")
						rt.Sleep(time.Minute)
						r.add("b", 2, Hooks{})
					})
					return func() {
						j.ended(core.OutcomeFinished)
						if got := r.changes(); got["a"] != 1 || got["b"] != 1 || got["c"] != 1 {
							t.Errorf("the changes are %v", got)
						}
						if n := j.changesCounted(); n != 3 {
							t.Errorf("the run counts %d changes, want 3", n)
						}
					}
				})
			})
		}
	}
}

// The wall time of 5 minutes is that of all runs of a script together: what it used before its holder died is not given to
// it again.
func TestScriptWallTimeOverReplays(t *testing.T) {
	first, second := tool("first", core.EffectReads, 4*time.Minute), tool("second", core.EffectReads, 2*time.Minute)
	first.Limit.Timeout, second.Limit.Timeout = 5*time.Minute, 5*time.Minute
	play(t, 2, 40*time.Minute, []fake.Tool{scripted(), first, second, sets(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("first", "a")))
			two := printed(ask(question("second", "b")))
			return one + two + printed(ask(question("set", "c"))), ""
		}
		check(r.script.Add(r.runs([]string{"first", "second", "set"}, "try"), r.says("Done.")))
		r.when("answer first", time.Second, func() { r.w.Kill("a") })
		r.when("answer first", time.Minute, func() { r.add("b", 2, Hooks{}) })
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.changes(); len(got) != 0 {
				t.Errorf("the changes are %v", got)
			}
			if !strings.Contains(j.texts(), said("script_wall_time.txt")) {
				t.Errorf("the model was not told:\n%s", j.texts())
			}
		}
	})
}

// A stop between two questions ends the script: the next question does not run.
func TestScriptStop(t *testing.T) {
	play(t, 3, 10*time.Minute, []fake.Tool{scripted(), looks(3 * time.Second), sets(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("look", "a")))
			return one + printed(ask(question("set", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"look", "set"}, "try"), r.says("Done.")))
		r.when("call look", time.Second, func() {
			j.send(journal.SignalStop, 1, "")
			j.wake(WakeSignal)
		})
		return func() {
			j.ended(core.OutcomeStopped)
			if r.count("call") != 1 || len(r.changes()) != 0 {
				t.Errorf("%d calls ran, changes %v", r.count("call"), r.changes())
			}
		}
	})
}

// A script whose holder dies is run again by the next one, and no change of it is made twice.
func TestScriptTakenOver(t *testing.T) {
	play(t, 5, 20*time.Minute, []fake.Tool{scripted(), sets(3 * time.Second)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("set", "a")))
			return one + printed(ask(question("set", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"set"}, "try"), r.says("Done.")))
		r.when("answer set", time.Second, func() { r.w.Kill("a") })
		r.when("answer set", time.Minute, func() { r.add("b", 2, Hooks{}) })
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.changes(); got["a"] != 1 || got["b"] != 1 {
				t.Errorf("the changes are %v", got)
			}
			sameStart(t, r.runner.Jobs(), 2)
		}
	})
}

// The reading calls of one step of a script run side by side, at most ten at once.
func TestScriptReadsAtOnce(t *testing.T) {
	play(t, 2, 10*time.Minute, []fake.Tool{scripted(), looks(time.Second)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["many"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			var questions []port.ScriptQuestion
			for i := range 25 {
				questions = append(questions, question("look", fmt.Sprint(i)))
			}
			return printed(ask(questions...)), ""
		}
		check(r.script.Add(r.runs([]string{"look"}, "many"), r.says("Done.")))
		return func() {
			j.ended(core.OutcomeFinished)
			open, most := 0, 0
			for _, line := range r.log {
				switch line {
				case "call look":
					open++
					most = max(most, open)
				case "answer look":
					open--
				}
			}
			if r.count("call look") != 25 || most != 10 {
				t.Errorf("%d calls, %d at once", r.count("call look"), most)
			}
		}
	})
}

// watching is a rule of the host that keeps what it is asked, and refuses the calls of one tool.
type watching struct {
	refuse string
	after  []toolcall.Planned
}

func (w *watching) Before(_ context.Context, _ Run, p toolcall.Planned) (*Refusal, error) {
	if p.Plan.Tool == w.refuse {
		return &Refusal{Text: "Not today."}, nil
	}
	return nil, nil
}

func (w *watching) After(_ context.Context, _ Run, p toolcall.Planned, r port.ToolResult) (port.ToolResult, error) {
	w.after = append(w.after, p)
	return r, nil
}

// The rule of the host stands in front of each question: what it refuses does not run, and the script goes on.
func TestScriptHookRefuses(t *testing.T) {
	play(t, 2, 10*time.Minute, []fake.Tool{scripted(), looks(0), sets(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{Calls: &watching{refuse: "set"}})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("set", "a")))
			return one + printed(ask(question("look", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"set", "look"}, "try"), r.says("Done.")))
		return func() {
			j.ended(core.OutcomeFinished)
			if !strings.Contains(j.texts(), "no: Not today.") || r.count("call set") != 0 || r.count("call look") != 1 {
				t.Errorf("%d changes and %d reads ran:\n%s", r.count("call set"), r.count("call look"), j.texts())
			}
		}
	})
}

// The hook after a call gets a question as the hook before it did, and the result of script__run itself.
func TestScriptHookAfter(t *testing.T) {
	hook := &watching{}
	play(t, 1, 10*time.Minute, []fake.Tool{scripted(), looks(0)}, func(r *rig) func() {
		hook.after = nil
		r.add("a", 1, Hooks{Calls: hook})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			return printed(ask(question("look", "a"))), ""
		}
		check(r.script.Add(r.runs([]string{"look"}, "try"), r.says("Done.")))
		return func() {
			j.ended(core.OutcomeFinished)
			if len(hook.after) != 2 {
				t.Fatalf("the hook saw %d results, want those of the question and of the script", len(hook.after))
			}
			q := hook.after[0].Call
			if q.Origin != port.OriginScript || q.ExternalID == "" || string(q.Arguments) != arguments("a") {
				t.Errorf("the hook got the question %+v", q)
			}
			if tool := hook.after[1].Plan.Tool; tool != fake.ScriptTool {
				t.Errorf("the second result is that of %s", tool)
			}
		}
	})
}

// An emergency stop between two questions ends the script: the next question does not run.
func TestScriptEmergencyStop(t *testing.T) {
	play(t, 3, 10*time.Minute, []fake.Tool{scripted(), looks(3 * time.Second), sets(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("look", "a")))
			return one + printed(ask(question("set", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"look", "set"}, "try"), r.says("Done.")))
		r.when("call look", time.Second, func() { r.host.Definitions.Stop(fake.AgentGardener, "it misbehaves") })
		return func() {
			j.parked(core.ParkEmergencyStop)
			if r.count("call set") != 0 || len(r.changes()) != 0 {
				t.Errorf("changes %v", r.changes())
			}
		}
	})
}

// A limit that is reached between two questions ends the run before the next question runs.
func TestScriptLimitReached(t *testing.T) {
	play(t, 2, 10*time.Minute, []fake.Tool{scripted(), looks(90 * time.Second), sets(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(func(o *runstate.OrderRow) { o.CapActiveSeconds, o.LongestRunSeconds = 60, 60 })
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("look", "a")))
			return one + printed(ask(question("set", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"look", "set"}, "try"), r.says("Done.")))
		return func() {
			j.ended(core.OutcomeLimit)
			if r.count("call set") != 0 || len(r.changes()) != 0 {
				t.Errorf("changes %v", r.changes())
			}
		}
	})
}

// Two changes of one step of a script run one after the other, in the order in which the script asked them.
func TestScriptChangesOfOneStep(t *testing.T) {
	play(t, 3, 10*time.Minute, []fake.Tool{scripted(), sets(time.Second)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			return printed(ask(question("set", "a"), question("set", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"set"}, "try"), r.says("Done.")))
		return func() {
			j.ended(core.OutcomeFinished)
			var ran, targets []string
			for _, line := range r.log {
				if line == "call set" || line == "answer set" {
					ran = append(ran, line)
				}
			}
			for _, c := range r.host.Owner.Changes() {
				targets = append(targets, c.Target)
			}
			if strings.Join(ran, ",") != "call set,answer set,call set,answer set" || strings.Join(targets, ",") != "a,b" {
				t.Errorf("the calls were %v and changed %v", ran, targets)
			}
		}
	})
}

// A runner that does not answer is not waited for past the wall time of 5 minutes, and the run goes on.
func TestScriptRunnerHangs(t *testing.T) {
	play(t, 2, 10*time.Minute, []fake.Tool{scripted()}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["hang"] = func(func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			r.w.Runtime("a").Sleep(time.Hour)
			return "late", ""
		}
		check(r.script.Add(r.runs(nil, "hang"), r.says("Done.")))
		return func() {
			j.ended(core.OutcomeFinished)
			if !strings.Contains(j.texts(), said("script_wall_time.txt")) {
				t.Errorf("the model was not told:\n%s", j.texts())
			}
		}
	})
}

// A panic of the runner is counted as a fault and ends the script, not the run.
func TestScriptRunnerPanics(t *testing.T) {
	play(t, 1, 10*time.Minute, []fake.Tool{scripted()}, func(r *rig) func() {
		r.panics = 1
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["break"] = func(func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) { panic("the runner broke") }
		check(r.script.Add(r.runs(nil, "break"), r.says("Done.")))
		return func() {
			j.ended(core.OutcomeFinished)
			if n := m.e.Stats().Panics; n != 1 || !strings.Contains(j.texts(), said("script_runner_failed.txt")) {
				t.Errorf("%d panics are counted, and the model was told:\n%s", n, j.texts())
			}
		}
	})
}

// Changes of one step that cross the wall time of 5 minutes: none starts after it.
func TestScriptSlowChanges(t *testing.T) {
	slow := sets(2 * time.Minute)
	slow.Limit.Timeout = 3 * time.Minute // or the engine gives the call up before it is made
	play(t, 2, 20*time.Minute, []fake.Tool{scripted(), slow}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			return printed(ask(question("set", "a"), question("set", "b"), question("set", "c"), question("set", "d"))), ""
		}
		check(r.script.Add(r.runs([]string{"set"}, "try"), r.says("Done.")))
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.changes(); len(got) != 3 || got["d"] != 0 {
				t.Errorf("the changes are %v", got)
			}
			if !strings.Contains(j.texts(), said("script_wall_time.txt")) || j.changesCounted() != 3 {
				t.Errorf("%d changes are counted:\n%s", j.changesCounted(), j.texts())
			}
		}
	})
}

// The holder dies after changes were made and before their results are in the journal: whoever takes the run over writes
// them, so that they count. The row of the first is done, that of the second is still planned.
func TestScriptTakenOverBeforeTheResults(t *testing.T) {
	play(t, 5, 20*time.Minute, []fake.Tool{scripted(), sets(3 * time.Second)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			return printed(ask(question("set", "a"), question("set", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"set"}, "try"), r.says("Done.")))
		r.when("answer set", time.Second, func() { r.w.Kill("a") })
		r.when("answer set", time.Minute, func() { r.add("b", 2, Hooks{}) })
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.changes(); got["a"] != 1 || got["b"] != 1 {
				t.Errorf("the changes are %v", got)
			}
			if n := j.changesCounted(); n != 2 {
				t.Errorf("the run counts %d changes, want 2", n)
			}
		}
	})
}

// The same with a call that placed a sub-job: the run that was taken over waits for it.
func TestScriptTakenOverWaitsForItsSubJob(t *testing.T) {
	child := core.OrderID{0xc1}
	play(t, 3, 20*time.Minute, []fake.Tool{scripted(), places(child), sets(3 * time.Second)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		j.subJob(child)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			return printed(ask(question("order", "a"), question("set", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"order", "set"}, "try"), r.says("Done.")))
		r.when("call set", time.Second, func() { r.w.Kill("a") })
		r.when("call set", time.Minute, func() { r.add("b", 2, Hooks{}) })
		r.when("park sub_job", time.Second, func() {
			j.endSubJob(child)
			j.resume()
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if r.count("park sub_job") == 0 {
				t.Errorf("the run did not wait for its sub-job; the journal is %s", j.kinds())
			}
		}
	})
}

// A change of a script whose row says done, whose result is in no journal and whose owner does not know it any more: the run
// parks and a person is asked, as for a call of the model in this state, and the change counts once (FG33). It is never
// answered with an empty success, so that a sub-job that it placed is not passed over.
func TestScriptTakenOverAndForgotten(t *testing.T) {
	child := core.OrderID{0xc1}
	for name, change := range map[string]fake.Tool{"a plain change": sets(0), "a call that placed a sub-job": places(child)} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 30*time.Minute, []fake.Tool{scripted(), change}, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				asked := change.Def.Name
				if asked == "order" {
					j.subJob(child)
				}
				r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
					return printed(ask(question(asked, "a"))), ""
				}
				check(r.script.Add(r.runs([]string{asked}, "try"), r.says("Done.")))
				// The holder dies when the row is done and before the result is in the journal, and the owner forgets the key
				// before the next one comes.
				r.w.OnPoint("a", "runstate/SettleChange/answer", kernel.KillHere().OnlyNth(1))
				r.when("call "+asked, time.Minute, func() {
					r.host.Owner.Forget()
					r.add("b", 2, Hooks{})
				})
				r.when("park change_unknown", time.Minute, j.resume) // it asks again, and counts the change no second time
				r.when("park change_unknown", 2*time.Minute, func() { j.send(journal.SignalStop, 1, "") })
				return func() {
					j.ended(core.OutcomeStopped)
					if n := r.count("park change_unknown"); n != 2 {
						t.Errorf("the run parked %d times to ask a person, want 2; the journal is %s", n, j.kinds())
					}
					if got := r.changes(); got["a"] != 1 {
						t.Errorf("the changes are %v", got)
					}
					if n := j.changesCounted(); n != 1 {
						t.Errorf("the run counts %d changes, want 1", n)
					}
				}
			})
		})
	}
}

// A question whose first plan failed is asked again under its number after a takeover and is now a change. The journal says
// so before the change goes out, so the holder after the next takeover counts it too.
func TestScriptPlanFailedThenChangedCountsAfterATakeover(t *testing.T) {
	play(t, 5, 40*time.Minute, []fake.Tool{scripted(), sets(time.Second), looks(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		// The runner runs the code from the start at every step, so what happens once is kept in a variable.
		failing, dying := false, false
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			if !failing { // the plan fails, and the holder dies behind the entry of the question
				failing = true
				r.w.OnPoint("a", "tools/Plan", kernel.Fail().OnlyNth(1))
				r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(1))
			}
			out := printed(ask(question("set", "a")))
			if !dying { // the change is made and its result is kept: the holder dies when it plans the next question
				dying = true
				r.w.OnPoint("b", "tools/Plan", kernel.KillHere().OnlyNth(1))
			}
			return out + printed(ask(question("look", "l"))), ""
		}
		check(r.script.Add(r.runs([]string{"set", "look"}, "try"), r.says("Done.")))
		r.when("journal script_calls", time.Minute, func() { r.add("b", 2, Hooks{}) })
		r.when("answer set", 2*time.Minute, func() { r.add("c", 3, Hooks{}) })
		return func() {
			j.ended(core.OutcomeFinished)
			if got, opened := r.changes(), r.count("journal open"); opened != 3 || got["a"] != 1 {
				t.Errorf("the run was opened %d times, want 3; the changes are %v", opened, got)
			}
			if n := j.changesCounted(); n != 1 {
				t.Errorf("the run counts %d changes, want 1; the journal is %s", n, j.kinds())
			}
		}
	})
}
