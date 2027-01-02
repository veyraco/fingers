package sandbox

import (
	"context"
	"errors"
	"time"

	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/port"
)

// This file is the wait for room for a sandbox (port.ErrNoCapacity, FG38). The broker answers once; the box asks again by
// itself, for roomFor from the first refusal, and then hands the refusal to the engine, which parks the run. The wait does
// not count against the run's clock. It ends at once when the run is stopped or lost, and a copy that lost the run asks for
// no sandbox any more.

const (
	roomFor   = 5 * time.Minute  // how long the broker is asked again, from the first refusal
	roomPause = 10 * time.Second // the wait before the next ask when the broker does not say; a guess
	roomLeast = time.Second      // and the shortest one, whatever it says; a guess
)

var _ engine.RoomSandbox = (*Sessions)(nil)

// Waited implements engine.RoomSandbox.
func (s *Sessions) Waited(r engine.Run) time.Duration {
	b := s.known(r)
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.waitedNow()
}

// waitedNow is Waited. The caller holds the lock.
func (b *box) waitedNow() time.Duration {
	if !b.waiting {
		return b.waited
	}
	return b.waited + b.s.d.RT.Steady() - b.waitFrom
}

func noRoom(err error) bool {
	_, ok := errors.AsType[port.ErrNoCapacity](err)
	return ok
}

// waitForRoom calls ask, which may bind a sandbox, again for as long as the broker has no room. The time counts from when
// the first refused ask began until the ask that is not refused has its answer. The caller has the turn.
func (b *box) waitForRoom(ctx, work context.Context, ask func() error) (result error) {
	rt := b.s.d.RT
	defer func() {
		// The 5 minutes count for a refusal that the engine is given. A wait that ends otherwise leaves none for a later one.
		if !noRoom(result) {
			b.mu.Lock()
			b.refused = false
			b.mu.Unlock()
		}
	}()
	for {
		began := rt.Steady()
		err := ask()
		full, refused := errors.AsType[port.ErrNoCapacity](err)
		if !refused {
			b.endWait(ctx)
			return err
		}
		b.mu.Lock()
		now := rt.Steady()
		if !b.refused {
			b.refused, b.refusedAt = true, now
		}
		if !b.waiting {
			b.waiting, b.waitFrom = true, began
		}
		until := b.refusedAt + roomFor
		b.mu.Unlock()
		// What was waited so far is noted now, so that a copy that takes the run over does not charge it.
		b.charge(ctx)
		pause := full.RetryAfter
		if pause <= 0 {
			pause = roomPause
		}
		var halted error
		if now < until {
			halted = b.pauseForRoom(ctx, work, min(max(pause, roomLeast), until-now))
		}
		cut := cutBy(ctx, work, halted)
		if now < until && cut == nil && work.Err() == nil {
			continue
		}
		if errors.Is(cut, port.ErrLost) { // the run is written no more
			b.mu.Lock()
			b.waited, b.waiting = b.waitedNow(), false
			b.mu.Unlock()
			return cut
		}
		b.endWait(ctx)
		if cut != nil {
			return cut
		}
		return err
	}
}

// cutBy returns why a wait for room must end before its time: the cause of a halt or of the end of the call, or the loss
// that ended the work of the box. It is nil for work that ended for another reason, and for none of these.
func cutBy(ctx, work context.Context, halted error) error {
	switch {
	case halted != nil:
		return halted
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case errors.Is(context.Cause(work), port.ErrLost):
		return port.ErrLost
	}
	return nil
}

// pauseForRoom waits for d, or until the call or the work of the box has ended. A stop and a loss end it at once, and it
// returns their cause.
func (b *box) pauseForRoom(ctx, work context.Context, d time.Duration) error {
	rt := b.s.d.RT
	woken := rt.NewQueue(2) // a stop, and a loss that follows it
	b.mu.Lock()
	halts := b.halts
	b.mu.Unlock()
	if halts != nil {
		defer halts.OnHalt(func(cause error) { woken.Put(cause) })()
	}
	for until := rt.Steady() + d; ctx.Err() == nil && work.Err() == nil && rt.Steady() < until; {
		if v, ok := woken.Take(min(until-rt.Steady(), look)); ok {
			cause, _ := v.(error)
			return cause
		}
	}
	return nil
}

// endWait closes a wait for room, if one is open.
func (b *box) endWait(ctx context.Context) {
	b.mu.Lock()
	open := b.waiting
	b.waited, b.waiting = b.waitedNow(), false
	b.mu.Unlock()
	if open {
		b.charge(ctx)
	}
}

// charge gives the run what was waited and not given yet. A run that is lost is written no more: its next holder was
// given what was noted before. The time is also no part of what a lost machine took.
func (b *box) charge(ctx context.Context) {
	if errors.Is(context.Cause(ctx), port.ErrLost) {
		return
	}
	b.mu.Lock()
	run, now := b.room, b.s.d.RT.Steady()
	waited := b.waitedNow() - b.charged
	b.charged += waited
	if b.lostAt != 0 {
		b.lostAt = min(b.lostAt+waited, now)
	}
	b.mu.Unlock()
	if run == nil || waited <= 0 {
		return
	}
	// A note that fails does not end the wait: the engine counts the time, and the next note carries it.
	_ = run.NoteNoRoom(context.WithoutCancel(ctx), waited)
}
