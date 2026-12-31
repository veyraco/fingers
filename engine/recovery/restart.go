package recovery

import (
	"context"
	"errors"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

// restart ends the attempt of a run whose journal has lost entries, or may have lost them (lost). What the run thought is
// gone, what it changed is not: the change rows of the order say it, and the calls of the next attempt are compared with
// them (FG58, toolcall). So before the end every key of this attempt that may still change something is closed, and its row
// says what became of it.
//
// Whether there is another attempt is for the life cycle to decide (FG16). It gives none while nobody knows whether a change
// was made that must not be made twice, and none after a stop. The journal gets an open and a close entry behind what is
// left of it, so whoever reads it finds how the attempt ended. The open entry carries the mark of the loss, because it is
// newer than the entry that the row names: without the mark, a restart that is cut off behind it would look like a journal
// that lost nothing (lost).
//
// Nobody is asked about a command of the sandbox. Its row says that nobody knows, and that alone keeps no attempt back.
func (t *takeover) restart(h *held, changes []runstate.ChangeRow) error {
	h.lost = true
	for i := range changes {
		c := &changes[i]
		if c.State != core.ChangePlanned && c.State != core.ChangeUnknown {
			continue
		}
		owners, err := t.owners(h)
		if err != nil {
			return err
		}
		fate, err := owners.Close(c)
		if err != nil {
			return err
		}
		if err := t.settle(c, fate); err != nil {
			return err
		}
	}
	// The entries that named the signals which were applied may be among the lost ones. A stop is never followed by another
	// attempt, so one that is there counts.
	var signals []journal.Signal
	if err := t.ask("recovery/signals", func(ctx context.Context) (err error) {
		signals, err = t.r.d.Signals.List(ctx, h.ref)
		return err
	}); err != nil {
		return err
	}
	cause := engine.Cause{Kind: engine.CauseError, Err: ErrJournalLost, Incomplete: true}
	for _, s := range signals {
		if s.Kind == journal.SignalStop {
			cause = engine.Cause{Kind: engine.CauseStop, Incomplete: true}
		}
	}
	if err := t.fail(h, cause); err != nil {
		return err
	}
	t.r.count(func(s *Stats) { s.Restarted++ })
	return nil
}

// fail ends the attempt of a run through the life cycle. A job handle that does not open does not keep the run from ending.
func (t *takeover) fail(h *held, cause engine.Cause) error {
	if err := h.takeHandle(); errors.Is(err, engine.ErrLost) {
		return err
	}
	if err := h.know(); err != nil {
		return err
	}
	_, err := t.r.d.Lifecycle.Fail(t.ctx, h, cause)
	return err
}
