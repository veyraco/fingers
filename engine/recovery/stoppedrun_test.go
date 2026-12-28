package recovery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// A run that parked behind its close entry, which no copy ever heard of, is over. A stop of a person finds it parked: it
// is ended by the entry, whatever the entry says, and not as stopped unless the entry says so.

// blind is the run store of an engine that can be kept from reading orders.
type blind struct {
	runstate.Store
	broken *bool
}

func (s blind) Order(ctx context.Context, org core.OrgID, id core.OrderID) (runstate.OrderRow, error) {
	if *s.broken {
		return runstate.OrderRow{}, errAway
	}
	return s.Store.Order(ctx, org, id)
}

// quoted is the run store of a run that parks for a new quote: its order is not released.
type quoted struct{ runstate.Store }

func (s quoted) Park(ctx context.Context, f core.Fence, in runstate.ParkInput) error {
	in.Reason, in.OrderState = core.ParkQuote, core.OrderNotReleased
	return s.Store.Park(ctx, f, in)
}

// runOn writes what an engine wrote that did not look for the close entry: it took the run up behind it and parked it
// again, for why. The close entry is then not the last one, so the journal of such a run does not pass rig.sound.
func (j *job) runOn(why core.ParkReason) {
	ctx, ref, row, sealer := context.Background(), j.ref(), j.row(), j.r.sealer()
	stored := j.stored(j.run())
	last := stored[len(stored)-1].Pos
	for _, e := range []struct {
		kind journal.Kind
		body proto.Message
	}{
		{journal.KindOpen, &journalv1.Open{
			Reason: journalv1.OpenReason_OPEN_REASON_RESUME, Attempt: uint32(row.Attempt), ManifestHash: row.ManifestHash[:],
			LastAccepted: &journalv1.Position{Epoch: uint32(last.Epoch), Number: uint32(last.Number)},
		}},
		{journal.KindPark, &journalv1.Park{Reason: uint32(why)}},
	} {
		pos := journal.Pos{Epoch: last.Epoch, Number: stored[len(stored)-1].Pos.Number + 1}
		body := must(journal.EncodeBody(e.kind, e.body))
		entry := journal.Entry{Pos: pos, Kind: e.kind, Body: must(sealer.Seal(j.rc.Org, ref, pos, e.kind, body))}
		check(j.r.kept.Append(ctx, ref, entry))
		stored = append(stored, entry)
	}
}

// stopAgain is a second stop, as a person who presses the button twice sends it. A run that has ended counts no signal.
func (j *job) stopAgain() {
	check(j.r.kept.Put(context.Background(), j.ref(), journal.Signal{ID: [16]byte{2}, Kind: journal.SignalStop}))
	if _, err := j.r.db.NoteSignal(j.rc.Org, j.run()); err != nil && !errors.Is(err, runstate.ErrState) {
		check(err)
	}
	j.wake(j.run())
}

// byTheEntry says that the run ended once, with what its first close entry says, at the end of its journal, and that the
// journal took nothing after the run had parked.
func byTheEntry(r *rig, j *job, then stood, ends []runstate.EndInput, want core.Outcome) error {
	run := j.run()
	if now := standing(r, j, run); now != then {
		return fmt.Errorf("behind the park the attempt went from %+v to %+v", then, now)
	}
	entries, err := j.entries(run)
	if err != nil {
		return err
	}
	var closed *journalv1.Close
	for _, e := range entries {
		if e.Kind == journal.KindClose && closed == nil {
			body, err := journal.DecodeBody(e.Kind, e.Body)
			if err != nil {
				return err
			}
			closed = body.(*journalv1.Close)
		}
	}
	if closed == nil || core.Outcome(closed.GetOutcome()) != want {
		return fmt.Errorf("the close entry says %v, want %s", closed, want)
	}
	if len(ends) != 1 {
		return fmt.Errorf("the run was ended %d times", len(ends))
	}
	in, row, last := ends[0], j.row(), entries[len(entries)-1].Pos
	if row.State != core.RunEnded || row.Outcome != want || in.OrderState != core.OrderState(closed.GetOrderState()) ||
		in.LastEpoch != last.Epoch || in.LastNumber != last.Number {
		return fmt.Errorf("the row is %s with %s; the end is %+v, the journal ends at %s", row.State, row.Outcome, in, last)
	}
	report := closed.GetReport()
	if (in.Totals == nil) != (report == nil) || len(in.ModelUse) != len(report.GetModelUse()) ||
		report != nil && (in.Totals.Turns != report.GetTurns() || in.Totals.ToolCalls != report.GetToolCalls()) {
		return fmt.Errorf("the end hands over %+v and %+v, the entry says %v", in.Totals, in.ModelUse, report)
	}
	return nil
}

func TestStopBehindACloseEntry(t *testing.T) {
	for name, c := range map[string]struct {
		answers func(r *rig) []fake.Answer
		outcome core.Outcome
		// ranOn: an engine that did not look for the close entry ran the run past it. blind: the engine cannot read the
		// order when the stop comes. quote: the run parked for a new quote, so its order is not released. released: that quote
		// was approved, so the order is queued while the run is still parked.
		ranOn, blind, quote, released bool
	}{
		"finished": {outcome: core.OutcomeFinished, answers: finishing},
		"failed": {outcome: core.OutcomeFailed, answers: func(r *rig) []fake.Answer {
			refused := fake.Answer{Refuse: port.ErrTooLong{}}
			return []fake.Answer{r.answer("look>a"), refused, refused}
		}},
		"limit": {outcome: core.OutcomeLimit, answers: func(r *rig) (out []fake.Answer) {
			for range 6 {
				out = append(out, r.answer("look>same"))
			}
			return out
		}},
		"run past its close entry": {outcome: core.OutcomeFinished, answers: finishing, ranOn: true},
		"the order is not read":    {outcome: core.OutcomeFinished, answers: finishing, blind: true},
		"parked for a quote":       {outcome: core.OutcomeFinished, answers: finishing, ranOn: true, quote: true},
		"the quote is approved":    {outcome: core.OutcomeFinished, answers: finishing, ranOn: true, quote: true, released: true},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 20*time.Minute, []fake.Tool{looks(0), sets(0)}, func(r *rig) func() error {
				var ends []runstate.EndInput
				r.lifeStates = func(s runstate.Store) runstate.Store {
					if c.quote {
						s = quoted{s}
					}
					return spied{s, &ends}
				}
				broken := false
				r.engStates = func(_ core.Runtime, s runstate.Store) runstate.Store { return blind{s, &broken} }
				reads := 0
				r.reads = func(journal.Ref) { reads++ }
				r.add("a", 1)
				j := r.place(core.PriorityOrdered, c.answers(r)...)
				deaf, again, settled := true, false, 0
				var then stood
				r.deaf = func(_ string, kind journal.Kind) bool { return deaf && kind == journal.KindClose }
				r.when(j.is(core.RunParked), time.Second, func() {
					deaf, broken = false, c.blind
					if c.ranOn {
						why := core.ParkJournalUnavailable
						if c.quote {
							why = core.ParkQuote
						}
						j.runOn(why)
						if c.released {
							check(r.db.MoveOrder(j.rc.Org, j.rc.Order, core.OrderQueued))
						}
					}
					then = standing(r, j, j.run())
					j.stop()
				})
				r.when(j.is(core.RunEnded), time.Minute, func() {
					settled = reads
					j.stopAgain()
					again = true
				})
				return func() error {
					if !again {
						return fmt.Errorf("the run did not park and end: it is %s, %s", j.row().State, j.kinds(j.run()))
					}
					if reads != settled {
						return fmt.Errorf("the journal was read %d times after the run had ended", reads-settled)
					}
					if !c.ranOn {
						if err := r.sound(); err != nil {
							return err
						}
					}
					if state := j.order().State; c.outcome == core.OutcomeFinished && state != core.OrderDone {
						return fmt.Errorf("the order of a finished run is %s", state)
					}
					return byTheEntry(r, j, then, ends, c.outcome)
				}
			})
		})
	}
}

func finishing(r *rig) []fake.Answer { return []fake.Answer{r.answer("set>item")} }

// Without a close entry a stop ends a parked run as stopped.
func TestStopWithoutACloseEntry(t *testing.T) {
	play(t, 2, 20*time.Minute, []fake.Tool{looks(0), sets(0)}, func(r *rig) func() error {
		r.add("a", 1)
		j := r.place(core.PriorityOrdered, r.answer("set>item"))
		deaf := true
		r.deaf = func(_ string, kind journal.Kind) bool { return deaf && kind == journal.KindResults }
		r.when(j.is(core.RunParked), time.Second, func() {
			deaf = false
			j.stop()
		})
		return func() error {
			if row := j.row(); row.State != core.RunEnded || row.Outcome != core.OutcomeStopped {
				return fmt.Errorf("the run is %s with %s: %s", row.State, row.Outcome, j.kinds(j.run()))
			}
			return r.sound()
		}
	})
}

// A go on finds the close entry also when it is not the last one, and before the order and the manifest are read: a
// failure there would write a second close entry behind the first.
func TestGoOnReadsTheCloseEntryFirst(t *testing.T) {
	for name, ranOn := range map[string]bool{"the order is not read": false, "run past its close entry": true} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 20*time.Minute, []fake.Tool{looks(0), sets(0)}, func(r *rig) func() error {
				var ends []runstate.EndInput
				r.lifeStates = func(s runstate.Store) runstate.Store { return spied{s, &ends} }
				broken := false
				r.engStates = func(_ core.Runtime, s runstate.Store) runstate.Store { return blind{s, &broken} }
				r.add("a", 1)
				j := r.place(core.PriorityOrdered, finishing(r)...)
				deaf := true
				var then stood
				r.deaf = func(_ string, kind journal.Kind) bool { return deaf && kind == journal.KindClose }
				r.when(j.is(core.RunParked), time.Second, func() {
					deaf, broken = false, true
					if ranOn {
						j.runOn(core.ParkJournalUnavailable)
					}
					then = standing(r, j, j.run())
					j.resume()
				})
				return func() error {
					if then.kinds == "" {
						return errors.New("the run did not park")
					}
					if !ranOn {
						if err := r.sound(); err != nil {
							return err
						}
					}
					return byTheEntry(r, j, then, ends, core.OutcomeFinished)
				}
			})
		})
	}
}
