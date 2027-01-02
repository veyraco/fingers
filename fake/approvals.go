package fake

import (
	"context"
	"slices"
	"sync"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// Approvals is the host's list of the yeses that people gave to the calls of runs (U18, GR667). It keeps the rules of
// docs/architecture/turn.md, "What the source of the yeses must do": a park for a service that is away ends no yes, every
// other park ends those from before it. It never says which yeses were used; the engine reads that from the journal.
type Approvals struct {
	mu    sync.Mutex
	yeses map[runKey][]port.Yes
}

// runKey is a run of one organization.
type runKey struct {
	org core.OrgID
	run core.RunID
}

// NewApprovals returns an empty list.
func NewApprovals() *Approvals { return &Approvals{yeses: map[runKey][]port.Yes{}} }

// Say notes a yes of a person to a call of a run.
func (a *Approvals) Say(rc port.RunContext, yes port.Yes) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := runKey{rc.Org, rc.Run}
	a.yeses[key] = append(a.yeses[key], yes)
}

// Parked tells the host that a run parked. Its store of the runs calls this in the write that parks the run.
func (a *Approvals) Parked(org core.OrgID, run core.RunID, why core.ParkReason) {
	if why == core.ParkServiceDown {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.yeses, runKey{org, run})
}

// Approved implements lifecycle.Approvals.
func (a *Approvals) Approved(_ context.Context, rc port.RunContext) ([]port.Yes, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.yeses[runKey{rc.Org, rc.Run}]), nil
}
