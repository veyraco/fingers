package mem

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// PlanChanges implements runstate.Store. Under a lost shard it returns ErrFenced and, for
// every plan, the outcome PlanFenced: a caller that looks at only one of the two does not
// start the call. A row that is there already is returned as it is, also when its digest
// differs; the caller compares. The flags are joined into the order in any case: a repeat
// finds them there.
func (s *Store) PlanChanges(ctx context.Context, f core.Fence, org core.OrgID, plans []runstate.ChangePlan, flags runstate.Flags) ([]runstate.PlanOutcome, error) {
	if len(plans) == 0 {
		return nil, nil
	}
	if err := runstate.CheckPlans(f, org, plans); err != nil {
		return nil, err
	}
	return step(ctx, s, "runstate/PlanChanges", "runstate/PlanChanges"+answer,
		func(db *Database, now time.Time) ([]runstate.PlanOutcome, error) {
			out := make([]runstate.PlanOutcome, len(plans))
			for i := range plans {
				out[i] = runstate.PlanOutcome{Key: plans[i].Key, Result: runstate.PlanFenced}
			}
			r, err := db.fenced(f, org, plans[0].Key.Run)
			switch {
			case errors.Is(err, runstate.ErrFenced):
				return out, err
			case err != nil:
				return nil, err
			case r.row.State != core.RunRunning:
				return nil, fmt.Errorf("%w: the run is %s and starts no change", runstate.ErrState, r.row.State)
			}
			for i := range plans {
				if plans[i].Order != r.row.Order || plans[i].RootOrder != r.order.row.RootOrder {
					return nil, fmt.Errorf("%w: a change names another order than its run", runstate.ErrInput)
				}
			}

			var rows int64
			for i := range plans {
				p := &plans[i]
				if row := db.changes[p.Key]; row != nil {
					out[i].Result, out[i].Row = runstate.PlanExists, *row
					continue
				}
				row := &runstate.ChangeRow{
					ShardID:   r.row.ShardID,
					Org:       org,
					Key:       p.Key,
					Order:     p.Order,
					RootOrder: p.RootOrder,
					Run:       p.Key.Run,
					Tool:      p.Tool,
					Target:    p.Target,
					Digest:    p.Digest,
					Scope:     p.Scope,
					Effect:    p.Effect,
					Sandbox:   p.Sandbox,
					Money:     p.Money,
					State:     core.ChangePlanned,
					Epoch:     f.Epoch,
					CreatedAt: now,
				}
				db.changes[p.Key] = row
				r.order.changes = append(r.order.changes, row)
				tree := orderKey{org, p.RootOrder}
				db.trees[tree] = append(db.trees[tree], row)
				out[i].Result = runstate.PlanWritten
				rows++
			}
			db.wrote(rows + r.order.join(flags))
			return out, nil
		})
}

// SettleChange implements runstate.Store. A repeat with the state the row has changes
// nothing, and the first result stays; a command of the sandbox that is done without a
// result takes the first one that comes (FG39). The run may have parked or ended: what became of a
// change can be learned later.
func (s *Store) SettleChange(ctx context.Context, f core.Fence, org core.OrgID, key core.ToolKey, st core.ChangeState, resultRef string) error {
	if err := runstate.CheckSettle(st); err != nil {
		return err
	}
	if key.Org != org {
		return fmt.Errorf("%w: a change belongs to another organization", runstate.ErrInput)
	}
	_, err := step(ctx, s, "runstate/SettleChange", "runstate/SettleChange"+answer,
		func(db *Database, now time.Time) (nothing, error) {
			if _, err := db.fenced(f, org, key.Run); err != nil {
				return nothing{}, err
			}
			row := db.changes[key]
			if row == nil {
				return nothing{}, runstate.ErrNotFound
			}
			keeps := runstate.KeepsResult(row.Scope, row.Sandbox, st)
			if row.State == st {
				if row.Sandbox && keeps && row.ResultRef == "" && resultRef != "" {
					row.ResultRef = resultRef
					db.wrote(1)
				}
				if st == core.ChangeDone && row.ResultLost && !row.ByPerson && false { // the owner knows it after all
					row.ResultLost = false
					db.wrote(1)
				}
				return nothing{}, nil
			}
			if !runstate.ChangeMayMove(row.State, st) {
				return nothing{}, fmt.Errorf("%w: a change goes from %s to %s", runstate.ErrState, row.State, st)
			}
			row.State, row.SettledAt = st, now
			if keeps {
				row.ResultRef = resultRef
			}
			db.wrote(1)
			return nothing{}, nil
		})
	return err
}

// MarkResultLost implements runstate.Store.
func (s *Store) MarkResultLost(ctx context.Context, f core.Fence, org core.OrgID, key core.ToolKey) error {
	if key.Org != org {
		return fmt.Errorf("%w: a change belongs to another organization", runstate.ErrInput)
	}
	_, err := step(ctx, s, "runstate/MarkResultLost", "runstate/MarkResultLost"+answer,
		func(db *Database, _ time.Time) (nothing, error) {
			if _, err := db.fenced(f, org, key.Run); err != nil {
				return nothing{}, err
			}
			row := db.changes[key]
			switch {
			case row == nil:
				return nothing{}, runstate.ErrNotFound
			case row.State != core.ChangeDone || row.Sandbox:
				return nothing{}, fmt.Errorf("%w: only a change that was made can have lost its result", runstate.ErrState)
			case !row.ResultLost && !row.ByPerson:
				row.ResultLost = true
				db.wrote(1)
			}
			return nothing{}, nil
		})
	return err
}

// ChangesOfOrder implements runstate.Store. The rows come oldest first.
func (s *Store) ChangesOfOrder(ctx context.Context, org core.OrgID, id core.OrderID) ([]runstate.ChangeRow, error) {
	return step(ctx, s, "runstate/ChangesOfOrder", "runstate/ChangesOfOrder"+answer,
		func(db *Database, _ time.Time) ([]runstate.ChangeRow, error) {
			o := db.orders[orderKey{org, id}]
			if o == nil {
				return nil, runstate.ErrNotFound
			}
			out := make([]runstate.ChangeRow, len(o.changes))
			for i, row := range o.changes {
				out[i] = *row
			}
			return out, nil
		})
}

// PaymentsOfTree implements runstate.Store.
func (s *Store) PaymentsOfTree(ctx context.Context, org core.OrgID, root core.OrderID) ([]runstate.TreePayment, error) {
	return step(ctx, s, "runstate/PaymentsOfTree", "runstate/PaymentsOfTree"+answer,
		func(db *Database, _ time.Time) (out []runstate.TreePayment, err error) {
			for _, row := range db.trees[orderKey{org, root}] {
				if !row.MayBePayment() {
					continue
				}
				p := runstate.TreePayment{ChangeRow: *row}
				if r := db.runs[runKey{org, row.Run}]; r != nil {
					if p.Line, err = runstate.LineOf(row.Run, r.order.row, func(id core.OrderID) (runstate.OrderRow, error) {
						if o := db.orders[orderKey{org, id}]; o != nil {
							return o.row, nil
						}
						return runstate.OrderRow{}, runstate.ErrNotFound
					}); err != nil {
						return nil, err
					}
				}
				out = append(out, p)
			}
			return out, nil
		})
}
