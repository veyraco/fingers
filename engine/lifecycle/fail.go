package lifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// defaultAttempts is the number of attempts of an order whose job definition names none (FG16).
const defaultAttempts = 2

// Fail implements engine.Lifecycle: the attempt ends without being done. A limit and a stop end the order too. After an
// error the order may be queued for another attempt; see another.
//
// A parked run that a person stopped comes here without a place, and ends without one.
func (l *Lifecycle) Fail(ctx context.Context, r engine.Run, cause engine.Cause) (engine.Verdict, error) {
	if cause.Unread && cause.Kind == engine.CauseStop {
		// Nothing of the journal is read or written, not even to pack it. No row is known never to have been sent, so no
		// planned row is refused (settlePlanned).
		e := ending{outcome: core.OutcomeStopped, state: core.OrderNotFinished, unread: true}
		return l.end(ctx, r.Fence(), l.leave(ctx, r), e, r.Flags(), journal.Pos{}, 0)
	}
	entries, err := l.read(ctx, r)
	if isLost(err) {
		return engine.Lost, err
	}
	// A journal that cannot be read most likely takes no entry either. The write of the entry then says so in the words
	// that the engine knows, and the run parks.
	var unsent core.Epoch
	if err == nil {
		if closed, _, _, err := fate(entries); err == nil && closed != nil {
			return l.endAgain(ctx, r.Fence(), l.leave(ctx, r), closed, entries)
		}
		unsent, _ = parkedEpoch(entries) // an entry that cannot be read says nothing about what was sent
	}
	e := ending{outcome: core.OutcomeFailed, state: core.OrderNotFinished}
	if err == nil && !cause.Incomplete { // counted from a journal that was not read, or not whole, a number would be silently too small
		e.report = report(entries)
	}
	switch cause.Kind {
	case engine.CauseLimit:
		e.outcome, e.limit = core.OutcomeLimit, runstate.LimitKind(cause.Limit)
	case engine.CauseStop:
		e.outcome = core.OutcomeStopped
	default:
		again, err := l.another(ctx, r, cause.Err)
		if err != nil {
			return after(err), err
		}
		if again {
			e.state = core.OrderQueued
		}
	}
	if e.outcome == core.OutcomeFailed && cause.Err != nil {
		e.failure = Fingerprint(cause.Err) // kept with the order, for the attempts that follow
		e.what = failureOf(cause.Err)
	}
	return l.close(ctx, r, e, unsent)
}

// another decides whether the order gets another attempt by itself (FG16, FG33, W63). All of this must hold:
//
//   - the job definition allows one more attempt;
//   - the cause lies with the platform or a provider, and can be another one next time;
//   - no attempt of the order left a change behind that cannot be repeated and of which nobody knows whether it was made;
//   - no earlier attempt of the order ended with the same error (runstate.OrderRow.Failures).
//
// What cannot be found out counts against another attempt: a person can open the order again.
func (l *Lifecycle) another(ctx context.Context, r engine.Run, cause error) (bool, error) {
	f, rc := r.Fence(), r.Context()
	order, err := l.order(ctx, f, rc.Org, rc.Order)
	if err != nil {
		return false, err
	}
	if !attemptLeft(rc.Attempt, order.AttemptsAllowed) || !canPass(cause) {
		return false, nil
	}
	var changes []runstate.ChangeRow
	if err := l.write(ctx, f, func(ctx context.Context) (err error) {
		changes, err = l.d.State.ChangesOfOrder(ctx, rc.Org, rc.Order)
		return err
	}); err != nil {
		return false, err
	}
	if slices.ContainsFunc(changes, inDoubt) {
		return false, nil
	}
	return !slices.Contains(order.Failures, Fingerprint(cause)), nil
}

func attemptLeft(attempt uint16, allowed int16) bool {
	if allowed <= 0 {
		allowed = defaultAttempts
	}
	return int(attempt) < int(allowed)
}

// canPass reports whether an error may be gone in another attempt. A request that the provider refuses, a conversation that
// is too long, a proof check with a fault and one that stayed silent for a day come back. So do an account that is used up,
// a credential that the provider does not take and a model that it does not know, until a person has done something, and a
// step that was cut before it said a word: the next attempt would only be paid for the same end.
func canPass(cause error) bool {
	if cause == nil || errors.Is(cause, errFaultyCheck) || errors.Is(cause, errSilentCheck) {
		return false
	}
	switch {
	case is[port.ErrBadRequest](cause), is[port.ErrTooLong](cause), is[port.ErrCut](cause),
		is[port.ErrCapReached](cause), is[port.ErrAuthFailed](cause), is[port.ErrUnknownModel](cause):
		return false
	}
	broken, ok := errors.AsType[*dialect.StreamError](cause)
	return !ok || broken.Fault == dialect.FaultRetry
}

func is[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}

// inDoubt reports whether nobody can say that a change was made or not, and it must not be made twice. A row that is only
// planned counts: the attempt broke off, and its call may have been sent. A command of the sandbox does not: no person could
// find out either, and the next attempt begins with files that it looks at (FG16, FG33).
func inDoubt(c runstate.ChangeRow) bool {
	return !c.Sandbox && c.Effect == core.EffectNotRepeatable && (c.State == core.ChangeUnknown || c.State == core.ChangePlanned)
}

// Fingerprint names an error so that the same failure of two attempts has the same name (W63): a hash of the class of the
// error and of its message without its parameters, which are quoted texts and words with a digit. The error that ends an
// attempt comes from no tool, so it has no tool and no changed object that could be part of it.
func Fingerprint(err error) string {
	class := err
	for {
		var next error
		switch e := class.(type) {
		case interface{ Unwrap() error }:
			next = e.Unwrap()
		case interface{ Unwrap() []error }:
			if all := e.Unwrap(); len(all) > 0 {
				next = all[len(all)-1]
			}
		}
		if next == nil {
			break
		}
		class = next
	}
	var words []string
	for i, part := range strings.Split(err.Error(), `"`) {
		if i%2 == 1 {
			words = append(words, "?")
			continue
		}
		for _, word := range strings.Fields(part) {
			if strings.ContainsAny(word, "0123456789") {
				word = "?"
			}
			words = append(words, word)
		}
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%T\n%s", class, strings.Join(words, " ")))
	return hex.EncodeToString(sum[:])
}
