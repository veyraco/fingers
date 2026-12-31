package engine

import (
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// A machine that the host may take back is only for a run that nobody waits for and that has not acted outside.
func TestMayStartAgain(t *testing.T) {
	for priority, may := range map[core.Priority]bool{
		core.PriorityPersonWaiting: false, core.PriorityOrdered: true, core.PriorityBackground: true, 0: false,
	} {
		for _, acted := range []bool{false, true} {
			a := &actor{rc: port.RunContext{Priority: priority}}
			a.acted.Store(acted)
			if got := a.MayStartAgain(); got != (may && !acted) {
				t.Errorf("priority %d, acted %t: %t", priority, acted, got)
			}
		}
	}
}

// Only a change outside that is no command of the sandbox is an act outside.
func TestActsOutside(t *testing.T) {
	for _, c := range []struct {
		row  runstate.ChangeRow
		want bool
	}{
		{runstate.ChangeRow{Scope: core.ScopeOutside}, true},
		{runstate.ChangeRow{Scope: core.ScopeOutside, Sandbox: true}, false},
		{runstate.ChangeRow{Scope: core.ScopeInside}, false},
	} {
		if actsOutside(c.row) != c.want {
			t.Errorf("%+v", c.row)
		}
	}
}
