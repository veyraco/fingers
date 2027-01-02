package sandbox

import (
	"context"
	"errors"
	"time"

	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/port"
)

// A sandbox may stand on a machine that the host may take back (port.SandboxRef.Spare). A run is on such a machine only
// while everything since its last save can be done again without an effect outside. So before an act outside it leaves
// (Leave), and while a person is waited for it gives the sandbox back at once (Rest). Invariants:
//
//   - after Leave returned true, the run has no sandbox on such a machine and this copy never asks for one again;
//   - Leave returns true only when the broker has released the sandbox or says that it is gone;
//   - when the files were stored, the act follows a save and a release; when they could not be stored, it follows a
//     release and a binding on a machine that stays, from the newest stored files, and the model is told of the loss.

const (
	leaveFor   = time.Minute // the longest that the tries to store the files before an act may take, together
	leaveSaves = 3           // how often storing the files is tried
)

var _ engine.SpareSandbox = (*Sessions)(nil)

// gives reports whether the broker may hand out such machines at all. A broker that does not say so is never told that a
// run may start again, so it has none to leave and nobody has to ask it.
func (s *Sessions) gives() bool {
	broker, ok := s.d.Broker.(port.SpareSandboxBroker)
	return ok && broker.MayGiveSpare()
}

// maybeSpare is what a run can say about its sandbox: whether it may be given one on a machine that the host may take back,
// and whether an older holder of the run may have left a sandbox open with work in it. A run that says neither has none of
// an older holder and is given a machine that stays.
type maybeSpare interface {
	MayStartAgain() bool
	MayHaveSandbox() bool
}

// Gives implements engine.SpareSandbox.
func (s *Sessions) Gives() bool { return s.gives() }

// OnSpare implements engine.SpareSandbox. A run whose older holder may have left a sandbox, and of which the broker was not
// asked yet, may be on such a machine.
func (s *Sessions) OnSpare(r engine.Run) bool {
	b := s.known(r)
	if b == nil {
		return s.gives() && mayHaveSandbox(r)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.onSpare()
}

func mayHaveSandbox(r engine.Run) bool {
	m, ok := r.(maybeSpare)
	return ok && m.MayHaveSandbox()
}

// onSpare is OnSpare for a box. The caller holds the lock.
func (b *box) onSpare() bool {
	if !b.asked {
		return b.older
	}
	return b.maybe && b.s.gives() || b.bound && b.ref.Spare
}

// Leave implements engine.SpareSandbox.
func (s *Sessions) Leave(ctx context.Context, r engine.Run) (bool, error) {
	b, err := s.box(r)
	if err != nil {
		return false, err
	}
	b.mu.Lock()
	b.steady = true // whatever happens now, the next sandbox of the run is one that stays
	b.mu.Unlock()
	work := b.during()
	if err := b.turn(ctx); err != nil {
		return false, err
	}
	defer b.pass()
	b.mu.Lock()
	b.stopTimer()
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.startTimer()
		b.mu.Unlock()
	}()
	left, err := b.leaveSpare(ctx, work)
	if ended := ctx.Err(); ended != nil {
		return false, ended
	}
	return left, err
}

// leaveSpare is Leave with the turn. It returns false, and no error, when the broker does not let the run leave.
func (b *box) leaveSpare(ctx, work context.Context) (bool, error) {
	if err := b.persist(ctx, work, func() error { return b.find(work) }); err != nil {
		return false, nil
	}
	b.mu.Lock()
	maybe := b.maybe && !b.bound
	b.mu.Unlock()
	if maybe { // the broker was asked for a sandbox and may have opened one: a binding says which
		if err := b.ready(ctx, work); noRoom(err) {
			return false, err
		} else if err != nil {
			return false, nil
		}
	}
	for {
		b.mu.Lock()
		running := b.running
		b.mu.Unlock()
		if running == 0 {
			break
		}
		b.s.d.RT.Sleep(look)
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	b.mu.Lock()
	spare := b.bound && b.ref.Spare
	b.mu.Unlock()
	if !spare {
		return true, nil
	}
	stored := b.store(ctx, work)
	if err := ctx.Err(); err != nil && !stored {
		return false, err // nobody waits any more: the sandbox is not given back with its files unsaved
	}
	released, err := b.abandon(ctx, work)
	if err != nil || !released {
		return false, err
	}
	if stored {
		return true, nil
	}
	b.mu.Lock()
	b.news = true // files since the last stored ones are lost, until a repeat makes them again
	b.owe()
	b.timeLost()
	b.mu.Unlock()
	if err := b.ready(ctx, work); noRoom(err) {
		return false, err
	} else if err != nil {
		return false, nil
	}
	return true, nil
}

// store saves all files, leaveSaves times at most and within leaveFor, and reports whether they are stored. No further try
// begins once ctx, that of the wait for it, has ended. The caller has the turn.
func (b *box) store(ctx, work context.Context) bool {
	rt := b.s.d.RT
	b.mu.Lock()
	ref, at, given := b.ref, b.position, b.selfGone
	b.mu.Unlock()
	if given { // given up and not released yet: it is only released
		return false
	}
	until := rt.Steady() + leaveFor
	for try := 0; try < leaveSaves && ctx.Err() == nil && work.Err() == nil && rt.Steady() < until; try++ {
		if try > 0 {
			rt.Sleep(pause(try - 1))
		}
		var name string
		err := bounded(rt, work, max(until-rt.Steady(), 0), func(ctx context.Context) (err error) {
			name, err = b.s.d.Broker.Save(ctx, ref, true, at)
			return err
		})
		if err == nil {
			b.mu.Lock()
			b.meter.last, b.dirty = rt.Steady(), false
			b.keptUpTo(at)
			if name != "" {
				b.checkpoint = name
			}
			b.mu.Unlock()
			b.s.count(func(c *Stats) { c.Saves++ })
			return true
		}
		b.s.count(func(c *Stats) { c.FailedSaves++ })
		if errors.Is(err, port.ErrSandboxGone) {
			break
		}
	}
	return false
}

// abandon gives the sandbox back, saved or not, and notes its seconds. It reports false when the broker did not confirm
// that the sandbox is gone. The caller has the turn.
func (b *box) abandon(ctx, work context.Context) (bool, error) {
	if err := b.proved(ctx); err != nil {
		return false, err
	}
	seconds, err := b.giveBack(work, releaseTries)
	switch {
	case errors.Is(err, port.ErrSandboxGone):
		seconds = b.lose()
	case err != nil:
		return false, nil
	}
	b.mu.Lock()
	b.selfGone = true
	b.mu.Unlock()
	b.note(work, seconds)
	return true, nil
}

// Rest implements engine.SpareSandbox. When the files cannot be stored, the sandbox stays, and its hold time goes on.
func (s *Sessions) Rest(ctx context.Context, r engine.Run) {
	if !s.OnSpare(r) {
		return
	}
	b, err := s.box(r)
	if err != nil {
		return
	}
	work := b.during()
	if b.turn(ctx) != nil {
		return
	}
	defer b.pass()
	b.mu.Lock()
	b.stopTimer()
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.startTimer()
		b.mu.Unlock()
	}()
	if b.persist(ctx, work, func() error { return b.find(work) }) != nil {
		return
	}
	b.mu.Lock()
	rest, given := b.running == 0 && b.bound && b.ref.Spare, b.selfGone
	b.mu.Unlock()
	if rest && (given || b.store(ctx, work)) {
		_, _ = b.abandon(ctx, work) // a copy that lost the run leaves the sandbox to the next holder
	}
}
