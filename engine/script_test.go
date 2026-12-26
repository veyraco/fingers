package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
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
			journaled, sent := strings.Index(log, "journal script_calls"), strings.Index(log, "call set")
			if journaled < 0 || sent < journaled {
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

// A question that needs the yes of a person is not run: the script ends, the run goes on, and nobody is asked.
func TestScriptNeedsYes(t *testing.T) {
	play(t, 3, 10*time.Minute, []fake.Tool{scripted(), asks(), looks(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("setprice", "a")))
			return one + printed(ask(question("look", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"setprice", "look"}, "try"), r.says("Done.")))
		return func() {
			j.ended(core.OutcomeFinished)
			if !strings.Contains(j.texts(), said("script_needs_yes.txt")) {
				t.Errorf("the model was not told:\n%s", j.texts())
			}
			if r.count("call") != 0 || r.count("park") != 0 || len(r.changes()) != 0 {
				t.Errorf("%d calls, %d parks, changes %v", r.count("call"), r.count("park"), r.changes())
			}
			rows := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), r.org, j.rc.Order))
			if len(rows) != 1 || rows[0].State != core.ChangeRefused {
				t.Errorf("the change rows are %+v, want one that is refused", rows)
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

// A script whose holder dies is not run again, so a change of it is not made twice.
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
			if got := r.changes(); got["a"] != 1 || got["b"] > 1 {
				t.Errorf("the changes are %v", got)
			}
			if n := len(r.runner.Jobs()); n != 1 {
				t.Errorf("the script was started %d times", n)
			}
			if !strings.Contains(j.texts(), said("script_interrupted.txt")) {
				t.Errorf("the model was not told:\n%s", j.texts())
			}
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
