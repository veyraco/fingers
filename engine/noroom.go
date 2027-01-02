package engine

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// This file is what the engine does for a sandbox call beside running it: it takes the wait for room for a sandbox out of
// the run's clock, parks a run for which there is no room, and says how long one command may take.

// NoteNoRoomForSandbox is the note of the park entry of a run for whose sandbox there was no room (port.ErrNoCapacity).
// The park has the reason core.ParkServiceDown, which is used for other services too: the note tells its parks from
// theirs.
const NoteNoRoomForSandbox = "there is no room for the sandbox of the run"

// roomAllowed is the most that the time limit of one call leaves out for a wait for room: the 5 minutes of the wait and
// the ask that began before their end (engine/sandbox/noroom.go).
const roomAllowed = 6 * time.Minute

// The numbers of MaxCallTime.
const (
	callReserve = time.Minute      // the most that is kept back of the time left, so that the run can still answer
	callShare   = 10               // and never more than one part in this of the limit
	callLeast   = 10 * time.Second // no command is given less
)

// RoomSandbox is a SandboxSession that waits for room for a sandbox when its broker has none (FG38, port.ErrNoCapacity).
// When it gives up, Exec returns an error that holds port.ErrNoCapacity, and the engine parks the run; no call of that
// batch that has no result is written off.
type RoomSandbox interface {
	SandboxSession
	// Waited is how long, in all, the run has waited for room. It only grows. The time limit of a call does not count it.
	// It asks nobody.
	Waited(r Run) time.Duration
}

// SandboxRun is a Run that tells a session what it needs to send a command and to wait for room (FG38, FG41). The engine's
// runs are.
type SandboxRun interface {
	Run
	// NoteNoRoom takes a time that the run waited for room out of every limit of time, and notes it in the run store. It
	// also says that no sandbox of the run stands on a machine that may be taken back from here on.
	NoteNoRoom(ctx context.Context, waited time.Duration) error
	// MaxCallTime is port.ToolPlan.MaxTime of a command that is sent now.
	MaxCallTime() time.Duration
}

var _ SandboxRun = (*actor)(nil)

// NoteNoRoom implements SandboxRun.
func (a *actor) NoteNoRoom(ctx context.Context, waited time.Duration) error {
	waited = max(waited, 0)
	defer a.takeNoting()()
	// The time counts for this copy also when the note fails; the next note carries it.
	a.ranLost.Add(int64(waited))
	a.lost.Add(int64(waited))
	note := runstate.SpareRecord{
		Repeating: a.repeating.Load(), FaultSeconds: int64(time.Duration(a.ranLost.Load()) / time.Second),
	}
	return a.noteSpare(ctx, note)
}

// MaxCallTime implements SandboxRun. It is the time left of the limit that ends first, less a reserve.
func (a *actor) MaxCallTime() time.Duration {
	left, most := time.Duration(math.MaxInt64), time.Duration(0)
	for _, t := range a.times() {
		if rest := max(t.most-t.used, 0); t.most > 0 && rest < left {
			left, most = rest, t.most
		}
	}
	if most == 0 {
		return 0
	}
	return max(left-min(callReserve, most/callShare), callLeast)
}

// roomTime is RoomSandbox.Waited of the run.
func (a *actor) roomTime() time.Duration {
	if s, ok := a.e.h.Sandbox.(RoomSandbox); ok {
		return s.Waited(a)
	}
	return 0
}

// roomDue returns when a run for which there was no room gets a place again: as for a service that is away.
func (a *actor) roomDue() time.Time { return a.dueAfter(NoteNoRoomForSandbox) }

// noRoom looks at the error of a sandbox call or of an act before one. When it says that there is no room, the run parks:
// the calls of the batch are cut off, and those without a result stay as they are, for whoever takes the run up again.
func (l *loop) noRoom(err error) {
	if _, ok := errors.AsType[port.ErrNoCapacity](err); !ok {
		return
	}
	b := l.running.Load()
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.fault == nil {
		b.fault = &ending{park: core.ParkServiceDown, note: NoteNoRoomForSandbox}
	}
	b.mu.Unlock()
	b.cancel()
}
