package scenarios

import (
	"context"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
	statemem "github.com/veyraco/fingers/runstate/mem"
)

// unfenced is a run store without its fence (FG29): it writes for whoever asks, as if the asker held the shard now. It is the
// planted fault of this package. A scenario that cannot tell it from the real store proves nothing about the fence. A build
// with the tag brokenfence puts it under every scenario; a test puts it under one.
type unfenced struct {
	runstate.Store
	db *statemem.Database
}

// now returns the fence of the copy that holds the shard at this moment.
func (u unfenced) now(f core.Fence) core.Fence {
	row := u.db.Shards()[f.Shard]
	return core.Fence{Shard: f.Shard, Copy: row.Holder, Epoch: row.Epoch}
}

func (u unfenced) PlanChanges(ctx context.Context, f core.Fence, org core.OrgID, plans []runstate.ChangePlan, flags runstate.Flags) ([]runstate.PlanOutcome, error) {
	return u.Store.PlanChanges(ctx, u.now(f), org, plans, flags)
}

func (u unfenced) SettleChange(ctx context.Context, f core.Fence, org core.OrgID, key core.ToolKey, st core.ChangeState, ref string) error {
	return u.Store.SettleChange(ctx, u.now(f), org, key, st, ref)
}

func (u unfenced) Park(ctx context.Context, f core.Fence, in runstate.ParkInput) error {
	return u.Store.Park(ctx, u.now(f), in)
}

func (u unfenced) EndRun(ctx context.Context, f core.Fence, in runstate.EndInput) (runstate.EndResult, error) {
	return u.Store.EndRun(ctx, u.now(f), in)
}
