package lifecycle

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// ending is how an attempt ends, and what becomes of its order. The close entry holds all of it (entry, endingOf), so that
// every repeat of the end writes exactly what the first one did (FG15).
type ending struct {
	outcome  core.Outcome
	state    core.OrderState
	evidence port.Evidence // set when the order is done
	due      time.Time     // when the wait for the proof ends; zero: nothing happens by itself
	dueKind  core.DueKind
	failure  string // the fingerprint of the error that ended the attempt; empty when no error did (FG16)
	unread   bool   // the journal is not read: the run is not packed here

	// The numbers of the end (runstate.EndInput). The close entry holds them, so a repeat hands over the same ones.
	report *journalv1.RunReport // nil: not known
	limit  runstate.LimitKind   // zero: no limit, or not known
	what   *journalv1.Failure   // nil: no error, or not known
}

// entry is the close entry of an end: all that the row of the run and its order get after it. checkpoint names the saved
// files, when there are any.
func (e ending) entry(checkpoint string, totals *journalv1.Totals) *journalv1.Close {
	m := &journalv1.Close{
		Outcome: uint32(e.outcome), EvidenceRef: e.evidence.ID, Totals: totals, OrderState: uint32(e.state),
		DueKind: uint32(e.dueKind), CheckpointRef: checkpoint, FailureFingerprint: e.failure,
		Report: e.report, Limit: uint32(e.limit), Failure: e.what,
	}
	if e.evidence.Digest != ([32]byte{}) {
		m.EvidenceDigest = e.evidence.Digest[:]
	}
	if !e.due.IsZero() {
		m.DueAt = timestamppb.New(e.due)
	}
	return m
}

// endingOf reads the end out of a close entry that holds it. kind is the proof that the order needs: the evidence of a done
// order is of this kind, or the run would not have been closed as done.
func endingOf(m *journalv1.Close, kind core.ProofKind) ending {
	e := ending{
		outcome: core.Outcome(m.GetOutcome()), state: core.OrderState(m.GetOrderState()), dueKind: core.DueKind(m.GetDueKind()),
		failure: m.GetFailureFingerprint(),
		report:  m.GetReport(), limit: runstate.LimitKind(m.GetLimit()), what: m.GetFailure(),
	}
	if due := m.GetDueAt(); due != nil {
		e.due = due.AsTime()
	}
	if e.state == core.OrderDone {
		e.evidence = port.Evidence{Kind: kind, ID: m.GetEvidenceRef()}
		copy(e.evidence.Digest[:], m.GetEvidenceDigest())
	}
	return e
}

// older reads the end out of a close entry without order_state, which was written before the entry held the whole end: what
// is missing is read from the order. A digest of the evidence and a deadline that the check named are lost, and a failed
// attempt is not followed by another one, because the entry does not say why it failed.
func older(m *journalv1.Close, order runstate.OrderRow) ending {
	e := ending{outcome: core.Outcome(m.GetOutcome()), state: core.OrderNotFinished}
	switch e.outcome {
	case core.OutcomeFinished:
		e.state, e.evidence = core.OrderDone, port.Evidence{Kind: order.ProofKind, ID: m.GetEvidenceRef()}
	case core.OutcomeWaitingForProof:
		e = waits(order, time.Time{}, time.Time{})
	case core.OutcomeSuperseded:
		e.state = core.OrderQueued
	}
	return e
}

// close ends the attempt: the sandbox is given back, then comes the close entry, which holds the whole end, then what end
// does. From the entry on the end is final (RC70). unsent is the epoch of the park that the run is stopped in, or zero; see
// end.
//
// A person's stop never waits for a journal: a parked run that was stopped ends by its row alone when its journal has a gap,
// cannot be read or takes no entry. It has done nothing since its last entry, so only the stop itself is missing there. Its
// journal is listed for the sweeper like any other, and Pack stores what is left of it.
func (l *Lifecycle) close(ctx context.Context, r engine.Run, e ending, unsent core.Epoch) (engine.Verdict, error) {
	row := l.leave(ctx, r)
	entry := e.entry(row.CheckpointRef, r.Totals())
	at, err := appendEntry(r, journal.KindClose, entry)
	if err != nil && (isLost(err) || e.outcome != core.OutcomeStopped || row.State != core.RunParked) {
		return after(err), err
	}
	return l.end(ctx, r.Fence(), row, endingOf(entry, e.evidence.Kind), r.Flags(), at, unsent)
}

// end does what follows a close entry at the position at, in this order: the journal is listed for the sweeper, so that a
// copy that dies before the packing leaves a journal that some sweep still packs (Ready); no change row of the run stays
// planned; the run, its order and the evidence are written in one step; and the record is packed without holding the place.
// Every step changes nothing the second time, and when the run has ended already the first end stands (FG15).
//
// The listing is tried again like a question to any other store, because nobody repeats an end whose row is written. When the
// journal store refuses it all that time, the run ends all the same, and the write that ends it marks the row
// (runstate.RunRow.JournalNotListed). The packing lists the journal too; when that is lost as well, a sweep finds the mark
// (Relist).
//
// A zero position means that the journal took no entry. It is listed all the same: a journal that no list names would outlive
// every rule on deletion, whatever is left in it.
//
// flags is what the run had read (FG51). unsent is the epoch of a park behind which the run did not go on: a call that is
// still only planned in that epoch was never sent.
func (l *Lifecycle) end(
	ctx context.Context, f core.Fence, row runstate.RunRow, e ending, flags runstate.Flags, at journal.Pos, unsent core.Epoch,
) (engine.Verdict, error) {
	ref := journal.Ref{Org: row.Org, Run: row.ID}
	err := l.ask(ctx, f, "lifecycle/list", func(ctx context.Context) error { return l.d.Journal.Close(ctx, ref, l.d.RT.Now()) })
	if isLost(err) {
		return engine.Lost, err
	}
	notListed := err != nil
	if err := l.settlePlanned(ctx, f, row, unsent); err != nil {
		return after(err), err
	}
	in := runstate.EndInput{
		Org: row.Org, Run: row.ID, Order: row.Order, Outcome: e.outcome, OrderState: e.state,
		DueAt: e.due, DueKind: e.dueKind, LastEpoch: at.Epoch, LastNumber: at.Number, CheckpointRef: row.CheckpointRef,
		FailureFingerprint: e.failure, JournalNotListed: notListed, Flags: flags,
	}
	e.numbers(&in)
	if e.state == core.OrderDone {
		if in.Evidence, err = evidenceBody(e.evidence); err != nil {
			return engine.Ended, err
		}
	}
	var first runstate.EndResult
	err = l.write(ctx, f, func(ctx context.Context) (err error) {
		first, err = l.d.State.EndRun(ctx, f, in)
		return err
	})
	if errors.Is(err, runstate.ErrState) && !first.EndedAt.IsZero() {
		err = nil
	}
	if err != nil {
		return after(err), err
	}
	if !e.unread && row.Tries < runstate.MaxTries { // packing reads the journal
		l.packLater(ref)
	}
	return engine.Ended, nil
}

// settlePlanned writes what became of the change rows of a run that ends and are still only planned: nobody looks at them
// again, so none stays planned (FG33). One that is known never to have been sent is refused; of any other nobody can say
// whether it was made.
func (l *Lifecycle) settlePlanned(ctx context.Context, f core.Fence, row runstate.RunRow, unsent core.Epoch) error {
	var changes []runstate.ChangeRow
	if err := l.write(ctx, f, func(ctx context.Context) (err error) {
		changes, err = l.d.State.ChangesOfOrder(ctx, row.Org, row.Order)
		return err
	}); err != nil {
		return err
	}
	for _, c := range changes {
		if c.Key.Run != row.ID || c.State != core.ChangePlanned {
			continue
		}
		state := core.ChangeUnknown
		if unsent != 0 && c.Key.Epoch == unsent {
			state = core.ChangeRefused
		}
		err := l.write(ctx, f, func(ctx context.Context) error {
			return l.d.State.SettleChange(ctx, f, row.Org, c.Key, state, "")
		})
		// The row is settled already, or gone: what somebody else said stands.
		if err != nil && !errors.Is(err, runstate.ErrState) && !errors.Is(err, runstate.ErrNotFound) {
			return err
		}
	}
	return nil
}

// evidenceBody is the evidence as the order row keeps it (FG13, RC30): the number of the proof kind, the id, and the
// SHA-256 digest in hexadecimal, which is left out when it is not known.
func evidenceBody(e port.Evidence) ([]byte, error) {
	body := struct {
		Kind   core.ProofKind `json:"kind"`
		ID     string         `json:"id"`
		Digest string         `json:"digest,omitempty"`
	}{Kind: e.Kind, ID: e.ID}
	if e.Digest != ([32]byte{}) {
		body.Digest = hex.EncodeToString(e.Digest[:])
	}
	return json.Marshal(body)
}

// Settle implements engine.Lifecycle. It makes the state write that a dead copy left out: its journal ends with a park or a
// close entry, and the row of the run does not say so yet (FG27, FG30, RC70). Recovery asks it about every run that it takes
// over, before it lets the run go on. f is the fence of the new holder, row the row of the run, and entries its accepted
// entries with plain bodies, with or without the open entry of the takeover.
//
// A run that was parked and got its place back also ends its journal with the park entry until its copy writes the next one.
// Its row tells it apart: the write of a park notes the position of the entry, and a resume leaves it there. Such a run is
// not parked again, because nobody would wake it a second time.
//
// Settle reports whether the run is settled; then nobody goes on with it. It writes nothing for any other run, and it
// changes nothing when the write was made after all. An error that wraps runstate.ErrState means that the order of a
// parked run was closed in the meantime; the caller ends such a run as stopped.
//
// A close entry holds the whole end, so the write is the one that the first copy would have made (older reads an entry that
// was written before that). A park entry names the saved files; a close entry without a name leaves the name of the row.
func (l *Lifecycle) Settle(ctx context.Context, f core.Fence, row runstate.RunRow, entries []journal.Entry) (settled bool, err error) {
	closed, parked, parkedAt, err := fate(entries)
	if err != nil {
		return false, err
	}
	switch {
	case closed != nil:
		_, err = l.endAgain(ctx, f, row, closed, entries)
		return err == nil, err
	case parked != nil && row.State == core.RunRunning && (journal.Pos{Epoch: row.LastEpoch, Number: row.LastNumber}).Before(parkedAt):
		flags, err := flagsOf(entries)
		if err != nil {
			return false, err
		}
		at := entries[len(entries)-1].Pos
		in := runstate.ParkInput{
			Org: row.Org, Run: row.ID, Order: row.Order, Reason: core.ParkReason(parked.GetReason()),
			LastEpoch: at.Epoch, LastNumber: at.Number, CheckpointRef: parked.GetCheckpointRef(), Flags: flags, Earlier: earlierOf(parked),
		}
		if due := parked.GetDueAt(); due != nil {
			in.DueAt = due.AsTime()
		}
		err = l.writePark(ctx, f, in)
		return err == nil, err
	}
	return false, nil
}

// earlierOf returns the earlier changes that a park entry names. An entry from before the field names none. A key that cannot
// be read is left out and still counted: the park must not fail for it.
func earlierOf(parked *journalv1.Park) runstate.EarlierChanges {
	var out runstate.EarlierChanges
	for _, text := range parked.GetEarlier() {
		if key, err := core.ParseToolKey(text); err == nil && len(out.Keys) < runstate.MaxEarlier {
			out.Keys = append(out.Keys, key)
		}
	}
	out.Count = max(int(parked.GetEarlierCount()), len(parked.GetEarlier()))
	return out
}

// endAgain does what follows a close entry that is in the journal already. entries are the entries of the journal, which
// also say what the run had read.
func (l *Lifecycle) endAgain(
	ctx context.Context, f core.Fence, row runstate.RunRow, closed *journalv1.Close, entries []journal.Entry,
) (engine.Verdict, error) {
	order, err := l.order(ctx, f, row.Org, row.Order)
	if err != nil {
		return after(err), err
	}
	e := endingOf(closed, order.ProofKind)
	if closed.GetOrderState() == 0 {
		e = older(closed, order)
	}
	if order.Kind == core.OrderKindAnswer || setUpWithoutProof(order) {
		e.evidence = port.Evidence{} // of no proof, whatever proof the row of such an order names
	}
	if saved := closed.GetCheckpointRef(); saved != "" {
		row.CheckpointRef = saved
	}
	flags, err := flagsOf(entries)
	if err != nil {
		return engine.Ended, err
	}
	unsent, err := parkedEpoch(entries)
	if err != nil {
		return engine.Ended, err
	}
	return l.end(ctx, f, row, e, flags, entries[len(entries)-1].Pos, unsent)
}

// fate says how the journal of a run ends: with its close entry, with a park entry that nothing follows, or with neither.
// The open entry of a takeover does not count; that of a resume does. parkedAt is the position of the park entry.
func fate(entries []journal.Entry) (closed *journalv1.Close, parked *journalv1.Park, parkedAt journal.Pos, err error) {
	for _, e := range entries {
		if e.Kind != journal.KindClose && e.Kind != journal.KindPark && e.Kind != journal.KindOpen {
			parked = nil
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return nil, nil, journal.Pos{}, fmt.Errorf("lifecycle: entry %s: %w", e.Pos, err)
		}
		switch m := body.(type) {
		case *journalv1.Close:
			if closed == nil {
				closed = m
			}
		case *journalv1.Park:
			parked, parkedAt = m, e.Pos
		case *journalv1.Open:
			if m.GetReason() != journalv1.OpenReason_OPEN_REASON_TAKEOVER {
				parked = nil
			}
		}
	}
	return closed, parked, parkedAt, nil
}

// parkedEpoch returns the epoch of the park entry behind which the run did nothing, or zero. Behind it there may be the
// messages of people, the open entries of takeovers and the close entry: none of them sends a call. A call that is only
// planned in that epoch was never sent.
//
// It is zero too when the run parked by its row alone before in that epoch, which the journal shows by a resume without a park
// entry in front, or with only the open entries of takeovers between: a change may have been sent then and its row left
// planned, so the later entry shows nothing about it (FG33).
func parkedEpoch(entries []journal.Entry) (epoch core.Epoch, err error) {
	parked, tookOver := false, false // tookOver: an open entry of a takeover is behind the last park entry
	var last core.Epoch              // of the entry before, whatever it is
	alone := map[core.Epoch]bool{}
	for _, e := range entries {
		var reason journalv1.OpenReason
		if e.Kind == journal.KindOpen {
			body, err := journal.DecodeBody(e.Kind, e.Body)
			if err != nil {
				return 0, fmt.Errorf("lifecycle: entry %s: %w", e.Pos, err)
			}
			reason = body.(*journalv1.Open).GetReason()
		}
		before := last
		last = e.Pos.Epoch
		switch {
		case e.Kind == journal.KindClose || e.Kind == journal.KindSteer:
			continue
		case reason == journalv1.OpenReason_OPEN_REASON_TAKEOVER:
			tookOver = true
			continue
		case reason == journalv1.OpenReason_OPEN_REASON_RESUME && (!parked || tookOver):
			// The run parked by its row alone behind the last entry, or a copy that took the run over went on without an entry
			// in front of its calls and did so.
			alone[before] = true
			if !parked {
				alone[epoch] = true
			}
		}
		parked, tookOver, epoch = e.Kind == journal.KindPark, false, e.Pos.Epoch
	}
	if !parked || alone[epoch] {
		return 0, nil
	}
	return epoch, nil
}

// flagsOf returns what a run had read, by its journal: its start, its results, the calls of its scripts and the entries that
// note it (FG51). The entries have plain bodies.
func flagsOf(entries []journal.Entry) (f runstate.Flags, err error) {
	type flagged interface {
		GetPrivateRead() bool
		GetHosts() []string
	}
	for _, e := range entries {
		switch e.Kind {
		case journal.KindOpen, journal.KindResults, journal.KindFlags, journal.KindScriptCalls, journal.KindMove:
		default:
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return f, fmt.Errorf("lifecycle: entry %s: %w", e.Pos, err)
		}
		if open, ok := body.(*journalv1.Open); ok {
			body = open.GetStart() // only the first entry of a run has one
		}
		if m, ok := body.(flagged); ok {
			f = f.Join(runstate.Flags{PrivateRead: m.GetPrivateRead(), Hosts: m.GetHosts()})
		}
		if m, ok := body.(*journalv1.Move); ok && len(m.GetOpening()) > 0 { // what the host put in front may be private
			f = f.Join(runstate.Flags{PrivateRead: true})
		}
	}
	return f, nil
}
