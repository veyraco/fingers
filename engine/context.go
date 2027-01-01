package engine

import (
	"context"
	"errors"
	"time"

	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

// This file is what a run does for the hook ContextControl.

var _ ContextRun = (*actor)(nil)

// History implements ContextRun.
func (a *actor) History() (History, error) {
	p, err := a.conversation()
	if err != nil {
		a.broken = err
		return History{}, err
	}
	return History{
		Blocks: p.blocks, Turns: p.turns, Changing: p.changing, Replaces: p.replaces, Compacted: p.compacted, Fresh: p.fresh,
		Fixed: len(a.prefix.Encoded.Bytes) + len(a.core),
	}, nil
}

// Rebuild implements ContextRun.
func (a *actor) Rebuild(blocks []dialect.Block) error {
	err := a.rebuild(blocks)
	if err != nil {
		a.broken = err
	}
	return err
}

// Model implements ContextRun.
func (a *actor) Model() dialect.ModelRecord { return a.model }

// Effort implements ContextRun.
func (a *actor) Effort() string { return a.effort() }

// Compacted implements ContextRun.
func (a *actor) Compacted(m *journalv1.Compacted) error {
	_, err := a.append(journal.KindCompacted, m)
	switch {
	case err == nil:
		a.loop.compactions++
		spent(a.totals, m.GetCalls())
	case !errors.Is(err, journal.ErrTooLarge):
		a.broken = err
	}
	return err
}

// Changes implements ContextRun.
func (a *actor) Changes() (rows []runstate.ChangeRow, err error) {
	err = a.state.try(a.halt.work, func(ctx context.Context) (err error) {
		rows, err = a.e.d.State.ChangesOfOrder(ctx, a.ref.Org, a.row.Order)
		return err
	})
	return rows, err
}

// Ready implements ContextRun. A run that is about to park for its definitions is not ready. Otherwise the lease is asked
// first, as before a step of the run itself, and then whether the run may still act.
func (a *actor) Ready(after time.Duration) error {
	if undefined(a.broken) {
		return a.broken
	}
	if after > 0 {
		if err := a.halt.sleep(a.e.d.RT, after); err != nil {
			return err
		}
	}
	if err := a.proved(); err != nil {
		return err
	}
	return a.granted()
}

// Note implements ContextRun.
func (a *actor) Note() *any { return &a.context }

// shorten lets the hook make the results of calls shorter. It changes the text only: what people saw stays as it was.
func (a *actor) shorten(results []callResult) {
	for i := range results {
		if r := &results[i]; r.sent && !r.aborted && !r.reused && r.result.Status.Answered() {
			if body := a.e.h.Context.Result(a, r.plan, r.result); len(r.result.Content) == 0 {
				r.result.Body = body
			}
		}
	}
}
