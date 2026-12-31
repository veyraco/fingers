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
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
)

// A door that is cut drops the calls that wait, takes no new one and says whether one is still served.
func TestCutDoor(t *testing.T) {
	w := kernel.New(1)
	rt := w.Runtime("copy")
	done := false
	rt.Go("test", func() {
		b := &batch{}
		key := core.ToolKey{Turn: 1, Call: 1}
		d := b.open(key, rt.NewQueue(1))
		call := func() *commandCall {
			return &commandCall{in: ExternalCall{Parent: key}, answers: rt.NewQueue(1)}
		}
		first, second := call(), call()
		if !b.leave(first) || !b.leave(second) || b.waiting(d) != first {
			t.Error("the calls do not wait at the door")
		}
		if got, busy := b.cut(key); got != d || !busy {
			t.Error("the call that is served is not seen")
		}
		if v, ok := second.answers.Take(0); !ok || !errors.Is(v.(commandAnswer).err, ErrNoCommand) {
			t.Errorf("the waiting call was answered %v", v)
		}
		if b.leave(call()) {
			t.Error("a door that is cut takes a call")
		}
		b.served(d)
		if _, busy := b.cut(key); busy {
			t.Error("the door is still busy")
		}
		b.takeAgain(d)
		if !b.leave(call()) {
			t.Error("the door takes no call again")
		}
		done = true
	})
	if err := w.Run(time.Minute); err != nil || !done {
		t.Fatalf("done %v: %v", done, err)
	}
}

// A run that is noted as staying off spare machines gets no second note, which would say that no repeat is owed. An actor
// without an engine panics when it writes one.
func TestStayingIsNotedOnce(t *testing.T) {
	a := &actor{}
	a.spareUsed.Store(true)
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("a second note was written: %v", p)
		}
	}()
	if err := a.noteUsed(context.Background()); err != nil {
		t.Error(err)
	}
}

// lateStays holds the note that a run stays off spare machines back for a while, and keeps what was written, in order.
type lateStays struct {
	runstate.Store
	rt      core.Runtime
	written *[]bool // whether each note says that a repeat is owed
}

func (s lateStays) NoteSpare(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID, n runstate.SpareRecord) error {
	if !n.Repeating {
		s.rt.Sleep(time.Second)
	}
	*s.written = append(*s.written, n.Repeating)
	return s.Store.NoteSpare(ctx, f, org, run, n)
}

// A note that a run stays does not overtake the note that a repeat is owed, which a later holder has to find.
func TestStayingDoesNotOvertakeAnOwedRepeat(t *testing.T) {
	play(t, 5, 10*time.Minute, []fake.Tool{shell()}, func(r *rig) func() {
		var written []bool
		var m **member
		_, m = r.terminalFor("a", 1, func(c *inside) {
			a, rt := c.run.(*actor), (*m).rt
			a.e.d.State = lateStays{Store: a.e.d.State, rt: rt, written: &written}
			rt.Go("stays", func() {
				if err := a.NoteStays(c.ctx); err != nil {
					t.Error(err)
				}
			})
			rt.Sleep(100 * time.Millisecond)
			if err := a.NoteRepeat(c.ctx, time.Second); err != nil {
				t.Error(err)
			}
			rt.Sleep(5 * time.Second)
		})
		j := r.place(nil)
		check(r.script.Add(r.says("shell>one"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if len(written) == 0 || !written[len(written)-1] {
				t.Errorf("the notes say that a repeat is owed: %v", written)
			}
		}
	})
}

// The door of a command that is run again answers from the record alone: the same id, tool and arguments get the first
// result, and everything else is refused and noted. No call is made.
func TestReplayedScriptGetsOnlyWhatIsRecorded(t *testing.T) {
	look := tool("look", core.EffectReads, 0)
	play(t, 5, 10*time.Minute, []fake.Tool{shell(), look}, func(r *rig) func() {
		var first core.ToolKey
		var said string
		ran := 0
		r.terminalFor("a", 1, func(c *inside) {
			if ran++; ran == 1 {
				first, said = c.key, c.ask("1", "look", "a")
				return
			}
			run := c.run.(LostWork)
			refused := func(id, tool, target string) {
				if _, err := c.askUnder(first, id, tool, target); !errors.Is(err, ErrNoCommand) {
					t.Errorf("%s %s %s: %v", id, tool, target, err)
				}
			}
			same := func() {
				out, err := c.askUnder(first, "1", "look", "a")
				if err != nil || string(out.Result.Body) != said {
					t.Errorf("the replayed call got %q and %v, the first one %q", out.Result.Body, err, said)
				}
			}
			refused("1", "look", "a") // the command has ended and no door is open

			end := must(run.ReplayScript(first))
			same()
			same()
			if end() {
				t.Error("a replay that asks what it asked before missed something")
			}
			refused("1", "look", "a")

			for _, more := range [][3]string{{"2", "look", "a"}, {"1", "look", "b"}, {"1", "shell", "a"}} {
				end = must(run.ReplayScript(first))
				refused(more[0], more[1], more[2])
				if !end() {
					t.Errorf("%v: nothing was noted as missed", more)
				}
			}
		})
		j := r.place(nil)
		check(r.script.Add(r.says("shell>one"), r.says("shell>two"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if ran != 2 || r.count("call look") != 1 {
				t.Errorf("%d commands, the tool was called %d times", ran, r.count("call look"))
			}
		}
	})
}

const dug = "the beds are dug"

// onSpare is the sandbox of a copy on a machine that may be taken back.
type onSpare struct {
	*terminal
	on        bool
	lost      func() time.Duration
	abandoned int
}

// Exec answers with a text that nothing else in a request holds.
func (s *onSpare) Exec(ctx context.Context, r Run, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	result, err := s.terminal.Exec(ctx, r, p, key)
	result.Body = []byte(dug)
	return result, err
}

func (s *onSpare) Gives() bool                              { return true }
func (s *onSpare) OnSpare(Run) bool                         { return s.on }
func (s *onSpare) Leave(context.Context, Run) (bool, error) { return true, nil }
func (s *onSpare) Abandon(Run)                              { s.abandoned++ }
func (s *onSpare) Rest(context.Context, Run)                {}

func (s *onSpare) Lost(Run) time.Duration {
	if s.lost == nil {
		return 0
	}
	return s.lost()
}

// A call of a script that acts outside from a spare machine gets no change row, and the sandbox is given back under its
// command.
func TestScriptActsOutsideFromSpare(t *testing.T) {
	send := sets(time.Second)
	send.Scope = core.ScopeOutside
	play(t, 2, 10*time.Minute, []fake.Tool{shell(), send}, func(r *rig) func() {
		told := ""
		m := new(*member)
		box := &onSpare{terminal: &terminal{m: m, code: func(c *inside) { told = c.ask("1", "set", "a") }}, on: true}
		*m = r.add("a", 1, Hooks{Sandbox: box})
		j := r.place(nil)
		check(r.script.Add(r.says("shell>one"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			want := strings.ReplaceAll(texts.Get("engine/tool_service_failed.txt"), "{{name}}", send.Def.Name)
			if strings.TrimSpace(told) != strings.TrimSpace(want) {
				t.Errorf("the code was told %q", told)
			}
			if told == "ok" || box.abandoned != 1 || len(r.changes()) != 0 || r.count("call set") != 0 {
				t.Errorf("told %q, abandoned %d times, the changes %v", told, box.abandoned, r.changes())
			}
		}
	})
}

// The time that a command waits because its machine was lost is not the tool's time.
func TestLostTimeIsNotTheToolsTime(t *testing.T) {
	short := shell()
	short.Limit.Timeout = time.Minute
	play(t, 2, 10*time.Minute, []fake.Tool{short}, func(r *rig) func() {
		m := new(*member)
		// The steady clock of the simulation begins at zero, so a time does not say whether it was taken.
		var began, ended time.Duration
		var running, over bool
		box := &onSpare{terminal: &terminal{m: m, code: func(*inside) {
			began, running = (*m).rt.Steady(), true
			(*m).rt.Sleep(2 * time.Minute)
			ended, over = (*m).rt.Steady(), true
		}}}
		box.lost = func() time.Duration {
			switch {
			case !running:
				return 0
			case !over:
				return (*m).rt.Steady() - began
			}
			return ended - began
		}
		*m = r.add("a", 1, Hooks{Sandbox: box})
		j := r.place(nil)
		check(r.script.Add(r.says("shell>one"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			var sent []string
			for _, req := range r.script.Requests() {
				for _, s := range req.Content.Sections {
					for _, data := range s.Data {
						sent = append(sent, string(data))
					}
				}
			}
			if !slices.ContainsFunc(sent, func(s string) bool { return strings.Contains(s, dug) }) {
				t.Errorf("the model never got the result of the command:\n%s", strings.Join(sent, "\n"))
			}
		}
	})
}
