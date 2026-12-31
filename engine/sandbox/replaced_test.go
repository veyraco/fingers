package sandbox

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// replaced returns the numbers of the lines "machine replaced" of the journal of a run, and the kind of the entry behind
// each of them, zero for a line that is the last one.
func (j *job) replaced() (lines []uint32, behind []journal.Kind) {
	rt := core.NewRuntime()
	entries, _, err := journal.Load(context.Background(), j.o.kept, journal.NewSealer(rt, j.o.host.KeyRing.Connect(rt)),
		journal.Ref{Org: j.rc.Org, Run: j.rc.Run})
	check(err)
	for _, e := range entries {
		if len(behind) > 0 && behind[len(behind)-1] == 0 {
			behind[len(behind)-1] = e.Kind
		}
		if e.Kind != journal.KindFlags {
			continue
		}
		if n := must(journal.DecodeBody(e.Kind, e.Body)).(*journalv1.Flags).GetMachinesReplaced(); n > 0 {
			lines, behind = append(lines, n), append(behind, 0)
		}
	}
	return lines, behind
}

// A taken machine whose commands run again is one line of the journal, also when the holder dies in the middle and the next
// one ends the repeat. The line stands in front of the results of the call during which they ran again, so that a holder
// that dies in the model call behind them has it written.
func TestTheJournalSaysThatAMachineWasReplaced(t *testing.T) {
	for name, dies := range map[string]bool{"one holder": false, "the holder dies in the repeat": true} {
		t.Run(name, func(t *testing.T) {
			inOffice(t, 5, func(o *office) func() {
				spares(o, 1, 2)
				j := o.place(7200)
				j.says(0, runs("slow a"))
				j.says(0, writes("notes", "closes at six"))
				j.says(30*time.Second, reads("notes"))
				j.says(0)
				o.after(func() bool { return len(j.boxes()) == 1 && len(j.boxes()[0].Ran) == 2 }, time.Second,
					func() { o.host.Sandboxes.Lose(j.rc.Run) })
				if dies {
					o.after(func() bool { return len(j.boxes()) == 2 }, time.Second, func() { o.w.Kill(j.holder().name) })
				}
				return func() {
					j.finished()
					lines, behind := j.replaced()
					if !slices.Equal(lines, []uint32{1}) || !slices.Equal(behind, []journal.Kind{journal.KindResults}) {
						t.Errorf("the journal says %v, in front of entries of the kinds %v", lines, behind)
					}
				}
			})
		})
	}
}

// A sandbox that was lost for another reason is no replaced machine.
func TestAnotherLossIsNoReplacedMachine(t *testing.T) {
	inOffice(t, 5, func(o *office) func() {
		spares(o, 1)
		j := o.place(7200)
		j.says(0, runs("slow b"))
		j.says(30*time.Second, reads("notes"))
		j.says(0)
		o.after(func() bool { return o.begun["slow b"] == 1 }, time.Second,
			func() { o.host.Sandboxes.LoseAs(j.rc.Run, port.SandboxCauseOutOfMemory) })
		return func() {
			j.finished()
			if lines, _ := j.replaced(); lines != nil {
				t.Errorf("the journal says %v", lines)
			}
		}
	})
}

// NoteReplaced implements engine.LostWork.
func (l *losing) NoteReplaced() { l.replaced++ }

// A machine that was taken when everything was stored runs nothing again, and was replaced all the same.
func TestStoredRunSaysThatItsMachineWasReplaced(t *testing.T) {
	for name, c := range map[string]struct {
		cause port.SandboxCause
		lines int
	}{"taken": {port.SandboxCauseMachineTaken, 1}, "crashed": {port.SandboxCauseCrashed, 0}} {
		t.Run(name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				l := b.losing()
				if _, err := l.does("write", `{"path":"notes","content":"x"}`); err != nil {
					t.Error(err)
				}
				check(b.s.EndOfTurn(context.Background(), l))
				b.rt.Sleep(time.Minute) // the save behind the turn
				b.host.Sandboxes.LoseAs(l.rc.Run, c.cause)
				b.rt.Sleep(b.s.d.HoldLongest + time.Minute) // the hold timer notices it while no call waits
				if _, err := l.does("write", `{"path":"more","content":"y"}`); err != nil {
					t.Error(err)
				}
				check(b.s.EndOfTurn(context.Background(), l))
				if boxes := b.host.Sandboxes.Of(l.rc.Run); len(boxes) != 2 || l.replaced != c.lines || l.notes != 0 {
					t.Errorf("%d lines and %d repeats with the sandboxes %+v", l.replaced, l.notes, boxes)
				}
			})
		})
	}
}

// A taken machine is one line also when the broker gives the run another sandbox only at the third try.
func TestTriesToBindAreNoReplacedMachines(t *testing.T) {
	onBench(t, func(b *bench) {
		l := b.losing()
		if _, err := l.does("write", `{"path":"notes","content":"x"}`); err != nil {
			t.Error(err)
		}
		check(b.s.EndOfTurn(context.Background(), l))
		b.rt.Sleep(time.Minute) // the save behind the turn
		b.host.Sandboxes.LoseAs(l.rc.Run, port.SandboxCauseMachineTaken)
		box := b.s.known(l)
		box.mu.Lock()
		box.doubt = true // as a call without an answer leaves it
		box.mu.Unlock()
		b.broker.fails["bind"] = 2
		if _, err := l.does("write", `{"path":"more","content":"y"}`); err != nil {
			t.Error(err)
		}
		check(b.s.EndOfTurn(context.Background(), l))
		boxes := b.host.Sandboxes.Of(l.rc.Run)
		if len(boxes) != 2 || b.broker.fails["bind"] != 0 || l.replaced != 1 || l.notes != 0 {
			t.Errorf("%d lines and %d repeats with the sandboxes %+v", l.replaced, l.notes, boxes)
		}
	})
}
