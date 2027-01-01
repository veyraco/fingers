package sandbox

import (
	"context"
	"errors"

	"github.com/veyraco/fingers/port"
)

// A broker says with port.ToolResult.Leaving that a sandbox is about to go: its machine is to be removed, and it still
// works for now. The run moves to another one between two steps, so that no command is cut off and none runs twice.
// Invariants:
//
//   - while a step runs, its calls work in the sandbox as before, also those that are sent after the broker said so;
//   - at the end of the step the sandbox is given back without the hold time, and only behind a save of all files that
//     succeeded; no time counts as lost, and the next command opens a sandbox from those files;
//   - when the save fails, nothing is given back: the changed files are saved as at the end of any step, the sandbox is
//     kept and held as any other, and the end of the next step tries again. A sandbox that goes all the same is a lost one,
//     with everything that follows from that;
//   - a sandbox of which nothing was said is held as it always is.

// heard notes what an answer says about the sandbox that gave it, counted by opened, and takes the mark out of the
// result: nothing behind the sessions reads it. The caller holds the lock.
func (b *box) heard(result *port.ToolResult, opened uint64) {
	if result.Leaving && opened == b.opened {
		b.leaving = opened
	}
	result.Leaving = false
}

// isLeaving reports whether the sandbox that the run has is about to go. The caller holds the lock.
func (b *box) isLeaving() bool { return b.bound && b.leaving == b.opened }

// stepEnded is told that the results of a step are in the journal, and reports whether the sandbox is to be given back now.
func (b *box) stepEnded() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.due = b.isLeaving()
	return b.due
}

// moveLater gives a leaving sandbox back in a task of its own. As in saveLater, the turn is taken here when nobody has it,
// so that no command can start in this sandbox before.
func (b *box) moveLater() {
	work := b.during()
	first := b.tryTurn()
	b.s.spawn("sandbox/leaving", func() {
		if !first && b.turn(work) != nil {
			return
		}
		defer b.pass()
		b.moveOff(work)
	})
}

// moveOff saves all files of a sandbox that is due and gives it back. It tries once for a step: a command of the next
// step that still runs, or a save that fails, leaves the sandbox where it is. The caller has the turn.
func (b *box) moveOff(ctx context.Context) {
	b.mu.Lock()
	// Nothing is stored of half a repeat, and a sandbox that the engine gave up is only released.
	now := b.due && b.isLeaving() && b.running == 0 && !b.toRepeat && !b.selfGone
	b.due = false
	if now {
		b.stopTimer()
	}
	b.mu.Unlock()
	if !now {
		return
	}
	defer func() {
		b.mu.Lock()
		b.startTimer()
		b.mu.Unlock()
	}()
	safe, gone := b.save(ctx, true, true)
	switch {
	case gone: // it went before the files were stored: a loss like any other
		b.note(ctx, b.lose())
		return
	case !safe: // the sandbox stays; its changed files are saved as at the end of any step
		b.save(ctx, false, false)
		return
	case b.ours() != nil:
		return
	}
	switch seconds, err := b.giveBack(ctx, releaseTries); {
	case err == nil:
		b.note(ctx, seconds)
		b.s.count(func(c *Stats) { c.Left++ })
	case errors.Is(err, port.ErrSandboxGone):
		b.note(ctx, b.lose())
	}
}
