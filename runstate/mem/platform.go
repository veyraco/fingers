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
// means the order itself, and for a sub-job that of the order above. runstate.CheckPlace says which
// orders are refused.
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
		var parent runstate.OrderRow
		if o := db.orders[orderKey{row.Org, row.ParentOrder}]; o != nil {
			parent = o.row
		}
		if row.RootOrder.IsZero() {
			if row.RootOrder = row.ID; !row.ParentOrder.IsZero() {
				row.RootOrder = parent.RootOrder
			}
		}
		if err := runstate.CheckPlace(row, parent, db.placer(row)); err != nil {
			return nothing{}, err
		}
		row.CreatedAt, row.AttemptsUsed, row.PlacerEnded = now, 0, false
		row.Opening, row.CloseCause, row.CloseDetail = 1, "", ""
		db.orders[k] = &order{row: cloneOrder(row)}
		db.wrote(1)
		return nothing{}, nil
	})
	return err
}

// MoveOrder changes the state of an order from outside the engine: released, cancelled
// while it waits, proved, opened again (FG11). A sub-job whose placing run has ended is not opened again (runstate.CheckMove).
// It is the move of a program: a standing request to close stays. It closes an open order that would go into the queue as
// not finished (runstate.OrderRow.AfterMove). A closed order with such a request and no run that lives is not opened
// again: the move answers runstate.ErrState and writes nothing (runstate.OrderRow.StaysStopped).
func (db *Database) MoveOrder(org core.OrgID, id core.OrderID, to core.OrderState) error {
	return db.move(org, id, to, false)
}

// MoveOrderByPerson is MoveOrder for a move that a person makes. A person who sends an order that waits for proof back to
// work takes an older request to close away.
func (db *Database) MoveOrderByPerson(org core.OrgID, id core.OrderID, to core.OrderState) error {
	return db.move(org, id, to, true)
}

func (db *Database) move(org core.OrgID, id core.OrderID, to core.OrderState, byPerson bool) error {
	_, err := locked(db, func(db *Database, now time.Time) (nothing, error) {
		o := db.orders[orderKey{org, id}]
		if o == nil {
			return nothing{}, runstate.ErrNotFound
		}
		if err := runstate.CheckMove(o.row, db.placer(o.row), to); err != nil {
			return nothing{}, err
		}
		newest := o.newest()
		works := !newest.ID.IsZero() && newest.State != core.RunEnded
		if o.row.StaysStopped(byPerson, works) {
			return nothing{}, fmt.Errorf("%w: a request to close the order stands, only a person opens it again", runstate.ErrState)
		}
		o.row = o.row.AfterMove(to, byPerson, works)
		o.row.ClosedAt = time.Time{}
		if o.row.State.Closed() {
			o.row.ClosedAt = now
		}
		o.setDue(time.Time{}, 0)
		db.wrote(1)
		return nothing{}, nil
	})
	return err
}

// StopOrder serves a request to close an order, in one step (runstate.StopInput). When a run of the order lives, put stores
// the stop for it (journal.Signals; put must not call the database), the signal is counted and the request is written into
// the order, so the end of the run closes it. When none lives, the order closes as cancelled at once, unless it is done; one
// that waits for proof keeps the request and its state. A repeat writes nothing and gives the same answer, and neither does a request for another opening.
// When put fails, nothing is written. After a sub-job was closed here, the platform calls WakeParent as after any end.
func (db *Database) StopOrder(in runstate.StopInput, put func(core.RunID) error) (runstate.StopResult, error) {
	if err := runstate.CheckStop(in); err != nil {
		return runstate.StopResult{}, err
	}
	return locked(db, func(db *Database, now time.Time) (runstate.StopResult, error) {
		o := db.orders[orderKey{in.Org, in.Order}]
		if o == nil {
			return runstate.StopResult{}, runstate.ErrNotFound
		}
		if in.Opening != o.row.Opening {
			return runstate.StopResult{State: o.row.State, Stale: true}, nil
		}
		if n := len(o.runs); n > 0 && o.runs[n-1].row.State != core.RunEnded {
			r := o.runs[n-1]
			if o.row.CloseCause == "" {
				if err := put(r.row.ID); err != nil {
					return runstate.StopResult{}, err
				}
				o.row.CloseCause, o.row.CloseDetail = in.Cause, in.Detail
				r.row.SignalSeq++
				db.wrote(2)
			}
			return runstate.StopResult{Run: r.row.ID, State: o.row.State}, nil
		}
		if o.row.ClosesAtOnce() {
			o.row.State, o.row.ClosedAt = core.OrderCancelled, now
			o.row.CloseCause, o.row.CloseDetail = in.Cause, in.Detail
			o.setDue(time.Time{}, 0)
			db.wrote(1)
		} else if o.row.State == core.OrderWaitingForProof && o.row.CloseCause == "" {
			// The proof under way may still finish the order. The request stays for the case that it is sent back.
			o.row.CloseCause, o.row.CloseDetail = in.Cause, in.Detail
			db.wrote(1)
		}
		return runstate.StopResult{State: o.row.State}, nil
	})
}

// PlaceRun gives a queued order a place (FG41): it writes the run of the next attempt and
// opens its first interval, when a copy holds the shard of the run; on a free shard BeginRun opens it. The caller sets the ids, the loop, the manifest and the job
// handle; everything else of the row is set here. One order has at most one run that has
// not ended. An order gets no place yet while one below it is open or has a run that
// has not ended (runstate.ErrOpenBelow), and none while a request to close it stands.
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
		if o.row.CloseCause != "" {
			return nothing{}, fmt.Errorf("%w: a request to close the order stands", runstate.ErrState)
		}
		if db.openBelow(o) {
			return nothing{}, runstate.ErrOpenBelow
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
		rows := 2 + db.startHeld(r, now)
		db.runs[k] = r
		o.runs = append(o.runs, r)
		o.row.State, o.row.AttemptsUsed = core.OrderRunning, r.row.Attempt
		o.setDue(time.Time{}, 0)
		open := db.open[r.row.RunShard]
		i, _ := slices.BinarySearchFunc(open, runstate.RunCursor{Org: row.Org, Run: row.ID}, compareCursor)
		db.open[r.row.RunShard] = slices.Insert(open, i, r)
		db.wrote(rows)
		return nothing{}, nil
	})
	return err
}

// startHeld opens the interval of a run that got a place and returns the number of rows it wrote. No interval opens
// without a holder: the time on a free shard is nobody's (FG42).
func (db *Database) startHeld(r *run, at time.Time) int64 {
	holder := db.shards[r.row.RunShard].Holder
	if holder.IsZero() {
		return 0
	}
	r.startInterval(at, holder)
	return 1
}

// placer returns the run that placed a sub-job, or the zero row.
func (db *Database) placer(o runstate.OrderRow) runstate.RunRow {
	if r := db.runs[runKey{o.Org, o.ParentRun}]; r != nil {
		return r.row
	}
	return runstate.RunRow{}
}

// openBelow reports whether an order below o holds back the place of o (runstate.HoldsPlaceBack).
func (db *Database) openBelow(o *order) bool {
	for _, other := range db.orders {
		if runstate.HoldsPlaceBack(o.row, other.row, other.newest()) {
			return true
		}
	}
	return false
}

// TakeAlong does what the end of a run does with the orders that the run placed (runstate.TakenAlong; FG49, FG58). It marks each open one
// (runstate.OrderRow.PlacerEnded) and closes those that nobody works on as cancelled. One that was closed from outside while its run
// works keeps its row as it is, and its run is stopped too. It returns the runs that have to be stopped,
// sorted: the caller stores a stop for each and counts it (NoteSignal). The id of the ended run is a good id for that stop, because
// a repeat then stores nothing new.
//
// A platform makes this a step of its own after the end, never a part of it. A repeat changes nothing and returns the runs that still
// have not ended. A run that has not ended takes nothing along.
func (db *Database) TakeAlong(org core.OrgID, id core.RunID) ([]core.RunID, error) {
	return locked(db, func(db *Database, now time.Time) ([]core.RunID, error) {
		ended := db.runs[runKey{org, id}]
		if ended == nil {
			return nil, runstate.ErrNotFound
		}
		var stops []core.RunID
		var rows int64
		for _, o := range db.orders {
			newest := o.newest()
			along := runstate.TakenAlong(ended.row, o.row, newest)
			if along == runstate.AlongNot {
				continue
			}
			if along == runstate.AlongStop {
				stops = append(stops, newest.ID)
			}
			if along == runstate.AlongStop && (o.row.PlacerEnded || o.row.State.Closed()) {
				continue
			}
			o.row.PlacerEnded = true
			if along == runstate.AlongCancel {
				o.row.State, o.row.ClosedAt = core.OrderCancelled, now
				o.setDue(time.Time{}, 0)
			}
			rows++
		}
		db.wrote(rows)
		slices.SortFunc(stops, func(a, b core.RunID) int { return bytes.Compare(a[:], b[:]) })
		return stops, nil
	})
}

// LeftBehind returns the ended runs that still have an order to take along: an open one that they placed, or a closed one whose run
// has not ended. They are sorted. A sweep calls TakeAlong for each, so nothing is lost when a process dies after the end of a run (FG49).
func (db *Database) LeftBehind(org core.OrgID) []core.RunID {
	db.mu.Lock()
	defer db.mu.Unlock()
	var out []core.RunID
	for _, o := range db.orders {
		placer := db.runs[runKey{org, o.row.ParentRun}]
		if placer != nil && runstate.TakenAlong(placer.row, o.row, o.newest()) != runstate.AlongNot {
			out = append(out, placer.row.ID)
		}
	}
	slices.SortFunc(out, func(a, b core.RunID) int { return bytes.Compare(a[:], b[:]) })
	return slices.Compact(out)
}

// newest returns the row of the newest attempt, or the zero row.
func (o *order) newest() runstate.RunRow {
	if n := len(o.runs); n > 0 {
		return o.runs[n-1].row
	}
	return runstate.RunRow{}
}

// ResumeRun gives a parked run a place again and opens its next interval (FG41, FG50), on a free shard as PlaceRun does. It
// brings a new job handle. A run that is parked with core.ParkNoProgress is refused: only a
// person's answer lets it go on (GoOn).
func (db *Database) ResumeRun(org core.OrgID, id core.RunID, jobHandle []byte) error {
	return db.resume(org, id, jobHandle, false)
}

// GoOn is the answer "go on" of a person about a run that is parked with core.ParkNoProgress: the number of its takeovers
// becomes runstate.GoOnTries and it gets a place again. A second answer is refused (runstate.CheckGoOn). The other answer,
// "stop", is the stop signal of a person as for every run; who may answer is the platform's matter.
func (db *Database) GoOn(org core.OrgID, id core.RunID, jobHandle []byte) error {
	return db.resume(org, id, jobHandle, true)
}

func (db *Database) resume(org core.OrgID, id core.RunID, jobHandle []byte, goOn bool) error {
	_, err := locked(db, func(db *Database, now time.Time) (nothing, error) {
		r := db.runs[runKey{org, id}]
		if r == nil {
			return nothing{}, runstate.ErrNotFound
		}
		switch {
		case goOn:
			if err := runstate.CheckGoOn(r.row); err != nil {
				return nothing{}, err
			}
		case r.row.State == core.RunParked && r.row.ParkReason == core.ParkNoProgress:
			return nothing{}, fmt.Errorf("%w: the run waits for the answer of a person", runstate.ErrState)
		}
		if err := r.mayMove(core.RunPlaced); err != nil {
			return nothing{}, err
		}
		if !runstate.OrderMayMove(r.order.row.State, core.OrderRunning) {
			return nothing{}, fmt.Errorf("%w: the order is %s", runstate.ErrState, r.order.row.State)
		}
		if goOn {
			r.row.Tries = runstate.GoOnTries
			r.lent = false
		}
		r.row.State, r.row.ParkReason, r.row.DueAt = core.RunPlaced, 0, time.Time{}
		r.row.JobHandle, r.noHandle = bytes.Clone(jobHandle), nil
		rows := 2 + db.startHeld(r, now)
		r.order.row.State = core.OrderRunning
		r.order.setDue(time.Time{}, 0)
		db.wrote(rows)
		return nothing{}, nil
	})
	return err
}

// WakeParent wakes the run that waits for the sub-jobs of its order, when none of them is open any more: its due time is now
// (FG49). A platform makes this a step of its own after the end of a sub-job, never a part of that end: a parent that parks
// and a sub-job that ends would wait for each other's rows. It reports whether it woke a run. A repeat, a parent that has
// not parked yet and one that waits for something else change nothing.
func (db *Database) WakeParent(org core.OrgID, parent core.OrderID) (bool, error) {
	return locked(db, func(db *Database, now time.Time) (bool, error) {
		o := db.orders[orderKey{org, parent}]
		if o == nil {
			return false, runstate.ErrNotFound
		}
		if len(o.runs) == 0 || db.waits(o) {
			return false, nil
		}
		r := o.runs[len(o.runs)-1]
		if r.row.State != core.RunParked || r.row.ParkReason != core.ParkSubJob {
			return false, nil
		}
		if !r.wake(now) {
			return false, nil
		}
		db.wrote(1)
		return true, nil
	})
}

// DecideChange writes what a person says about a change that waits for an answer (FG33). runstate.CheckDecision says which
// answers are taken. Of a change of which nobody knew whether it was made: one that was not made is refused; one that was
// made is done, and result is what the call gets as its result, in the form of toolcall.StoredResult. Of a change that was
// made and whose result is lost: made is true, result is empty, the row stays done, and the engine tells the model. The row
// says that a person decided it (runstate.ChangeRow.ByPerson). When the run has no other change left that waits for an
// answer, it is woken. Who may answer, and the note in the audit log, are the platform's matter.
func (db *Database) DecideChange(org core.OrgID, key core.ToolKey, made bool, result string) error {
	_, err := locked(db, func(db *Database, now time.Time) (nothing, error) {
		row, r := db.changes[key], db.runs[runKey{org, key.Run}]
		if key.Org != org || row == nil || r == nil {
			return nothing{}, runstate.ErrNotFound
		}
		if err := runstate.CheckDecision(r.row, *row, made, result); err != nil {
			return nothing{}, err
		}
		switch {
		case !made:
			row.State = core.ChangeRefused
		case row.State == core.ChangeUnknown:
			row.State, row.ResultRef = core.ChangeDone, result
		}
		row.SettledAt, row.ByPerson = now, true
		if !slices.ContainsFunc(r.order.changes, func(c *runstate.ChangeRow) bool {
			return c.Run == key.Run && runstate.Undecided(*c)
		}) {
			r.wake(now)
		}
		db.wrote(1)
		return nothing{}, nil
	})
	return err
}

// wake makes a parked run due now, which is the one way to wake it, and reports whether it was not due before.
func (r *run) wake(now time.Time) bool {
	if !r.row.DueAt.IsZero() && !now.Before(r.row.DueAt) {
		return false
	}
	r.row.DueAt = now
	return true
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

// SetHandleFault makes the handle of a run one that the store cannot open: why is runstate.ErrHandle,
// runstate.ErrHandleLost, or nil, with which it opens again. A new handle (ResumeRun, GoOn) opens.
func (db *Database) SetHandleFault(org core.OrgID, id core.RunID, why error) error {
	_, err := locked(db, func(db *Database, _ time.Time) (nothing, error) {
		r := db.runs[runKey{org, id}]
		if r == nil {
			return nothing{}, runstate.ErrNotFound
		}
		r.noHandle = why
		return nothing{}, nil
	})
	return err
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
