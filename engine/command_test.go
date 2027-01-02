package engine

import (
	"context"
	"errors"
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
)

// shell returns a sandbox tool whose commands change something.
func shell() fake.Tool {
	t := tool("shell", core.EffectRepeatableWithKey, 0)
	t.Sandbox = true
	t.Limit.Timeout = 10 * time.Minute
	return t
}

// terminal is the sandbox of one copy. code is what runs in a command: it asks the tools, as code in a sandbox does.
type terminal struct {
	m    **member
	code func(c *inside)
	log  []string // the flags that the sandbox was told, and what the code noted
}

// inside is one running command.
type inside struct {
	t    *terminal
	ctx  context.Context
	run  Run
	key  core.ToolKey
	name string // the id in the arguments of the command
}

func (t *terminal) Exec(ctx context.Context, r Run, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	t.code(&inside{t: t, ctx: ctx, run: r, key: key, name: p.Target})
	return port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte("done")}, nil
}

func (t *terminal) Flags(_ context.Context, _ Run, private bool, hosts []string) error {
	if private {
		t.log = append(t.log, "private "+strings.Join(hosts, " "))
	}
	return nil
}

func (t *terminal) EndOfTurn(context.Context, Run) error { return nil }

func (t *terminal) Release(context.Context, Run) (string, error) { return "", nil }

// askUnder asks for a tool under the key of a command.
func (c *inside) askUnder(parent core.ToolKey, id, tool, target string) (ScriptToolResult, error) {
	rc := c.run.Context()
	return (*c.t.m).e.ScriptToolCall(c.ctx, rc.Org, rc.Run, ScriptToolCall{
		ID: id, Tool: tool, Arguments: []byte(arguments(target)), Parent: parent,
	})
}

// ask asks for a tool and returns what the code is told.
func (c *inside) ask(id, tool, target string) string {
	out, err := c.askUnder(c.key, id, tool, target)
	switch {
	case err != nil:
		return "error: " + err.Error()
	case out.Stop:
		return "stop"
	}
	return string(out.Result.Body)
}

// changed says whether the journal holds a change that the code of this command asked for.
func (c *inside) changed(t *testing.T) bool {
	calls, err := c.run.(ScriptRecords).ScriptCalls(c.key)
	if err != nil {
		t.Error(err)
	}
	return slices.ContainsFunc(calls, func(s journal.ScriptCall) bool { return s.Changes() })
}

// terminalFor adds a copy with a sandbox whose commands run code.
func (r *rig) terminalFor(name string, id byte, code func(c *inside)) (*terminal, **member) {
	m := new(*member)
	box := &terminal{m: m, code: code}
	*m = r.add(name, id, Hooks{Sandbox: box})
	return box, m
}

// The calls of the code of a command are calls of the run: each stands in the journal under the command before it goes
// out, the same id gets the first result, and the engine can say whether the command changed something (TL18).
func TestCommandCalls(t *testing.T) {
	play(t, 3, 10*time.Minute, []fake.Tool{shell(), looks(0), sets(time.Second)}, func(r *rig) func() {
		var told []string
		var changed []bool
		r.terminalFor("a", 1, func(c *inside) {
			if c.name == "reads" {
				told = append(told, c.ask("1", "look", "l"))
				changed = append(changed, c.changed(t))
				return
			}
			told = append(told, c.ask("1", "look", "l"))
			changed = append(changed, c.changed(t))
			told = append(told, c.ask("2", "set", "a"), c.ask("2", "set", "a"), c.ask("1", "look", "l"))
			changed = append(changed, c.changed(t))
		})
		j := r.place(nil)
		check(r.script.Add(r.says("shell>changes", "shell>reads"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if want := []string{"ok", "ok", "ok", "ok", "ok"}; !slices.Equal(told, want) {
				t.Errorf("the code was told %q", told)
			}
			if !slices.Equal(changed, []bool{false, true, false}) {
				t.Errorf("the commands changed something: %v", changed)
			}
			if got := r.changes(); got["a"] != 1 || len(got) != 1 || r.count("call look") != 2 || r.count("call set") != 1 {
				t.Errorf("the changes are %v, %d looks and %d sets", got, r.count("call look"), r.count("call set"))
			}
			if rows := j.rows(); slices.Contains(rows, core.ChangePlanned) || j.changesCounted() == 0 {
				t.Errorf("the rows are %v and %d changes are counted", rows, j.changesCounted())
			}
			before, _, sent := strings.Cut(strings.Join(r.log, "\n"), "call set")
			if !sent || strings.Count(before, "journal script_calls") < 3 {
				t.Errorf("a change went out before its call was in the journal:\n%s", strings.Join(r.log, "\n"))
			}
		}
	})
}

// The code of a command has no door to a sandbox or to another script, waits for no person, and speaks only for the
// command that runs.
func TestCommandCallRefusals(t *testing.T) {
	list := tool("list", core.EffectReads, 0)
	list.Sandbox = true
	play(t, 2, 10*time.Minute, []fake.Tool{shell(), list, scripted(), asks(), looks(0)}, func(r *rig) func() {
		told := map[string]string{}
		var first core.ToolKey
		r.terminalFor("a", 1, func(c *inside) {
			wrong := func(what string, parent core.ToolKey) {
				if _, err := c.askUnder(parent, "9", "look", "l"); !errors.Is(err, ErrNoCommand) {
					t.Errorf("%s: got %v", what, err)
				}
			}
			switch c.name {
			case "one":
				first = c.key
				told["setprice"] = c.ask("1", "setprice", "a")
				told["shell"] = c.ask("2", "shell", "b")
				told["list"] = c.ask("3", "list", "c")
				told["script"] = c.ask("4", fake.ScriptTool, "d")
				kept, err := c.run.(ScriptRecords).ScriptCalls(c.key)
				if err != nil || len(kept) == 0 {
					t.Errorf("the calls of the command are %+v, %v", kept, err)
				}
				for _, call := range kept {
					if call.Origin != port.OriginSandboxScript {
						t.Errorf("the journal says that the call %s came from %d", call.ExternalID, call.Origin)
					}
				}
				foreignRun, foreignOrg := c.key, c.key
				foreignRun.Run[0]++
				foreignOrg.Org[0]++
				for _, key := range []core.ToolKey{foreignRun, foreignOrg} {
					if calls, err := c.run.(ScriptRecords).ScriptCalls(key); err == nil {
						t.Errorf("a key of another run or organization was answered from this journal: %v", calls)
					}
				}
				other := c.key
				other.Call++
				wrong("the key of no running command", other)
				wrong("no key", core.ToolKey{})
			case "two":
				wrong("a command that has ended", first)
			default:
				wrong("a command that only reads", c.key)
			}
		})
		j := r.place(nil)
		check(r.script.Add(r.says("shell>one", "shell>two", "list>three"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			want := map[string]string{
				"setprice": "engine/script_needs_yes.txt", "shell": "engine/script_no_command.txt",
				"list": "engine/script_no_command.txt", "script": "engine/script_no_nesting.txt",
			}
			for name, text := range want {
				if told[name] != texts.Get(text) {
					t.Errorf("%s was answered %q", name, told[name])
				}
			}
			if r.count("call") != 0 || r.count("park") != 0 || len(r.changes()) != 0 {
				t.Errorf("%d calls, %d parks, the changes %v", r.count("call"), r.count("park"), r.changes())
			}
		}
	})
}

// A request of a script for a run that has no actor here is answered by the shard that the run's row names: the request is
// sent again here when the copy holds that shard, and to its holder when not.
func TestCommandCallForARunThatIsNotHere(t *testing.T) {
	play(t, 1, time.Minute, nil, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says(allDone)))
		var held, unknown, lost error
		rt := r.w.Runtime("test")
		rt.Go("asks", func() {
			for j.row().State != core.RunEnded {
				rt.Sleep(50 * time.Millisecond)
			}
			rt.Sleep(5 * time.Second)
			ask := func(run core.RunID) error {
				_, err := m.e.ScriptToolCall(context.Background(), j.rc.Org, run, ScriptToolCall{
					ID: "1", Tool: "look", Arguments: []byte(arguments("a")), Parent: core.ToolKey{Org: j.rc.Org, Run: run},
				})
				return err
			}
			held, unknown = ask(j.rc.Run), ask(core.RunID{7})
			m.e.Lose(core.ShardOf(j.rc.Run, shards))
			lost = ask(j.rc.Run)
		})
		return func() {
			for what, err := range map[string]error{"held shard": held, "unknown run": unknown} {
				if !errors.Is(err, ErrNoCommand) {
					t.Errorf("%s: %v", what, err)
				}
			}
			if !errors.Is(lost, ErrLost) {
				t.Errorf("lost shard: %v", lost)
			}
		}
	})
}

// A command makes so many calls and no more; a call that was made already still answers.
func TestCommandCallLimit(t *testing.T) {
	play(t, 2, 10*time.Minute, []fake.Tool{shell(), looks(0)}, func(r *rig) func() {
		r.config.ScriptCalls = 2
		var told []string
		r.terminalFor("a", 1, func(c *inside) {
			told = append(told, c.ask("1", "look", "a"), c.ask("2", "look", "b"), c.ask("3", "look", "c"), c.ask("1", "look", "a"))
		})
		j := r.place(nil)
		check(r.script.Add(r.says("shell>x"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			want := []string{"ok", "ok", texts.Get("engine/script_call_limit.txt"), "ok"}
			if !slices.Equal(told, want) || r.count("call look") != 2 {
				t.Errorf("%d looks, the code was told %q", r.count("call look"), told)
			}
		}
	})
}

// What a script reads of private data reaches the flags of the sandbox before the code has the answer (W10).
func TestCommandCallFlags(t *testing.T) {
	read := looks(0)
	read.Do = func([]byte) port.ToolResult {
		return port.ToolResult{Body: []byte("the list"), Private: true, Hosts: []string{"example.com"}}
	}
	play(t, 2, 10*time.Minute, []fake.Tool{shell(), read}, func(r *rig) func() {
		var box *terminal
		box, _ = r.terminalFor("a", 1, func(c *inside) {
			box.log = append(box.log, "asks")
			box.log = append(box.log, c.ask("1", "look", "a"))
		})
		j := r.place(nil)
		check(r.script.Add(r.says("shell>x"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if len(box.log) < 3 || !slices.Equal(box.log[:3], []string{"asks", "private example.com", "the list"}) {
				t.Errorf("the sandbox saw %q", box.log)
			}
		}
	})
}

// A change of a script of which nobody can say whether it was made parks the run, and nothing behind the command runs.
func TestCommandCallUnknownChange(t *testing.T) {
	pay := tool("pay", core.EffectNotRepeatable, 0)
	pay.Scope = core.ScopeOutside
	pay.Limit.Timeout = 10 * time.Second
	play(t, 3, 20*time.Minute, []fake.Tool{shell(), pay, looks(0), sets(0)}, func(r *rig) func() {
		var told []string
		r.host.Owner.Silence("pay", fake.SilentUnchanged) // the system outside gives no answer, so nobody can know
		r.terminalFor("a", 1, func(c *inside) {
			told = append(told, c.ask("1", "pay", "shop"), c.ask("2", "look", "l"))
		})
		j := r.place(nil)
		check(r.script.Add(r.says("shell>x", "set>z"), r.says(allDone)))
		return func() {
			j.parked(core.ParkChangeUnknown)
			if !slices.Equal(told, []string{"stop", "stop"}) {
				t.Errorf("the code was told %q", told)
			}
			if r.count("call set") != 0 || r.count("call look") != 0 || r.count("call pay") != 1 {
				t.Errorf("calls went out after the change:\n%s", strings.Join(r.log, "\n"))
			}
		}
	})
}

// The holder dies while a command runs. The command runs again elsewhere: a call that was made is answered from the
// journal, and the count of the command goes on.
func TestCommandCallTakenOver(t *testing.T) {
	play(t, 5, 30*time.Minute, []fake.Tool{shell(), sets(time.Second)}, func(r *rig) func() {
		r.config.ScriptCalls = 2
		runs := 0
		var told []string
		code := func(m **member) func(c *inside) {
			return func(c *inside) {
				runs++
				one := c.ask("1", "set", "a")
				if runs == 1 {
					(*m).rt.Sleep(time.Minute) // it is killed in here
					return
				}
				told = append(told, one, c.ask("2", "set", "b"), c.ask("3", "set", "c"))
			}
		}
		add := func(name string, id byte) {
			m := new(*member)
			box := &terminal{m: m, code: code(m)}
			*m = r.add(name, id, Hooks{Sandbox: box})
		}
		add("a", 1)
		j := r.place(func(*runstate.OrderRow) {})
		check(r.script.Add(r.says("shell>x"), r.says(allDone)))
		r.when("answer set", time.Second, func() { r.w.Kill("a") })
		r.when("answer set", time.Minute, func() { add("b", 2) })
		return func() {
			j.ended(core.OutcomeFinished)
			want := []string{"ok", "ok", texts.Get("engine/script_call_limit.txt")}
			if got := r.changes(); runs != 2 || !slices.Equal(told, want) || got["a"] != 1 || got["b"] != 1 || len(got) != 2 {
				t.Errorf("%d runs of the command, the code was told %q, the changes are %v", runs, told, got)
			}
		}
	})
}

// A call that failed in planning changed nothing, and its entry does not describe what a later copy sends under the same id.
// When the holder dies before the result is written, the next copy therefore asks the call under a new number, with a new
// entry: the change that it makes stands in the journal.
func TestCommandCallPlanFailedThenTakenOver(t *testing.T) {
	play(t, 5, 30*time.Minute, []fake.Tool{shell(), sets(time.Second)}, func(r *rig) func() {
		runs := 0
		var told []string
		var changed []bool
		add := func(name string, id byte) {
			m := new(*member)
			box := &terminal{m: m, code: func(c *inside) {
				runs++
				if runs == 1 { // the plan fails, and the holder dies behind the entry of the call
					r.w.OnPoint("a", "tools/Plan", kernel.Fail().OnlyNth(1))
					r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(1))
				}
				told = append(told, c.ask("1", "set", "a"))
				changed = append(changed, c.changed(t))
			}}
			*m = r.add(name, id, Hooks{Sandbox: box})
		}
		add("a", 1)
		j := r.place(func(*runstate.OrderRow) {})
		check(r.script.Add(r.says("shell>x"), r.says(allDone)))
		r.when("journal script_calls", time.Minute, func() { add("b", 2) })
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.changes(); runs != 2 || !slices.Equal(told, []string{"ok"}) || got["a"] != 1 || r.count("call set") != 1 {
				t.Errorf("%d runs of the command, the code was told %q, the changes are %v", runs, told, got)
			}
			if !slices.Equal(changed, []bool{true}) {
				t.Errorf("the journal says that the command changed something: %v", changed)
			}
		}
	})
}

// No call of a script starts after the time of its command has passed: a call that still waits at the door is answered with
// ErrNoCommand, its tool is not called and the journal holds nothing of it.
func TestCommandCallAfterTheTimeOfTheCommand(t *testing.T) {
	short := shell()
	short.Limit.Timeout = 5 * time.Second
	slow := looks(2 * time.Minute)
	slow.Limit.Timeout = 5 * time.Minute
	play(t, 3, 30*time.Minute, []fake.Tool{short, slow, sets(0)}, func(r *rig) func() {
		runs := 0
		var first, second string
		var m **member
		_, m = r.terminalFor("a", 1, func(c *inside) {
			if runs++; runs > 1 {
				return
			}
			rt := (*m).rt
			done := rt.NewQueue(1)
			rt.Go("second", func() {
				rt.Sleep(time.Second) // the first call is served by now
				second = c.ask("2", "set", "b")
				done.Put(true)
			})
			first = c.ask("1", "look", "a")
			done.Take(-1)
		})
		r.place(nil)
		check(r.script.Add(r.says("shell>x"), r.says(allDone)))
		return func() {
			if first != "ok" || second != "error: "+ErrNoCommand.Error() {
				t.Errorf("the calls were answered %q and %q", first, second)
			}
			if r.count("call set") != 0 || r.count("journal script_calls") != 2 { // the entry of the first call and its result
				t.Errorf("a call started after the time of the command:\n%s", strings.Join(r.log, "\n"))
			}
		}
	})
}

// What a tool says about credits and apps reaches the journal with the plan, and the one question whether the command may be
// run again answers by it.
func TestCommandCountedCall(t *testing.T) {
	for name, c := range map[string]struct {
		counted core.Money
		repeat  bool
	}{
		"uncounted": {core.MoneyNo, true},
		"counted":   {core.MoneyYes, false},
		"not known": {core.MoneyNotKnown, false},
		"no mark":   {0, false},
	} {
		t.Run(name, func(t *testing.T) {
			look, sh := looks(0), shell()
			look.Counted, sh.Counted = c.counted, c.counted
			play(t, 3, 10*time.Minute, []fake.Tool{sh, look}, func(r *rig) func() {
				var repeat []bool
				r.terminalFor("a", 1, func(in *inside) {
					in.ask("1", "look", "l")
					calls, err := in.run.(ScriptRecords).ScriptCalls(in.key)
					if err != nil || len(calls) != 1 {
						t.Errorf("the calls of the command are %v (%v)", calls, err)
					}
					repeat = append(repeat, journal.MayRepeat(calls))
				})
				j := r.place(nil)
				check(r.script.Add(r.says("shell>x"), r.says(allDone)))
				return func() {
					j.ended(core.OutcomeFinished)
					if !slices.Equal(repeat, []bool{c.repeat}) {
						t.Errorf("the command may be repeated: %v, want %v", repeat, c.repeat)
					}
					// The call of the model, the command itself, has the mark of its tool in the entry of its answer.
					var marks []uint32
					for _, e := range j.entries() {
						if e.Kind != journal.KindAnswer {
							continue
						}
						answer := must(journal.DecodeBody(e.Kind, e.Body)).(*journalv1.Answer)
						for _, p := range answer.GetParts() {
							if call := p.GetToolCall(); call != nil {
								marks = append(marks, call.GetCounted())
							}
						}
					}
					if !slices.Equal(marks, []uint32{uint32(c.counted)}) {
						t.Errorf("the answers have the marks %v, want %d", marks, c.counted)
					}
				}
			})
		})
	}
}
