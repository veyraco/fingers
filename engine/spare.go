package engine

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// SpareSandbox is a SandboxSession whose sandboxes may stand on a machine that the host may take back
// (port.SandboxRef.Spare, FG38, FG39). A session
// that is none has no such sandboxes. OnSpare is called on the task of the run; Leave and Rest run in a task of their
// own, which the run waits for as for a tool (actor.aside). Their context ends when the run is stopped or lost, or
// no longer waits.
type SpareSandbox interface {
	// Gives reports whether the sessions can be given such machines at all. It asks nobody.
	Gives() bool
	// OnSpare reports whether the run has, or may have, an open sandbox on such a machine. It asks nobody.
	OnSpare(r Run) bool
	// Abandon is called when the code that runs in a sandbox on such a machine asked for an act outside, which cannot wait
	// for the command to end: the sandbox is given back without a save, and what was lost is run again on a machine that
	// stays. It does not wait.
	Abandon(r Run)
	// Leave is called before an act outside of the platform, before its change row is written. When it returns true,
	// the run has no sandbox on such a machine and will get none. It saves all files, waits until they are stored and
	// gives the sandbox back; when the files cannot be stored it gives the sandbox back all the same and opens one on a
	// machine that stays, from the last saved files, before it returns. After false the act must not happen.
	Leave(ctx context.Context, r Run) (left bool, err error)
	// Rest is called when the run is about to wait for a person: a sandbox on such a machine is saved and given back
	// at once, without the hold time. It does not keep the run from getting another one.
	Rest(ctx context.Context, r Run)
	// Lost is how long, in all, calls of the run have waited because a machine was lost. It only grows. The time limit
	// of a call does not count it. It asks nobody.
	Lost(r Run) time.Duration
}

// actsOutside reports whether a change row is that of an act outside of the platform. A command of the sandbox is none:
// what it sends out is stopped on the way.
func actsOutside(row runstate.ChangeRow) bool { return !row.Sandbox && row.Scope == core.ScopeOutside }

// MayStartAgain reports to the sandbox session whether everything that the run does in a sandbox since its last save can
// be done a second time without an effect outside, and whether nobody is waiting for it: the order is not one that a person
// waits for, neither this attempt nor an earlier one has a row of an act outside, and the run has not had to leave such a
// machine before. Only then may its sandbox stand on a machine that the host may take back.
func (a *actor) MayStartAgain() bool {
	p := a.rc.Priority
	return (p == core.PriorityOrdered || p == core.PriorityBackground) && !a.acted.Load() && !a.spareUsed.Load()
}

// MayHaveSandbox reports to the sandbox session whether an older holder of the run may have left a sandbox open. Any
// older holder may have: a sandbox that a tool only read in has no row that would tell.
func (a *actor) MayHaveSandbox() bool { return a.takenUp }

// outside is toolcall.Deps.Outside: before an act outside has its row, the run leaves a machine that the host may take
// back. The act is remembered first, so that no sandbox that is opened from here on stands on such a machine.
func (a *actor) outside() func(context.Context) (string, error) {
	a.acted.Store(true)
	spare, ok := a.e.h.Sandbox.(SpareSandbox)
	if !ok || !spare.Gives() {
		return nil
	}
	on := spare.OnSpare(a)
	if !on && a.spareUsed.Load() {
		return nil
	}
	return func(ctx context.Context) (string, error) {
		// spare_used is written before the change row, also for a run that has no such sandbox now.
		if !on {
			return "", a.noteUsed(ctx)
		}
		var left bool
		ended, failed := a.aside(a.e.d.RT.NewQueue(1), nil, func(ctx context.Context) (err error) {
			left, err = spare.Leave(ctx, a)
			return err
		})
		if !ended {
			return "", a.halt.err() // the wait was given up: no row, and nothing acts
		}
		if failed != nil {
			a.loop.noRoom(failed)
			return "", failed
		}
		if left {
			return "", a.noteUsed(ctx)
		}
		return texts.Get("engine/tool_service_failed.txt"), nil
	}
}

// scriptOutside is outside for a call of the code of a running command. That call cannot wait for the run to leave, which
// waits for the command: on a machine that may be taken back it gets no change row and is refused, and the sandbox is given
// back under the command.
func (a *actor) scriptOutside() func(context.Context) (string, error) {
	a.acted.Store(true)
	spare, ok := a.e.h.Sandbox.(SpareSandbox)
	if !ok || !spare.Gives() || !spare.OnSpare(a) {
		return a.outside()
	}
	return func(context.Context) (string, error) {
		spare.Abandon(a)
		return texts.Get("engine/tool_service_failed.txt"), nil
	}
}

// lossAllowed is the most that the time limit of one call leaves out for a lost machine: the wait for its answer and the
// repeat (engine/sandbox/repeat.go).
const lossAllowed = 7 * time.Minute

// lossTime is SpareSandbox.Lost of the run.
func (a *actor) lossTime() time.Duration {
	spare, ok := a.e.h.Sandbox.(SpareSandbox)
	if !ok || !spare.Gives() {
		return 0
	}
	return spare.Lost(a)
}

// rest is called when a person is about to be waited for: no hold time on a machine that may be taken back. The wait for
// it ends also when come reports true.
func (a *actor) rest(come func() bool) {
	spare, ok := a.e.h.Sandbox.(SpareSandbox)
	if !ok || !spare.OnSpare(a) {
		return
	}
	// The only error is a panic of the session, which aside has noted: the sandbox then stays for its hold time.
	_, _ = a.aside(a.bell, come, func(ctx context.Context) error {
		spare.Rest(ctx, a)
		return nil
	})
}

// aside runs do in a task of its own and waits for it as for a tool: until it has ended, until the stop grace after a
// stop, until a loss, or until come, which may be nil, reports true. ended reports whether do has ended, and only then
// is failed what do returned, or its panic. A do that was given up goes on, with a context that has ended. Whatever
// can end the wait rings wake.
func (a *actor) aside(
	wake core.Queue, come func() bool, do func(context.Context) error,
) (ended bool, failed error) {
	rt := a.e.d.RT
	ctx, cancel := context.WithCancel(a.halt.work)
	defer cancel()
	var done, over atomic.Bool
	var result error
	giveUp := func() {
		over.Store(true)
		wake.Put(nil)
	}
	defer a.halt.on(func(why halted) {
		if why == byStop {
			rt.After(a.e.c.StopGrace, giveUp)
			return
		}
		giveUp()
	})()
	rt.Go("engine/spare", func() {
		result = guarded(func() error { return do(ctx) })
		a.e.caught(result)
		done.Store(true)
		wake.Put(nil)
	})
	for !done.Load() {
		if over.Load() || come != nil && come() {
			return false, nil
		}
		wake.Take(-1)
	}
	return true, result
}
