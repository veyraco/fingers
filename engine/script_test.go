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
