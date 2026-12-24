package scenarios

import (
	"context"
	"errors"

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

// write does a write once more in the name of the new holder when the fence stopped it. Asking for the holder before the write
// would not do: the shard can move while the write is on its way.
func (u unfenced) write(f core.Fence, do func(f core.Fence) error) error {
	err := do(f)
	if errors.Is(err, runstate.ErrFenced) {
		return do(u.now(f))
	}
	return err
}

func (u unfenced) PlanChanges(ctx context.Context, f core.Fence, org core.OrgID, plans []runstate.ChangePlan, flags runstate.Flags) (out []runstate.PlanOutcome, err error) {
	err = u.write(f, func(f core.Fence) error {
		out, err = u.Store.PlanChanges(ctx, f, org, plans, flags)
		return err
	})
	return out, err
}

func (u unfenced) SettleChange(ctx context.Context, f core.Fence, org core.OrgID, key core.ToolKey, st core.ChangeState, ref string) error {
	return u.write(f, func(f core.Fence) error { return u.Store.SettleChange(ctx, f, org, key, st, ref) })
}

func (u unfenced) Park(ctx context.Context, f core.Fence, in runstate.ParkInput) error {
	return u.write(f, func(f core.Fence) error { return u.Store.Park(ctx, f, in) })
}

func (u unfenced) EndRun(ctx context.Context, f core.Fence, in runstate.EndInput) (out runstate.EndResult, err error) {
	err = u.write(f, func(f core.Fence) error {
		out, err = u.Store.EndRun(ctx, f, in)
		return err
	})
	return out, err
}
