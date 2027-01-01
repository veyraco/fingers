package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

const notRun = "These commands were not run again"

// spares turns the machines of the host into ones that may be taken back and lets no save in the background succeed, so
// that everything since the start is lost with such a machine.
func spares(o *office, ids ...byte) []*engineCopy {
	o.host.Sandboxes.Spare()
	var out []*engineCopy
	for i, id := range ids {
		c := o.add(string(rune('a'+i)), id)
		c.broker.fails["save"] = -1
		out = append(out, c)
	}
	return out
}

// The commands after the stored files run again in their order under their keys, no model is asked for it, the model is
// told nothing, and the time is noted as lost.
func TestLostCommandsRunAgain(t *testing.T) {
	inOffice(t, 5, func(o *office) func() {
		spares(o, 1)
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		j.says(0, runs("slow b"))
		j.says(30*time.Second, reads("notes"))
		j.says(0)
		o.after(func() bool { return o.ended["slow b"] == 1 }, time.Second, func() { o.host.Sandboxes.Lose(j.rc.Run) })
		return func() {
			messages := j.finished()
			j.told(messages, notRun, 0)
			j.told(messages, replaced, 0)
			boxes := j.boxes()
			if len(boxes) != 2 || !boxes[0].Ref.Spare || boxes[1].Ref.Spare {
				t.Fatalf("the run had the sandboxes %+v", boxes)
			}
			if len(boxes[1].Ran) != 3 || !slices.Equal(boxes[1].Ran[:2], boxes[0].Ran) {
				t.Errorf("the first sandbox ran %v, the second %v", boxes[0].Ran, boxes[1].Ran)
			}
			if got := string(boxes[1].Files["notes"]); got != "closes at six" {
				t.Errorf("the file holds %q", got)
			}
			if n := len(o.script.Requests()); n != 4 {
				t.Errorf("the model was asked %d times, want 4", n)
			}
			if row := j.row(); !row.SpareUsed || row.Repeating || row.FaultSeconds < 15 || row.RedoThrough != 0 {
				t.Errorf("the run notes %+v", row.SpareRecord)
			}
		}
	})
}

// A command that ends differently stops the repeat: it and what came after it are named, and as many model steps as were
// lost are marked so that nobody pays for them.
func TestOtherExitStopsTheRepeatAndStepsAreRedone(t *testing.T) {
	inOffice(t, 5, func(o *office) func() {
		spares(o, 1)
		times := 0
		o.host.Sandboxes.Use(func(files map[string][]byte, p port.ToolPlan) port.ToolResult {
			r := fake.RunCommand(files, p)
			if string(r.Body) == "first" {
				if times++; times > 1 {
					r.Details = []byte(`{"exitCode":1}`)
				}
			}
			return r
		}, nil)
		j := o.place(7200)
		j.says(0, runs("first"))
		j.says(0, runs("second"))
		j.says(0, runs("slow third"))
		for range 3 {
			j.says(0, reads("notes"))
		}
		j.says(0)
		o.after(func() bool { return o.begun["slow third"] == 1 }, time.Second, func() { o.host.Sandboxes.Lose(j.rc.Run) })
		return func() {
			messages := j.finished()
			j.told(messages, notRun, 1)
			for _, name := range []string{`- bash {\"command\":\"first\"}`, `- bash {\"command\":\"second\"}`} {
				if !strings.Contains(messages, name) {
					t.Errorf("the notice does not name %s:\n%s", name, messages)
				}
			}
			var redo []bool
			for _, req := range o.script.Requests() {
				redo = append(redo, req.Redo)
			}
			if want := []bool{false, false, false, true, true, true, false}; !slices.Equal(redo, want) {
				t.Errorf("the steps that make good what was lost are %v, want %v", redo, want)
			}
		}
	})
}

// The holder that dies in the middle of a repeat leaves the note that it owes one, and the next holder ends it.
func TestNextHolderEndsTheRepeat(t *testing.T) {
	inOffice(t, 5, func(o *office) func() {
		spares(o, 1, 2)
		j := o.place(7200)
		j.says(0, runs("slow a"))
		j.says(0, writes("notes", "closes at six"))
		j.says(30*time.Second, reads("notes"))
		j.says(0, reads("notes"))
		j.says(0)
		o.after(func() bool { return len(j.boxes()) == 1 && len(j.boxes()[0].Ran) == 2 }, time.Second,
			func() { o.host.Sandboxes.Lose(j.rc.Run) })
		// A second after the new sandbox is there, the first command runs again and the second has not.
		o.after(func() bool { return len(j.boxes()) == 2 }, time.Second, func() { o.w.Kill(j.holder().name) })
		return func() {
			messages := j.finished()
			j.told(messages, notRun, 0)
			boxes := j.boxes()
			last := boxes[len(boxes)-1]
			if got := string(last.Files["notes"]); got != "closes at six" {
				t.Errorf("the file holds %q in %+v", got, boxes)
			}
			// No time is asked for: it counts from the repeat of the new holder, which may only have to wait a moment.
			if row := j.row(); row.Repeating || !row.SpareUsed {
				t.Errorf("the run notes %+v", row.SpareRecord)
			}
		}
	})
}

// losing is a run of the bench whose calls can be run again.
type losing struct {
	*working
	made  map[core.Turn][]journal.ScriptCall // what the code of the command of a turn called
	owed  bool
	lost  time.Duration
	redo  core.Turn
	notes int           // how often the end of a repeat was noted
	early time.Duration // the lost time that was noted before the repeat
	stays int           // how often the run was noted as staying
	// how often a replaced machine was noted without a repeat
	replaced int

	replayed []core.Turn        // the commands whose door for a replay was opened
	open     int                // of those doors, the ones that were not ended
	missed   map[core.Turn]bool // the command whose code asks for something that the record does not answer
	halted   error              // why the run is halted, nil while it goes on
	listens  func(cause error)  // whoever listens for that now (halting.Run)
}

// OnHalt implements halting.Run, as the engine's runs do.
func (l *losing) OnHalt(fn func(cause error)) (off func()) {
	l.listens = fn
	if l.halted != nil {
		fn(l.halted)
	}
	return func() { l.listens = nil }
}

// halt stops the run or takes it away.
func (l *losing) halt(cause error) {
	l.halted = cause
	if l.listens != nil {
		l.listens(cause)
	}
}

func (l *losing) MayStartAgain() bool  { return true }
func (l *losing) MayHaveSandbox() bool { return false }

func (l *losing) ScriptCalls(key core.ToolKey) ([]journal.ScriptCall, error) {
	return l.made[key.Turn], nil
}

func (l *losing) ReplayScript(key core.ToolKey) (func() bool, error) {
	l.replayed = append(l.replayed, key.Turn)
	l.open++
	return func() bool {
		l.open--
		return l.missed[key.Turn]
	}, nil
}

// SandboxCalls says nothing: the box knows the calls that it saw end by itself.
func (l *losing) SandboxCalls(context.Context, uint64) ([]engine.SandboxCall, error) { return nil, nil }

func (l *losing) NoteRepeat(_ context.Context, lost time.Duration) error {
	l.owed, l.early = true, lost
	return nil
}

func (l *losing) NoteStays(context.Context) error {
	l.stays++
	return nil
}

func (l *losing) CutScript(context.Context, core.ToolKey) (func(), error) { return func() {}, nil }

func (l *losing) NoteRepeated(_ context.Context, lost time.Duration, redo core.Turn) error {
	l.owed, l.lost, l.redo = false, l.early+lost, redo
	l.notes++
	return nil
}

func (b *bench) losing() *losing {
	b.host.Sandboxes.Spare()
	return &losing{working: b.run(), made: map[core.Turn][]journal.ScriptCall{}}
}

func (l *losing) does(tool, arguments string) (port.ToolResult, error) {
	l.turn++
	p := must(l.b.ports.Tools.Plan(context.Background(), l.rc, port.ToolCall{
		Number: 1, ProviderID: "call_1", Tool: tool, Arguments: []byte(arguments), Origin: port.OriginEngineLoop,
	}))
	return l.b.s.Exec(context.Background(), l, p, l.key())
}

// loses runs commands, takes the machine away and makes one call more. It returns what the model is told then.
func (l *losing) loses(commands ...string) string {
	for _, c := range commands {
		if _, err := l.does("bash", fmt.Sprintf(`{"command":%q}`, c)); err != nil {
			l.b.t.Errorf("%s: %v", c, err)
		}
	}
	l.b.host.Sandboxes.Lose(l.rc.Run)
	if _, err := l.does("write", `{"path":"notes","content":"x"}`); err != nil {
		l.b.t.Errorf("the call after the loss: %v", err)
	}
	check(l.b.s.EndOfTurn(context.Background(), l))
	return strings.Join(l.told, "\n")
}

// ran returns how many commands the sandbox that stays ran before the call after the loss.
func (l *losing) ran() int {
	boxes := l.b.host.Sandboxes.Of(l.rc.Run)
	if len(boxes) != 2 {
		l.b.t.Errorf("the run had the sandboxes %+v", boxes)
		return 0
	}
	return len(boxes[1].Ran) - 1
}

// At most ten commands run again, and at most five minutes of recorded time; what is left is named.
func TestRepeatHasAnEnd(t *testing.T) {
	for name, c := range map[string]struct {
		commands int
		each     time.Duration
		ran      int
	}{
		"ten commands": {commands: 12, each: time.Second, ran: 10},
		"five minutes": {commands: 8, each: 40 * time.Second, ran: 7},
	} {
		t.Run(name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				b.host.Sandboxes.Use(nil, func(p port.ToolPlan) time.Duration {
					if p.Tool == "bash" {
						return c.each
					}
					return 0
				})
				l := b.losing()
				var commands []string
				for i := range c.commands {
					commands = append(commands, fmt.Sprintf("step %02d", i+1))
				}
				told := l.loses(commands...)
				if ran := l.ran(); ran != c.ran {
					t.Errorf("%d commands ran again, want %d", ran, c.ran)
				}
				for i, command := range commands {
					if named := strings.Contains(told, command+`"}`); named != (i >= c.ran) {
						t.Errorf("%s: named is %v:\n%s", command, named, told)
					}
				}
				lossTurn := core.Turn(c.commands + 1)
				if l.owed || l.notes != 1 || l.lost <= 0 || l.redo != 2*lossTurn {
					t.Errorf("the run notes owed %v, %d times, lost %v, redo through %d", l.owed, l.notes, l.lost, l.redo)
				}
			})
		})
	}
}

// A command whose code changed something outside is not run again, and the notice names what it called.
func TestCommandThatCalledAToolIsNotRunAgain(t *testing.T) {
	onBench(t, func(b *bench) {
		l := b.losing()
		l.made[2] = []journal.ScriptCall{
			{Tool: "tasks__create", Effect: core.EffectNotRepeatable}, {Tool: "tasks__create", Effect: core.EffectNotRepeatable},
		}
		told := l.loses("make a list", "add two items", "show them")
		if ran := l.ran(); ran != 1 {
			t.Errorf("%d commands ran again, want 1", ran)
		}
		if !strings.Contains(told, `(its code called: "tasks__create", "tasks__create")`) || !strings.Contains(told, "show them") {
			t.Errorf("the model is told:\n%s", told)
		}
	})
}

// A command whose code only read through tools, with no call that is counted, is run again, each with its door for a
// replay. A counted read stops the repeat, as a change does.
func TestCommandThatOnlyReadIsRunAgain(t *testing.T) {
	for name, c := range map[string]struct {
		counted core.Money
		ran     int
	}{
		"not counted": {counted: core.MoneyNo, ran: 3},
		"counted":     {ran: 1}, // nobody knows that it is not
	} {
		t.Run(name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				l := b.losing()
				l.made[2] = []journal.ScriptCall{
					{Tool: "tasks__list", Effect: core.EffectReads, Counted: c.counted, Answered: true},
				}
				told := l.loses("make a list", "count the items", "show them")
				if ran := l.ran(); ran != c.ran {
					t.Errorf("%d commands ran again, want %d", ran, c.ran)
				}
				if named := strings.Contains(told, notRun); named != (c.ran < 3) {
					t.Errorf("the model is told:\n%s", told)
				}
				if len(l.replayed) != c.ran || l.open != 0 {
					t.Errorf("doors were opened for %v, %d are still open", l.replayed, l.open)
				}
			})
		})
	}
}

// A command whose code asks, when it is run again, for something that the record does not answer is named as lost, and
// nothing after it runs.
func TestRepeatThatAsksForMoreIsNamed(t *testing.T) {
	onBench(t, func(b *bench) {
		l := b.losing()
		l.made[2] = []journal.ScriptCall{{Tool: "tasks__list", Effect: core.EffectReads, Counted: core.MoneyNo}}
		l.missed = map[core.Turn]bool{2: true}
		told := l.loses("make a list", "count the items", "show them")
		if ran := l.ran(); ran != 2 {
			t.Errorf("%d commands ran again, want 2", ran)
		}
		if strings.Contains(told, `make a list"}`) || !strings.Contains(told, `count the items"} (its code called: "tasks__list")`) ||
			!strings.Contains(told, `show them"}`) || l.open != 0 {
			t.Errorf("%d doors are open, the model is told:\n%s", l.open, told)
		}
	})
}

// A command that ends as before and writes other output is run again, and the model is told that the output changed.
func TestOtherOutputIsSaid(t *testing.T) {
	onBench(t, func(b *bench) {
		times := 0
		b.host.Sandboxes.Use(func(files map[string][]byte, p port.ToolPlan) port.ToolResult {
			r := fake.RunCommand(files, p)
			if p.Tool == "bash" {
				times++
				r.Body = fmt.Appendf(nil, "run %d", times)
			}
			return r
		}, nil)
		l := b.losing()
		told := l.loses("date")
		if !strings.Contains(told, "its output changed") || strings.Contains(told, notRun) || l.redo != 0 {
			t.Errorf("redo through %d, the model is told:\n%s", l.redo, told)
		}
	})
}

// A spare sandbox that gives no answer for two minutes is given up, and the lost commands run elsewhere.
func TestSilentSpareSandboxIsGivenUp(t *testing.T) {
	onBench(t, func(b *bench) {
		l := b.losing()
		if _, err := l.does("write", `{"path":"notes","content":"x"}`); err != nil {
			t.Fatal(err)
		}
		b.broker.fails["exec"] = -1
		binds := 0
		b.broker.binds = func() {
			binds++
			b.broker.fails["exec"] = 0
		}
		began := b.rt.Steady()
		_, err := l.does("read", `{"path":"notes"}`)
		took := b.rt.Steady() - began
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("the call ends with %v", err)
		}
		if took < awayLongest || took > awayLongest+time.Minute || binds != 1 {
			t.Errorf("the sandbox was given up after %v, with %d new ones", took, binds)
		}
		if l.notes != 1 || l.lost < awayLongest {
			t.Errorf("the end of the repeat was noted %d times, lost %v", l.notes, l.lost)
		}
	})
}
