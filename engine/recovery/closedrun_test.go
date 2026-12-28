package recovery

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

// The close entry of a run can land in the journal while every confirmation of it is lost. The copy then parks the run by its
// row alone, and a person may say go on. The close entry is the end all the same: the run is ended by it, and nothing is
// written, asked or changed behind it.

// stood is what an attempt had done when its run parked behind its close entry.
type stood struct {
	kinds string
	asked int
	made  string
}

func standing(r *rig, j *job, run core.RunID) stood {
	n := 0
	for _, q := range r.asked {
		if q.run == run {
			n++
		}
	}
	return stood{kinds: j.kinds(run), asked: n, made: fmt.Sprint(r.made()["item"], r.made()["item2"])}
}

// wake tells every copy again that the run goes on, as a signal that comes twice does.
func (j *job) wake(run core.RunID) {
	for _, m := range j.r.copies {
		if !j.r.w.Killed(m.name) {
			m.e.Wake(j.rc.Org, run, core.ShardOf(run, shards), engine.WakeResume)
		}
	}
}

// endedByItsEntry says that nothing followed the close entry of the run, and that the run ended once, with the position and
// the numbers of that entry.
func endedByItsEntry(r *rig, j *job, run core.RunID, then stood, ends []runstate.EndInput) error {
	if now := standing(r, j, run); now != then {
		return fmt.Errorf("behind the close entry the attempt went from %+v to %+v", then, now)
	}
	entries, err := j.entries(run)
	if err != nil {
		return err
	}
	last := entries[len(entries)-1]
	if last.Kind != journal.KindClose {
		return fmt.Errorf("the last entry is %s", last.Kind)
	}
	body, err := journal.DecodeBody(last.Kind, last.Body)
	if err != nil {
		return err
	}
	closed := body.(*journalv1.Close)
	var of []runstate.EndInput
	for _, in := range ends {
		if in.Run == run {
			of = append(of, in)
		}
	}
	if len(of) != 1 {
		return fmt.Errorf("the run was ended %d times", len(of))
	}
	in, row := of[0], j.rowOf(run)
	if row.State != core.RunEnded || row.Outcome != core.Outcome(closed.GetOutcome()) || in.LastEpoch != last.Pos.Epoch || in.LastNumber != last.Pos.Number {
		return fmt.Errorf("the row is %s with %s at %d.%d; the entry at %s says %s", row.State, row.Outcome, in.LastEpoch, in.LastNumber,
			last.Pos, core.Outcome(closed.GetOutcome()))
	}
	report := closed.GetReport()
	if (in.Totals == nil) != (report == nil) || len(in.ModelUse) != len(report.GetModelUse()) ||
		report != nil && (in.Totals.Turns != report.GetTurns() || in.Totals.ToolCalls != report.GetToolCalls()) {
		return fmt.Errorf("the end hands over %+v and %+v, the entry says %v", in.Totals, in.ModelUse, report)
	}
	return nil
}

// A run that ended as it should and was never told so.
func TestGoOnBehindACloseEntry(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{looks(0), sets(0)}, func(r *rig) func() error {
		var ends []runstate.EndInput
		r.lifeStates = func(s runstate.Store) runstate.Store { return spied{s, &ends} }
		r.add("a", 1)
		j := r.place(core.PriorityOrdered, r.answer("set>item"))
		deaf, again := true, false
		var then stood
		r.deaf = func(_ string, kind journal.Kind) bool { return deaf && kind == journal.KindClose }
		r.when(j.is(core.RunParked), time.Second, func() {
			deaf, then = false, standing(r, j, j.run())
			j.resume()
		})
		r.when(j.is(core.RunEnded), time.Minute, func() {
			again = true
			j.wake(j.run())
		})
		return func() error {
			if !again {
				return fmt.Errorf("the run did not park and end: %s", j.kinds(j.run()))
			}
			if err := errors.Join(r.sound(), j.ended(core.OutcomeFinished, core.OrderDone)); err != nil {
				return err
			}
			if ends[0].Totals == nil {
				return errors.New("the end of a finished run has no numbers")
			}
			return endedByItsEntry(r, j, j.run(), then, ends)
		}
	})
}

// A restart, the end of an attempt whose journal lost entries, that was never told that its close entry landed.
func TestGoOnBehindTheCloseEntryOfARestart(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{looks(0), sets(0), approving()}, func(r *rig) func() error {
		var ends []runstate.EndInput
		r.lifeStates = func(s runstate.Store) runstate.Store { return spied{s, &ends} }
		j, lost := lostByPosition(r)
		deaf, again := true, false
		var first core.RunID
		var then stood
		r.deaf = func(by string, kind journal.Kind) bool { return deaf && by == "b" && kind == journal.KindClose }
		r.when(func() bool { return lost() && j.is(core.RunParked)() }, time.Minute, func() {
			deaf, first = false, j.run()
			then = standing(r, j, first)
			j.resume()
		})
		r.when(func() bool { return then.kinds != "" && j.rowOf(first).State == core.RunEnded }, time.Minute, func() {
			again = true
			j.wake(first)
		})
		return func() error {
			if !again {
				return errors.New("the restart did not park and end")
			}
			if err := forLoss(r, j, ends); err != nil {
				return err
			}
			return endedByItsEntry(r, j, first, then, ends)
		}
	})
}

// Without a close entry the run goes on behind what its journal holds, also when the last entry was never confirmed.
func TestGoOnWithoutACloseEntry(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{looks(0), sets(0)}, func(r *rig) func() error {
		r.add("a", 1)
		j := r.place(core.PriorityOrdered, r.answer("set>item"))
		deaf, asked := true, 0
		r.deaf = func(_ string, kind journal.Kind) bool { return deaf && kind == journal.KindResults }
		r.when(j.is(core.RunParked), time.Second, func() {
			deaf, asked = false, len(r.asked)
			j.resume()
		})
		return func() error {
			if asked == 0 || len(r.asked) <= asked {
				return fmt.Errorf("the model was asked %d times before the run parked and %d times in all", asked, len(r.asked))
			}
			if made := r.made(); made["item"] != 1 {
				return fmt.Errorf("the changes are %v", made)
			}
			return errors.Join(r.sound(), j.ended(core.OutcomeFinished, core.OrderDone))
		}
	})
}
