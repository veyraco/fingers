package lifecycle

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// ending is how an attempt ends, and what becomes of its order.
type ending struct {
	outcome  core.Outcome
	state    core.OrderState
	evidence port.Evidence // set when the order is done
	due      time.Time     // when the wait for the proof ends; zero: nothing happens by itself
	dueKind  core.DueKind
}

// close ends the attempt: the sandbox is given back, then comes the close entry, then the row of the run, the order, the
// evidence and the end of the held time in one write (FG15). From the entry on the end is final (RC70).
//
// A person's stop never waits for a journal: a parked run that was stopped ends by its row alone when its journal has a gap,
// cannot be read or takes no entry. It has done nothing since its last entry, so only the stop itself is missing there.
func (l *Lifecycle) close(ctx context.Context, r engine.Run, e ending) (engine.Verdict, error) {
	row := l.leave(ctx, r)
	at, err := appendEntry(r, journal.KindClose, &journalv1.Close{
		Outcome: uint32(e.outcome), EvidenceRef: e.evidence.ID, Totals: r.Totals(),
	})
	if err != nil && (isLost(err) || e.outcome != core.OutcomeStopped || row.State != core.RunParked) {
		return after(err), err
	}
	return l.end(ctx, r.Fence(), row, e, at)
}

// end makes the state write of a close entry. row names the saved files. When the run has ended already the first end stands
// (FG15).
func (l *Lifecycle) end(ctx context.Context, f core.Fence, row runstate.RunRow, e ending, at journal.Pos) (engine.Verdict, error) {
	in := runstate.EndInput{
		Org: row.Org, Run: row.ID, Order: row.Order, Outcome: e.outcome, OrderState: e.state,
		DueAt: e.due, DueKind: e.dueKind, LastEpoch: at.Epoch, LastNumber: at.Number, CheckpointRef: row.CheckpointRef,
	}
	if e.state == core.OrderDone {
		var err error
		if in.Evidence, err = evidenceBody(e.evidence); err != nil {
			return engine.Ended, err
		}
	}
	var first runstate.EndResult
	err := l.write(ctx, f, func(ctx context.Context) (err error) {
		first, err = l.d.State.EndRun(ctx, f, in)
		return err
	})
	if errors.Is(err, runstate.ErrState) && !first.EndedAt.IsZero() {
		err = nil
	}
	if err != nil {
		return after(err), err
	}
	l.packLater(closedRun{journal.Ref{Org: row.Org, Run: row.ID}, row.Attempt})
	return engine.Ended, nil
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
// The close entry has less than the first write had. What is missing is read from the order: the kind of the proof, and its
// deadline when an outside event is awaited. A digest of the evidence and a deadline that the check named are lost, and a
// failed attempt is not followed by another one, because the entry does not say why it failed. A park entry names the saved
// files and a close entry does not: then the row keeps the name that it has.
func (l *Lifecycle) Settle(ctx context.Context, f core.Fence, row runstate.RunRow, entries []journal.Entry) (settled bool, err error) {
	closed, parked, parkedAt, err := fate(entries)
	if err != nil {
		return false, err
	}
	switch {
	case closed != nil:
		_, err = l.endAgain(ctx, f, row, closed, entries[len(entries)-1].Pos)
		return err == nil, err
	case parked != nil && row.State == core.RunRunning && (journal.Pos{Epoch: row.LastEpoch, Number: row.LastNumber}).Before(parkedAt):
		at := entries[len(entries)-1].Pos
		in := runstate.ParkInput{
			Org: row.Org, Run: row.ID, Order: row.Order, Reason: core.ParkReason(parked.GetReason()),
			LastEpoch: at.Epoch, LastNumber: at.Number, CheckpointRef: parked.GetCheckpointRef(),
		}
		if due := parked.GetDueAt(); due != nil {
			in.DueAt = due.AsTime()
		}
		err = l.writePark(ctx, f, in)
		return err == nil, err
	}
	return false, nil
}

// endAgain makes the state write of a close entry that is in the journal already.
func (l *Lifecycle) endAgain(ctx context.Context, f core.Fence, row runstate.RunRow, closed *journalv1.Close, at journal.Pos) (engine.Verdict, error) {
	order, err := l.order(ctx, f, row.Org, row.Order)
	if err != nil {
		return after(err), err
	}
	e := ending{outcome: core.Outcome(closed.GetOutcome()), state: core.OrderNotFinished}
	switch e.outcome {
	case core.OutcomeFinished:
		e.state, e.evidence = core.OrderDone, port.Evidence{Kind: order.ProofKind, ID: closed.GetEvidenceRef()}
	case core.OutcomeWaitingForProof:
		e = waits(order, time.Time{})
	case core.OutcomeSuperseded:
		e.state = core.OrderQueued
	}
	return l.end(ctx, f, row, e, at)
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
