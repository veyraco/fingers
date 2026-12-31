package engine

import (
	"context"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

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

// TakenUp reports to the sandbox session whether an older holder had the run.
func (a *actor) TakenUp() bool { return a.takenUp }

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
