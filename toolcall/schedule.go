package toolcall

import (
	"context"
	"errors"
	"slices"

	"github.com/veyraco/fingers/core"
)

// schedule runs the planned calls in groups, one group after the other: all reading calls that follow each other, or one
// changing call (FG22, DV-01). A call whose questions are calls of their own (port.ToolPlan.Script) is a group of its own.
func (b *batch) schedule(ctx context.Context) error {
	for i := 0; i < len(b.items); {
		if b.count(i); b.verdict != Continue {
			return nil
		}
		first := b.items[i]
		i++
		if first.result != nil {
			continue
		}
		group := []*item{first}
		for !first.alone() && i < len(b.items) && (b.items[i].result != nil || !b.items[i].alone()) {
			if b.items[i].result == nil {
				group = append(group, b.items[i])
			}
			i++
		}
		err := b.group(ctx, group)
		for _, it := range group {
			b.ended(it)
		}
		if err != nil || b.verdict != Continue {
			return err
		}
	}
	return nil
}

// group checks the calls of a group in call order, all of them before the first one starts, and then runs them (GR615).
func (b *batch) group(ctx context.Context, group []*item) error {
	allowed := group
	if b.d.Check != nil {
		allowed = make([]*item, 0, len(group))
		for _, it := range group {
			if b.stopped() {
				b.stop(group)
				return nil
			}
			refusal, endRun, err := b.d.Check(ctx, it.Planned)
			if errors.Is(err, ErrDeclined) {
				if b.stopped() { // the stop wins (GR664)
					b.stop(group)
					return nil
				}
				if refusal, err = b.declined(ctx, it, refusal); err != nil {
					return b.interrupted(err, it.at)
				}
			}
			if err != nil {
				// A check that failed because the stop ended the context is the stop. While the context lives it is an
				// error, also after a stop: a lost lease must reach the caller (GR664).
				if ctx.Err() != nil && b.stopped() {
					b.stop(group)
					return nil
				}
				return err
			}
			if b.stopped() { // the stop wins over a refusal that comes with it (GR664)
				b.stop(group)
				return nil
			}
			if refusal == "" {
				allowed = append(allowed, it)
				continue
			}
			it.result = failure(refusal, nil)
			it.result.EndRun = endRun
			b.d.useYes(it.Plan.Digest) // see ended
			if err := b.settleRefused(ctx, it); err != nil || b.verdict != Continue {
				return err
			}
		}
	}
	// A call that waits for a yes holds back the calls after it: the model wrote them to follow it.
	var asks *item
	i, err := b.held(ctx, allowed)
	if err != nil || b.verdict != Continue {
		return err
	}
	if i < len(allowed) {
		allowed, asks = allowed[:i], allowed[i]
	}
	allowed = slices.DeleteFunc(slices.Clone(allowed), func(it *item) bool { return it.result != nil }) // see held
	if len(allowed) == 0 && asks == nil {
		return nil
	}
	if b.stopped() {
		b.stop(group)
		return nil
	}
	if len(allowed) > 0 {
		run := b.reads
		switch {
		case allowed[0].changes():
			run = b.change
		case allowed[0].Plan.Script:
			run = b.script
		}
		if err := run(ctx, allowed); err != nil || b.verdict != Continue {
			return err
		}
	}
	if asks != nil {
		b.end(NeedApproval, asks.at)
	}
	return nil
}

// settleRefused closes the row of a call that is refused before it started.
func (b *batch) settleRefused(ctx context.Context, it *item) error {
	if it.row != core.ChangePlanned {
		return nil
	}
	state := core.ChangeRefused
	if it.Plan.Sandbox && it.Key.Epoch != b.fence.Epoch {
		state = core.ChangeUnknown // the copy that planned the command may have sent it
	}
	return b.settle(ctx, it, state)
}

// stop ends the schedule at the first call of a group that has no result.
func (b *batch) stop(group []*item) {
	for _, it := range group {
		if it.result == nil {
			b.end(Stopped, it.at)
			return
		}
	}
}

// interrupted says what a call means that ended because the context did: a stop when the run was asked to stop, and
// otherwise the error. The change row of the call stays as planned, because nobody knows yet what became of it.
func (b *batch) interrupted(err error, at int) error {
	if b.stopped() {
		b.end(Stopped, at)
		return nil
	}
	return err
}

// reads runs reading calls, a bounded number at the same time (RC19). A call that has to wait for a place starts only
// when the run was not stopped in the meantime. Each call is asked for at its own start (Deps.Start); after an error none starts
// any more, and those that run go to their end first.
func (b *batch) reads(ctx context.Context, calls []*item) error {
	done := b.d.RT.NewQueue(len(calls))
	next, running := 0, 0
	var refused error
	for next < len(calls) || running > 0 {
		for refused == nil && b.verdict == Continue && next < len(calls) && running < b.limits.ParallelReads {
			it := calls[next]
			var begins bool
			if begins, refused = b.starts(ctx, it); !begins {
				break
			}
			b.d.RT.Go("toolcall/read", func() {
				b.read(ctx, it)
				done.Put(it)
			})
			next++
			running++
		}
		if running == 0 {
			break // stopped, or no call may start
		}
		done.Take(-1)
		running--
		if refused == nil && b.verdict == Continue && next < len(calls) && b.stopped() {
			b.end(Stopped, calls[next].at)
		}
	}
	if err := ctx.Err(); err != nil {
		for _, it := range calls {
			if it.result == nil {
				return b.interrupted(err, it.at)
			}
		}
	}
	return refused
}

// script runs a call whose questions are tool calls of their own. It runs on the task that called Run, because the host
// writes for each of those calls (Deps.Script). After a stop the call has no result.
func (b *batch) script(ctx context.Context, calls []*item) error {
	it := calls[0]
	if begins, err := b.starts(ctx, it); !begins {
		return err
	}
	if b.d.Script == nil {
		it.result = internalError(it.Plan.Tool, errors.New("toolcall: the run has no script runner"))
		return nil
	}
	r, err := b.d.Script(ctx, it.Planned)
	switch {
	case b.stopped():
		b.end(Stopped, it.at)
	case ctx.Err() != nil:
		return b.interrupted(ctx.Err(), it.at)
	case err != nil:
		return err
	default:
		b.accept(it, r)
	}
	return nil
}
