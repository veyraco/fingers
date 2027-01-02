package toolcall

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// send runs a planned call under its key.
func (b *batch) send(ctx context.Context, it *item) (port.ToolResult, error) {
	if it.Plan.Sandbox {
		if b.d.SandboxExec == nil {
			return port.ToolResult{}, errors.New("toolcall: the run has no sandbox")
		}
		return b.d.SandboxExec(ctx, it.Plan, it.Key)
	}
	return b.d.Tools.Execute(ctx, b.rc, it.Plan, it.Key)
}

// accept makes the answer of a tool the result of a call. A result without a label counts as content from outside. The
// body is cut to the limit of the tool, and to the size of a journal entry when that is smaller or the tool has none. What
// runs in a sandbox cannot make the run wait for an order (port.ToolResult.WaitFor).
func (b *batch) accept(it *item, r port.ToolResult) {
	if r.Label != port.LabelInside {
		r.Label = port.LabelOutsideContent
	}
	if it.Plan.Sandbox {
		r.WaitFor = core.OrderID{}
	}
	cut(&r, it.Plan.MaxBytes)
	cut(&r, journal.MaxEntryBytes)
	it.result = &r
}

// read runs one reading call. It leaves the call without a result only when the context has ended.
func (b *batch) read(ctx context.Context, it *item) {
	r, err := b.send(ctx, it)
	switch {
	case err == nil && r.Status.Answered():
		b.accept(it, r)
	case err == nil:
		it.result = serviceFailed(it.Plan.Tool, fmt.Errorf("toolcall: a reading call ended with status %d", r.Status))
	case ctx.Err() == nil:
		it.result = serviceFailed(it.Plan.Tool, err)
	}
}

// change runs one changing call and settles its row. The call is sent once: when its answer is lost, the owner is asked
// what became of the key (FG59).
//
// Nobody can be asked about a command of the sandbox, no owner and no person. So the run does not wait: the row says that the
// change is unknown, and the model is told that the command may have run, unless making the call again does no harm.
func (b *batch) change(ctx context.Context, calls []*item) error {
	it := calls[0]
	if it.earlier != nil {
		done, err := b.reuse(ctx, it)
		if done || err != nil {
			return err
		}
		free, err := b.held(ctx, calls)
		if err != nil || b.verdict != Continue {
			return err
		}
		if free == 0 {
			b.end(NeedApproval, it.at)
			return nil
		}
		if need := b.outside(calls); need != nil {
			if rest, err := b.first(ctx, calls, need); err != nil || len(rest) != len(calls) {
				return err
			}
		}
		if err := b.fenced(b.writeRows(ctx, calls), it.at); err != nil || b.verdict != Continue || it.result != nil {
			return err
		}
		if b.stopped() {
			b.end(Stopped, it.at)
			return nil
		}
	}
	switch {
	case it.row == core.ChangeUnknown && it.Plan.Sandbox:
		if it.Plan.Effect != core.EffectRepeatable {
			it.result = noAnswerInSandbox(nil)
			return nil
		}
	case it.row == core.ChangeUnknown:
		b.end(UnknownChange, it.at)
		return nil
	case it.row == core.ChangeRefused:
		it.result = internalError(it.Plan.Tool, errors.New("toolcall: the key of the call is closed"))
		return nil
	}
	if wrote, err := b.carry(ctx, it); wrote {
		if err := b.fenced(err, it.at); err != nil || b.verdict != Continue {
			return err
		}
		if b.stopped() {
			b.end(Stopped, it.at)
			return nil
		}
	}
	if begins, err := b.starts(ctx, it); !begins {
		return err // the row stays planned: the call was never sent
	}
	b.d.RT.Point("toolcall/start")
	r, err := b.send(ctx, it)
	b.d.RT.Point("toolcall/ended")
	state := core.ChangeUnknown
	switch {
	case err == nil && r.Status.Answered():
		b.accept(it, r)
		state = core.ChangeDone
	case err == nil && (r.Status == port.ToolDigestMismatch || r.Status == port.ToolKeyClosed):
		it.result = internalError(it.Plan.Tool, fmt.Errorf("toolcall: the owner refused the key with status %d", r.Status))
		state = core.ChangeRefused
	case err == nil && r.Status == port.ToolUnknown:
		err = errors.New("toolcall: an outside system gave no answer")
	case ctx.Err() != nil:
		return b.interrupted(ctx.Err(), it.at)
	default:
		if err == nil {
			err = fmt.Errorf("toolcall: a changing call ended with status %d", r.Status)
		}
		if it.Plan.Sandbox {
			break // no owner knows the key
		}
		outcome, closeErr := b.closeKey(ctx, b.rc, it.Plan.Tool, it.Key)
		if closeErr != nil {
			return b.interrupted(closeErr, it.at)
		}
		switch outcome.State {
		case port.CloseDone:
			b.accept(it, outcome.Result)
			state = core.ChangeDone
		case port.CloseRefused:
			it.result = serviceFailed(it.Plan.Tool, err)
			state = core.ChangeRefused
		}
	}
	switch {
	case state != core.ChangeUnknown:
	case it.Plan.Effect == core.EffectRepeatable:
		it.result = serviceFailed(it.Plan.Tool, err) // making the change again is no harm
	case it.Plan.Sandbox:
		it.result = noAnswerInSandbox(err)
	}
	if it.Plan.Sandbox && it.row == core.ChangeDone {
		return nil // it was sent for its result only, and the row says already that the command ran
	}
	if err := b.settle(ctx, it, state); err != nil || b.verdict != Continue {
		return err
	}
	if it.result == nil {
		b.end(UnknownChange, it.at)
	}
	return nil
}

// closeTries is how often the owner is asked what became of a key before the change counts as unknown. The waits between
// are one and two seconds.
const closeTries = 3

// closeKey asks the owner of a tool what became of a key and closes it. No answer counts as "unknown". The error is that
// of the context.
func (b *batch) closeKey(ctx context.Context, rc port.RunContext, tool string, key core.ToolKey) (port.CloseOutcome, error) {
	for try := 1; ; try++ {
		outcome, err := b.d.Tools.CloseKey(ctx, rc, tool, key)
		if err == nil {
			if outcome.State == port.CloseDone && !outcome.Done() {
				outcome = port.CloseOutcome{State: port.CloseUnknown}
			}
			return outcome, nil
		}
		if err := ctx.Err(); err != nil {
			return port.CloseOutcome{}, err
		}
		if try == closeTries || b.stopped() {
			return port.CloseOutcome{State: port.CloseUnknown}, nil
		}
		b.d.RT.Sleep(time.Duration(try) * time.Second)
	}
}

// settle writes the end state of a changing call. It is written even when the context has ended, because the change was
// made and the row has to say so. When another epoch holds the shard, the verdict is Fenced.
func (b *batch) settle(ctx context.Context, it *item, state core.ChangeState) error {
	ref := ""
	if state == core.ChangeDone && it.Plan.Scope == core.ScopeOutside {
		ref = StoredResult(*it.result)
	}
	err := b.d.State.SettleChange(context.WithoutCancel(ctx), b.fence, b.rc.Org, it.Key, state, ref)
	if err == nil {
		it.row = state
	}
	return b.fenced(err, it.at)
}
