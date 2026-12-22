package mem

import (
	"bytes"
	"fmt"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// The methods of this file do what a platform does around the engine: they take orders in,
// give and return places, count signals. They decide nothing: whose turn it is and whether
// an order may start again is the platform's matter. They check only what the rules of
// runstate.Store rest on, and they have no fence, because no engine copy calls them.

// AddOrder takes a new order in (FG9). It is queued or not released yet. An empty root order
// means the order itself.
func (db *Database) AddOrder(row runstate.OrderRow) error {
	if row.Org.IsZero() || row.ID.IsZero() {
		return fmt.Errorf("%w: an order names its organization and itself", runstate.ErrInput)
	}
	if row.State != core.OrderQueued && row.State != core.OrderNotReleased {
		return fmt.Errorf("%w: a new order is queued or not released", runstate.ErrInput)
	}
	_, err := locked(db, func(db *Database, now time.Time) (nothing, error) {
		k := orderKey{row.Org, row.ID}
		if db.orders[k] != nil {
			return nothing{}, fmt.Errorf("%w: the order exists", runstate.ErrState)
		}
		if row.RootOrder.IsZero() {
			row.RootOrder = row.ID
		}
		row.CreatedAt, row.AttemptsUsed = now, 0
		db.orders[k] = &order{row: cloneOrder(row)}
		db.wrote(1)
		return nothing{}, nil
	})
	return err
}

// MoveOrder changes the state of an order from outside the engine: released, cancelled
// while it waits, proved, opened again (FG11).
func (db *Database) MoveOrder(org core.OrgID, id core.OrderID, to core.OrderState) error {
	_, err := locked(db, func(db *Database, now time.Time) (nothing, error) {
		o := db.orders[orderKey{org, id}]
		if o == nil {
			return nothing{}, runstate.ErrNotFound
		}
		if !runstate.OrderMayMove(o.row.State, to) {
			return nothing{}, fmt.Errorf("%w: an order goes from %s to %s", runstate.ErrState, o.row.State, to)
		}
		o.row.State, o.row.ClosedAt = to, time.Time{}
		if to.Closed() {
			o.row.ClosedAt = now
		}
		o.setDue(time.Time{}, 0)
		db.wrote(1)
		return nothing{}, nil
	})
	return err
}

// PlaceRun gives a queued order a place (FG41): it writes the run of the next attempt and
// opens its first interval. The caller sets the ids, the loop, the manifest and the job
// handle; everything else of the row is set here. One order has at most one run that has
// not ended.
func (db *Database) PlaceRun(row runstate.RunRow) error {
	if row.Org.IsZero() || row.ID.IsZero() {
		return fmt.Errorf("%w: a run names its organization and itself", runstate.ErrInput)
	}
	_, err := locked(db, func(db *Database, now time.Time) (nothing, error) {
		o := db.orders[orderKey{row.Org, row.Order}]
		if o == nil {
			return nothing{}, runstate.ErrNotFound
		}
		k := runKey{row.Org, row.ID}
		if db.runs[k] != nil {
			return nothing{}, fmt.Errorf("%w: the run exists", runstate.ErrState)
		}
		if n := len(o.runs); n > 0 && o.runs[n-1].row.State != core.RunEnded {
			return nothing{}, fmt.Errorf("%w: the attempt before has not ended", runstate.ErrState)
		}
		if o.row.State != core.OrderQueued {
			return nothing{}, fmt.Errorf("%w: the order is %s", runstate.ErrState, o.row.State)
		}
		r := &run{order: o, row: cloneRun(runstate.RunRow{
			ShardID:      o.row.ShardID,
			Org:          row.Org,
			ID:           row.ID,
			Order:        row.Order,
			Attempt:      o.lastAttempt() + 1,
			RunShard:     core.ShardOf(row.ID, uint16(len(db.shards))),
			State:        core.RunPlaced,
			Loop:         row.Loop,
			Manifest:     row.Manifest,
			ManifestHash: row.ManifestHash,
			JobHandle:    row.JobHandle,
			CreatedAt:    now,
		})}
		r.startInterval(now, db.shards[r.row.RunShard].Holder)
		db.runs[k] = r
		o.runs = append(o.runs, r)
		o.row.State, o.row.AttemptsUsed = core.OrderRunning, r.row.Attempt
		o.setDue(time.Time{}, 0)
		open := db.open[r.row.RunShard]
		i, _ := slices.BinarySearchFunc(open, runstate.RunCursor{Org: row.Org, Run: row.ID}, compareCursor)
		db.open[r.row.RunShard] = slices.Insert(open, i, r)
		db.wrote(3)
		return nothing{}, nil
	})
	return err
}

// ResumeRun gives a parked run a place again and opens its next interval (FG41, FG50). It
// brings a new job handle.
func (db *Database) ResumeRun(org core.OrgID, id core.RunID, jobHandle []byte) error {
	_, err := locked(db, func(db *Database, now time.Time) (nothing, error) {
		r := db.runs[runKey{org, id}]
		if r == nil {
			return nothing{}, runstate.ErrNotFound
		}
		if err := r.mayMove(core.RunPlaced); err != nil {
			return nothing{}, err
		}
		if !runstate.OrderMayMove(r.order.row.State, core.OrderRunning) {
			return nothing{}, fmt.Errorf("%w: the order is %s", runstate.ErrState, r.order.row.State)
		}
		r.row.State, r.row.ParkReason, r.row.DueAt = core.RunPlaced, 0, time.Time{}
		r.row.JobHandle = bytes.Clone(jobHandle)
		r.startInterval(now, db.shards[r.row.RunShard].Holder)
		r.order.row.State = core.OrderRunning
		r.order.setDue(time.Time{}, 0)
		db.wrote(3)
		return nothing{}, nil
	})
	return err
}

// NoteSignal counts a signal that was stored for a run, and returns the new count (FP5). The
// signal itself is in journal.Signals and is stored before.
func (db *Database) NoteSignal(org core.OrgID, id core.RunID) (int32, error) {
	return locked(db, func(db *Database, _ time.Time) (int32, error) {
		r := db.runs[runKey{org, id}]
		if r == nil {
			return 0, runstate.ErrNotFound
		}
		if r.row.State == core.RunEnded {
			return 0, fmt.Errorf("%w: the run has ended", runstate.ErrState)
		}
		r.row.SignalSeq++
		db.wrote(1)
		return r.row.SignalSeq, nil
	})
}

// ChangePrimary makes the store behave as after a change of its place: for a while no shard
// can be claimed (FG29).
func (db *Database) ChangePrimary() {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.primaryAt = db.Now()
}

// Writes counts what the store wrote (FG28). A step that changed nothing, because it was
// fenced, refused or a repeat, is not counted.
type Writes struct {
	// Steps is the number of atomic steps that changed an order, a run, an interval or a
	// change row. It is the number a run is budgeted with: each step is confirmed once.
	Steps int64
	// Rows is the number of rows those steps wrote.
	Rows int64
	// Copy is the number of steps for leases and shards. They belong to an engine copy and
	// not to a run.
	Copy int64
}

// wrote counts one step with its rows. The caller holds the lock.
func (db *Database) wrote(rows int64) {
	if rows > 0 {
		db.writes.Steps++
		db.writes.Rows += rows
	}
}

// Writes returns the counts since the store was made.
func (db *Database) Writes() Writes {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.writes
}

// Run returns a run whatever its state is, for checks.
func (db *Database) Run(org core.OrgID, id core.RunID) (runstate.RunRow, bool) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if r := db.runs[runKey{org, id}]; r != nil {
		return cloneRun(r.row), true
	}
	return runstate.RunRow{}, false
}

// Intervals returns the intervals of a run in their order, for checks.
func (db *Database) Intervals(org core.OrgID, id core.RunID) []runstate.IntervalRow {
	db.mu.Lock()
	defer db.mu.Unlock()
	if r := db.runs[runKey{org, id}]; r != nil {
		return slices.Clone(r.intervals)
	}
	return nil
}

// Shards returns who holds what, for checks.
func (db *Database) Shards() []runstate.ShardRow {
	db.mu.Lock()
	defer db.mu.Unlock()
	return slices.Clone(db.shards)
}
