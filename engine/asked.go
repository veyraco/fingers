package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

// askRights asks the host whether the run may still act and waits for as long as the host takes (Access.StillAllowed, RC93).
// What waits for the answer starts only after it. The wait ends with a stop, with a lost lease and when the shard goes to
// another copy, as every shard of a program that ends does; err says which, and the answer then counts for nothing. Time has
// passed, so the lease is proved again before anything goes on (FG29).
func (a *actor) askRights() (ok bool, why string, err error) {
	ctx, cancel := context.WithCancel(a.halt.work)
	defer cancel()
	var left atomic.Bool
	off := a.lookOn(func() {
		left.Store(true)
		cancel()
	})
	ok, why = a.e.d.Access.StillAllowed(ctx, a.rc)
	off()
	if left.Load() && a.halt.err() == nil {
		return false, "", ErrLost
	}
	return ok, why, a.proved()
}

// lookOn looks every leaseLook, while a task of the run waits for the host, whether the copy still holds the shard and keeps
// it. A copy whose lease is lost halts the run (holds), and gone is called for a shard that goes to another copy. No word of
// either may come otherwise, because the task that would look is the one that waits. off ends the looking.
func (a *actor) lookOn(gone func()) (off func()) {
	var mu sync.Mutex
	var cancel func() bool
	over := false
	var look func()
	arm := func() {
		mu.Lock()
		defer mu.Unlock()
		if !over {
			cancel = a.e.d.RT.After(leaseLook, look)
		}
	}
	look = func() {
		switch {
		case a.holds() != nil: // the run is halted, which ends the context of the question
		case a.e.leaves(a.shard):
			gone()
		default:
			arm()
		}
	}
	arm()
	return func() {
		mu.Lock()
		defer mu.Unlock()
		over = true
		cancel()
	}
}

// endOfTurn has the sandbox save the files of a turn, after the answer of a question about the rights that is open then: no
// save leaves in front of it. A no does not park the run here but at its next step; the files are the run's own and are saved
// then too. After a stop nothing is saved here: the sandbox is given back next, and that saves.
func (a *actor) endOfTurn(ctx context.Context) error {
	if _, none := a.e.h.Sandbox.(noSandbox); none {
		return nil
	}
	if _, _, err := a.askRights(); errors.Is(err, ErrStopped) {
		return nil
	} else if err != nil {
		return err
	}
	return a.e.h.Sandbox.EndOfTurn(ctx, a)
}
