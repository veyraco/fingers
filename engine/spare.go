package engine

import (
	"context"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// SpareSandbox is a SandboxSession whose sandboxes may stand on a machine that the host may take back
// (port.SandboxRef.Spare, FG38, FG39). A session
// that is none has no such sandboxes. Both methods are called on the task of the run.
type SpareSandbox interface {
	// OnSpare reports whether the run has, or may have, an open sandbox on such a machine. It asks nobody.
	OnSpare(r Run) bool
	// Leave is called before an act outside of the platform, before its change row is written. When it returns true,
	// the run has no sandbox on such a machine and will get none. It saves all files, waits until they are stored and
	// gives the sandbox back; when the files cannot be stored it gives the sandbox back all the same and opens one on a
	// machine that stays, from the last saved files, before it returns. After false the act must not happen.
	Leave(ctx context.Context, r Run) (left bool, err error)
	// Rest is called when the run is about to wait for a person: a sandbox on such a machine is saved and given back
	// at once, without the hold time. It does not keep the run from getting another one.
	Rest(ctx context.Context, r Run)
}

// actsOutside reports whether a change row is that of an act outside of the platform. A command of the sandbox is none:
// what it sends out is stopped on the way.
func actsOutside(row runstate.ChangeRow) bool { return !row.Sandbox && row.Scope == core.ScopeOutside }

// MayStartAgain reports to the sandbox session whether everything that the run does in a sandbox since its last save can
// be done a second time without an effect outside, and whether nobody is waiting for it: the order is not one that a person
// waits for, and neither this attempt nor an earlier one has a row of an act outside. Only then may its sandbox stand on a
// machine that the host may take back.
func (a *actor) MayStartAgain() bool {
	p := a.rc.Priority
	return (p == core.PriorityOrdered || p == core.PriorityBackground) && !a.acted.Load()
}

// MayHaveSandbox reports to the sandbox session whether an older holder of the run may have left a sandbox open with work
// in it: it did, when it planned a command there.
func (a *actor) MayHaveSandbox() bool { return a.takenUp }

// outside is toolcall.Deps.Outside: before an act outside has its row, the run leaves a machine that the host may take
// back. The act is remembered first, so that no sandbox that is opened from here on stands on such a machine.
func (a *actor) outside() func(context.Context) (string, error) {
	a.acted.Store(true)
	spare, ok := a.e.h.Sandbox.(SpareSandbox)
	if !ok || !spare.OnSpare(a) {
		return nil
	}
	return func(ctx context.Context) (string, error) {
		left, err := spare.Leave(ctx, a)
		if err != nil || left {
			return "", err
		}
		return texts.Get("engine/tool_service_failed.txt"), nil
	}
}
