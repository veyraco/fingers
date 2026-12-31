package mem

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// RunsOfShard implements runstate.Store. The page is sorted by organization and run, so
// that the last run of a page is the cursor of the next one.
func (s *Store) RunsOfShard(ctx context.Context, f core.Fence, after runstate.RunCursor, limit int) ([]runstate.RunRow, error) {
	if limit < 1 {
		// An empty page means "no more runs"; a limit of zero must not say that.
		return nil, fmt.Errorf("%w: a page holds at least one run", runstate.ErrInput)
	}
	return step(ctx, s, "runstate/RunsOfShard", "runstate/RunsOfShard"+answer,
		func(db *Database, now time.Time) ([]runstate.RunRow, error) {
			if !db.holds(f) {
				return nil, runstate.ErrFenced
			}
			open := db.open[f.Shard]
			i, found := slices.BinarySearchFunc(open, after, compareCursor)
			if found {
				i++
			}
			var page []runstate.RunRow
			for _, r := range open[i:] {
				if len(page) == limit {
					break
				}
				if runstate.NeedsHolder(r.row, now) {
					row := cloneRun(r.row)
					row.JobHandle = nil // a list carries none (runstate.Store)
					page = append(page, row)
				}
			}
			return page, nil
		})
}

// compareCursor orders the open runs of a shard by organization and run.
func compareCursor(r *run, c runstate.RunCursor) int {
	if d := bytes.Compare(r.row.Org[:], c.Org[:]); d != 0 {
		return d
	}
	return bytes.Compare(r.row.ID[:], c.Run[:])
}

// BeginRun implements runstate.Store.
//
// A placed run has not begun, so nobody has worked in it. An open interval of it that the present holder did not begin
// since it took the shard (runstate.CrashClosed) ends at its own start, with no held time and as closed by a crash, and
// one of the present holder begins (FG42).
//
// A run that is running already is returned as it is: the answer of the first call was lost, or a new holder goes on with
// it. Its open interval stays whoever began it, because only CrashInterval, which knows the last sign of life of the
// holder before, closes that one. One that has none waited for its turn (PauseInterval) and gets one.
func (s *Store) BeginRun(ctx context.Context, f core.Fence, org core.OrgID, id core.RunID) (runstate.RunRow, error) {
	return step(ctx, s, "runstate/BeginRun", "runstate/BeginRun"+answer,
		func(db *Database, now time.Time) (runstate.RunRow, error) {
			r, err := db.fenced(f, org, id)
			if err != nil {
				return runstate.RunRow{}, err
			}
			if r.noHandle != nil && r.row.State != core.RunEnded {
				return runstate.RunRow{}, r.noHandle
			}
			var rows int64
			if r.row.State != core.RunRunning {
				if err := r.mayMove(core.RunRunning); err != nil {
					return runstate.RunRow{}, err
				}
				if iv := r.openInterval(); iv != nil && !runstate.CrashClosed(*iv, db.shards[f.Shard]) {
					rows += r.closeInterval(iv.StartedAt, core.IntervalCrash)
				}
				r.row.State = core.RunRunning
				rows++
			}
			if r.openInterval() == nil {
				r.startInterval(now, f.Copy) // the fence holds, so f.Copy is the holder
				rows++
			}
			db.wrote(rows)
			return cloneRun(r.row), nil
		})
}

// mayMove refuses a move that runstate.RunMayMove does not know.
func (r *run) mayMove(to core.RunState) error {
	if !runstate.RunMayMove(r.row.State, to) {
		return fmt.Errorf("%w: a run goes from %s to %s", runstate.ErrState, r.row.State, to)
	}
	return nil
}

// Run implements runstate.Store. A run of another organization is not there.
func (s *Store) Run(ctx context.Context, org core.OrgID, id core.RunID) (runstate.RunRow, error) {
	return step(ctx, s, "runstate/Run", "runstate/Run"+answer,
		func(db *Database, _ time.Time) (runstate.RunRow, error) {
			r := db.runs[runKey{org, id}]
			if r == nil {
				return runstate.RunRow{}, runstate.ErrNotFound
			}
			row := cloneRun(r.row)
			switch {
			case r.noHandle == nil:
			case row.State == core.RunEnded:
				row.JobHandle = nil // an ended run may carry none (runstate.Store)
			default:
				return runstate.RunRow{}, r.noHandle
			}
			return row, nil
		})
}

// Order implements runstate.Store.
func (s *Store) Order(ctx context.Context, org core.OrgID, id core.OrderID) (runstate.OrderRow, error) {
	return step(ctx, s, "runstate/Order", "runstate/Order"+answer,
		func(db *Database, _ time.Time) (runstate.OrderRow, error) {
			o := db.orders[orderKey{org, id}]
			if o == nil {
				return runstate.OrderRow{}, runstate.ErrNotFound
			}
			return cloneOrder(o.row), nil
		})
}

// SpentSeconds implements runstate.Store. An order that does not exist is an error and not
// zero seconds: a limit must not be measured against the wrong order.
func (s *Store) SpentSeconds(ctx context.Context, org core.OrgID, id core.OrderID) (int64, error) {
	return step(ctx, s, "runstate/SpentSeconds", "runstate/SpentSeconds"+answer,
		func(db *Database, _ time.Time) (int64, error) {
			o := db.orders[orderKey{org, id}]
			if o == nil {
				return 0, runstate.ErrNotFound
			}
			return runstate.WholeSeconds(o.held(o.lastAttempt())), nil
		})
}

// AckSignals implements runstate.Store. It refuses a number that no signal has reached: a
// stop that comes later would count as applied (FP5).
func (s *Store) AckSignals(ctx context.Context, f core.Fence, org core.OrgID, id core.RunID, seq int32) error {
	_, err := step(ctx, s, "runstate/AckSignals", "runstate/AckSignals"+answer,
		func(db *Database, _ time.Time) (nothing, error) {
			r, err := db.fenced(f, org, id)
			if err != nil {
				return nothing{}, err
			}
			if seq > r.row.SignalSeq {
				return nothing{}, fmt.Errorf("%w: signal %d is acknowledged, %d were counted", runstate.ErrState, seq, r.row.SignalSeq)
			}
			if seq > r.row.SignalApplied {
				r.row.SignalApplied = seq
				db.wrote(1)
			}
			return nothing{}, nil
		})
	return err
}

// Park implements runstate.Store. A repeat with the same reason changes nothing: a takeover
// between the journal entry and this step makes the step again. An order that was closed
// meanwhile is refused, because nobody would wake its run any more; the caller ends the run.
//
// A run that waits for sub-jobs looks at them here, before it changes its own row. A sub-job
// that ended a moment before is so never missed: its end found no parked parent to wake.
func (s *Store) Park(ctx context.Context, f core.Fence, in runstate.ParkInput) error {
	if err := runstate.CheckPark(in); err != nil {
		return err
	}
	_, err := step(ctx, s, "runstate/Park", "runstate/Park"+answer,
		func(db *Database, now time.Time) (nothing, error) {
			r, err := db.fenced(f, in.Org, in.Run)
			if err != nil {
				return nothing{}, err
			}
			if err := r.belongsTo(in.Order); err != nil {
				return nothing{}, err
			}
			if r.row.State == core.RunParked && r.row.ParkReason == in.Reason {
				return nothing{}, nil
			}
			if !runstate.RunMayPark(r.row.State, in.Reason) {
				return nothing{}, fmt.Errorf("%w: a run that is %s does not park for %s", runstate.ErrState, r.row.State, in.Reason)
			}
			o := r.order
			if !runstate.OrderMayMove(o.row.State, in.OrderState) {
				return nothing{}, fmt.Errorf("%w: an order goes from %s to %s", runstate.ErrState, o.row.State, in.OrderState)
			}

			due := in.DueAt
			if in.Reason == core.ParkSubJob && !db.waits(o) {
				due = now
			}
			end := now
			if iv := r.openInterval(); iv != nil {
				end = runstate.RunEndOf(r.row.State, iv.StartedAt, now)
			}
			rows := r.closeInterval(end, core.IntervalParked)
			r.row.State, r.row.ParkReason, r.row.DueAt = core.RunParked, in.Reason, due
			r.settle(in.LastEpoch, in.LastNumber, in.CheckpointRef)
			o.row.State = in.OrderState
			o.setDue(in.DueAt, in.DueKind)
			o.join(in.Flags)
			db.wrote(rows + 2)
			return nothing{}, nil
		})
	return err
}

// EndRun implements runstate.Store. A second end changes nothing and returns the result of
// the first; when it names another outcome, it returns ErrState beside that result. A
// parked run ends without an interval (FP5).
func (s *Store) EndRun(ctx context.Context, f core.Fence, in runstate.EndInput) (runstate.EndResult, error) {
	if err := runstate.CheckEnd(in); err != nil {
		return runstate.EndResult{}, err
	}
	return step(ctx, s, "runstate/EndRun", "runstate/EndRun"+answer,
		func(db *Database, now time.Time) (runstate.EndResult, error) {
			r, err := db.fenced(f, in.Org, in.Run)
			if err != nil {
				return runstate.EndResult{}, err
			}
			if err := r.belongsTo(in.Order); err != nil {
				return runstate.EndResult{}, err
			}
			if r.row.State == core.RunEnded {
				if r.row.Outcome != in.Outcome {
					return r.endResult(), fmt.Errorf("%w: the run has ended with the outcome %s", runstate.ErrState, r.row.Outcome)
				}
				return r.endResult(), nil
			}
			if err := r.mayMove(core.RunEnded); err != nil {
				return runstate.EndResult{}, err
			}
			o := r.order
			next, err := o.row.CloseWith(in.Outcome, in.OrderState)
			if err != nil {
				return runstate.EndResult{}, err
			}

			end := now
			if iv := r.openInterval(); iv != nil {
				end = runstate.RunEndOf(r.row.State, iv.StartedAt, now)
			}
			rows := r.closeInterval(end, core.IntervalEnded) + 1
			r.row.State, r.row.Outcome, r.row.EndedAt = core.RunEnded, in.Outcome, now
			r.row.ParkReason, r.row.DueAt = 0, time.Time{}
			r.settle(in.LastEpoch, in.LastNumber, in.CheckpointRef)
			if in.PackedRef != "" {
				r.row.PackedRef = in.PackedRef
			}
			r.row.JournalNotListed = in.JournalNotListed
			db.dropOpen(r)
			if in.FailureFingerprint != "" {
				o.row.Failures = append(o.row.Failures, in.FailureFingerprint)
			}
			noted := o.join(in.Flags) > 0 || in.FailureFingerprint != ""
			if !o.row.State.Closed() {
				o.row.State = next
				o.row.AttemptsUsed = max(o.row.AttemptsUsed, r.row.Attempt)
				o.row.Evidence = bytes.Clone(in.Evidence)
				o.setDue(in.DueAt, in.DueKind)
				if next.Closed() {
					o.setDue(time.Time{}, 0) // also when the end asked for an order that goes on
					o.row.ClosedAt = now
				}
				noted = true
			}
			if noted {
				rows++
			}
			db.wrote(rows)
			return r.endResult(), nil
		})
}

// JournalsNotListed implements runstate.Store.
func (s *Store) JournalsNotListed(ctx context.Context, after runstate.RunCursor, limit int) ([]runstate.NotListed, error) {
	if limit < 1 {
		// As in RunsOfShard: an empty page means that there are no more.
		return nil, fmt.Errorf("%w: a page holds at least one run", runstate.ErrInput)
	}
	return step(ctx, s, "runstate/JournalsNotListed", "runstate/JournalsNotListed"+answer,
		func(db *Database, _ time.Time) ([]runstate.NotListed, error) {
			var marked []*run
			for _, r := range db.runs {
				if r.row.JournalNotListed && compareCursor(r, after) > 0 {
					marked = append(marked, r)
				}
			}
			slices.SortFunc(marked, func(a, b *run) int {
				return compareCursor(a, runstate.RunCursor{Org: b.row.Org, Run: b.row.ID})
			})
			var page []runstate.NotListed
			for _, r := range marked[:min(limit, len(marked))] {
				page = append(page, runstate.NotListed{Org: r.row.Org, Run: r.row.ID, RunShard: r.row.RunShard})
			}
			return page, nil
		})
}

// NoteListed implements runstate.Store.
func (s *Store) NoteListed(ctx context.Context, f core.Fence, org core.OrgID, id core.RunID) error {
	_, err := step(ctx, s, "runstate/NoteListed", "runstate/NoteListed"+answer,
		func(db *Database, _ time.Time) (nothing, error) {
			r, err := db.fenced(f, org, id)
			if err != nil {
				return nothing{}, err
			}
			if r.row.JournalNotListed {
				r.row.JournalNotListed = false
				db.wrote(1)
			}
			return nothing{}, nil
		})
	return err
}

// CrashInterval implements runstate.Store. It closes whatever interval is open, also when
// an earlier copy began it: a planned hand-over leaves the interval of the copy before.
func (s *Store) CrashInterval(ctx context.Context, f core.Fence, in runstate.CrashInput) error {
	if err := runstate.CheckCrash(f, in); err != nil {
		return err
	}
	in.EndedAt = in.EndedAt.Truncate(time.Microsecond)
	_, err := step(ctx, s, "runstate/CrashInterval", "runstate/CrashInterval"+answer,
		func(db *Database, now time.Time) (nothing, error) {
			r, err := db.fenced(f, in.Org, in.Run)
			if err != nil {
				return nothing{}, err
			}
			iv := r.openInterval()
			if iv == nil {
				if r.row.State != core.RunPlaced && r.row.State != core.RunRunning {
					return nothing{}, noPlace(r)
				}
				r.startInterval(now, f.Copy)
				db.wrote(1)
				return nothing{}, nil
			}
			if runstate.CrashClosed(*iv, db.shards[f.Shard]) {
				return nothing{}, nil
			}
			end := runstate.CrashEndOf(r.row.State, iv.StartedAt, in.EndedAt, now)
			rows := r.closeInterval(end, core.IntervalCrash)
			r.startInterval(now, f.Copy)
			db.wrote(rows + 1)
			return nothing{}, nil
		})
	return err
}

// PauseInterval implements runstate.Store.
func (s *Store) PauseInterval(ctx context.Context, f core.Fence, org core.OrgID, id core.RunID, endedAt time.Time) error {
	endedAt = endedAt.Truncate(time.Microsecond)
	_, err := step(ctx, s, "runstate/PauseInterval", "runstate/PauseInterval"+answer,
		func(db *Database, now time.Time) (nothing, error) {
			r, err := db.fenced(f, org, id)
			if err != nil {
				return nothing{}, err
			}
			if r.row.State != core.RunPlaced && r.row.State != core.RunRunning {
				return nothing{}, noPlace(r)
			}
			if iv := r.openInterval(); iv != nil {
				end, cause := runstate.PauseEndOf(r.row.State, *iv, db.shards[f.Shard], endedAt, now)
				db.wrote(r.closeInterval(end, cause))
			}
			return nothing{}, nil
		})
	return err
}

// CountTry implements runstate.Store.
func (s *Store) CountTry(ctx context.Context, f core.Fence, org core.OrgID, id core.RunID) (int16, bool, error) {
	out, err := step(ctx, s, "runstate/CountTry", "runstate/CountTry"+answer,
		func(db *Database, _ time.Time) (counted, error) {
			r, err := db.fenced(f, org, id)
			if err != nil {
				return counted{}, err
			}
			if r.row.State == core.RunPlaced {
				return counted{}, fmt.Errorf("%w: the run is %s", runstate.ErrState, r.row.State)
			}
			next, under, spent := runstate.CountedTry(r.row.Tries, r.triedUnder, f.Epoch)
			if next != r.row.Tries {
				db.wrote(1)
				r.lent = r.row.State != core.RunRunning
			}
			r.row.Tries, r.triedUnder = next, under
			return counted{next, spent}, nil
		})
	return out.tries, out.spent, err
}

type counted struct {
	tries int16
	spent bool
}

// ReturnTry implements runstate.Store.
func (s *Store) ReturnTry(ctx context.Context, f core.Fence, org core.OrgID, id core.RunID) error {
	_, err := step(ctx, s, "runstate/ReturnTry", "runstate/ReturnTry"+answer,
		func(db *Database, _ time.Time) (nothing, error) {
			r, err := db.fenced(f, org, id)
			if err != nil {
				return nothing{}, err
			}
			if r.lent && r.triedUnder == f.Epoch && r.row.Tries > 0 {
				r.row.Tries--
				r.lent, r.triedUnder = false, 0
				db.wrote(1)
			}
			return nothing{}, nil
		})
	return err
}

// ClearTries implements runstate.Store.
func (s *Store) ClearTries(ctx context.Context, f core.Fence, org core.OrgID, id core.RunID) error {
	_, err := step(ctx, s, "runstate/ClearTries", "runstate/ClearTries"+answer,
		func(db *Database, _ time.Time) (nothing, error) {
			r, err := db.fenced(f, org, id)
			if err != nil {
				return nothing{}, err
			}
			if r.row.Tries != 0 {
				r.row.Tries, r.lent = 0, false
				db.wrote(1)
			}
			return nothing{}, nil
		})
	return err
}

// NoteSandboxSeconds implements runstate.Store. The call names no sandbox, so a repeat cannot be told apart: it adds at
// most the whole seconds the run has held its place so far, less what is noted already. The number is a note beside the
// held time, and no limit is measured on it.
func (s *Store) NoteSandboxSeconds(ctx context.Context, f core.Fence, org core.OrgID, id core.RunID, seconds int32) error {
	if seconds < 0 {
		return fmt.Errorf("%w: a sandbox was open for less than no time", runstate.ErrInput)
	}
	_, err := step(ctx, s, "runstate/NoteSandboxSeconds", "runstate/NoteSandboxSeconds"+answer,
		func(db *Database, now time.Time) (nothing, error) {
			r, err := db.fenced(f, org, id)
			if err != nil {
				return nothing{}, err
			}
			iv := r.openInterval()
			if iv == nil {
				return nothing{}, noPlace(r)
			}
			held, noted := runstate.IntervalEndAt(iv.StartedAt, now).Sub(iv.StartedAt), int64(0)
			for _, past := range r.intervals {
				held, noted = held+past.Held(), noted+past.SandboxSeconds
			}
			if add := min(int64(seconds), runstate.WholeSeconds(held)-noted); add > 0 {
				iv.SandboxSeconds += add
				db.wrote(1)
			}
			return nothing{}, nil
		})
	return err
}

// NoteSpare implements runstate.Store.
func (s *Store) NoteSpare(ctx context.Context, f core.Fence, org core.OrgID, id core.RunID, note runstate.SpareRecord) error {
	if note.FaultSeconds < 0 {
		return fmt.Errorf("%w: a run lost less than no time", runstate.ErrInput)
	}
	_, err := step(ctx, s, "runstate/NoteSpare", "runstate/NoteSpare"+answer,
		func(db *Database, now time.Time) (nothing, error) {
			r, err := db.fenced(f, org, id)
			if err != nil {
				return nothing{}, err
			}
			iv := r.openInterval()
			if iv == nil {
				return nothing{}, noPlace(r)
			}
			held := runstate.IntervalEndAt(iv.StartedAt, now).Sub(iv.StartedAt)
			for _, past := range r.intervals {
				held += past.Held()
			}
			was := r.row.SpareRecord
			next := runstate.SpareRecord{
				SpareUsed:    true,
				FaultSeconds: max(was.FaultSeconds, min(note.FaultSeconds, runstate.WholeSeconds(held))),
				RedoThrough:  max(was.RedoThrough, note.RedoThrough),
				Repeating:    note.Repeating,
			}
			if next != was {
				r.row.SpareRecord = next
				db.wrote(1)
			}
			return nothing{}, nil
		})
	return err
}

// FaultSeconds implements runstate.Store.
func (s *Store) FaultSeconds(ctx context.Context, org core.OrgID, id core.OrderID) (int64, error) {
	return step(ctx, s, "runstate/FaultSeconds", "runstate/FaultSeconds"+answer,
		func(db *Database, _ time.Time) (int64, error) {
			if db.orders[orderKey{org, id}] == nil {
				return 0, runstate.ErrNotFound
			}
			var sum int64
			for _, r := range db.runs {
				if r.row.Org == org && r.row.Order == id {
					sum += r.row.FaultSeconds
				}
			}
			return sum, nil
		})
}

// noPlace refuses a step that needs an open interval.
func noPlace(r *run) error {
	return fmt.Errorf("%w: the run is %s and holds no place", runstate.ErrState, r.row.State)
}

// belongsTo refuses an order that is not the run's.
func (r *run) belongsTo(id core.OrderID) error {
	if r.row.Order != id {
		return fmt.Errorf("%w: the run is an attempt of another order", runstate.ErrInput)
	}
	return nil
}

// settle notes the journal position and the saved files of a run that stops working. The
// position never goes back: a copy that could not read the journal may know an older one.
// Without new files the last saved ones stay.
func (r *run) settle(epoch core.Epoch, number core.Number, checkpoint string) {
	if epoch > r.row.LastEpoch || epoch == r.row.LastEpoch && number > r.row.LastNumber {
		r.row.LastEpoch, r.row.LastNumber = epoch, number
	}
	if checkpoint != "" {
		r.row.CheckpointRef = checkpoint
	}
}

// endResult reads the result of the transition "end" back from what it wrote, so that a
// repeat gives the answer of the first call.
func (r *run) endResult() runstate.EndResult {
	var last time.Duration
	if n := len(r.intervals); n > 0 && r.intervals[n-1].Cause == core.IntervalEnded {
		last = r.intervals[n-1].Held()
	}
	return runstate.EndResult{
		EndedAt:         r.row.EndedAt,
		IntervalSeconds: runstate.WholeSeconds(last),
		SpentSeconds:    runstate.WholeSeconds(r.order.held(r.row.Attempt)),
		AttemptsUsed:    r.row.Attempt,
	}
}

// setDue notes the next due action of an order. A time without a kind is only a time to
// look at the run again and belongs to the run alone.
func (o *order) setDue(at time.Time, kind core.DueKind) {
	if kind == 0 {
		at = time.Time{}
	}
	o.row.DueAt, o.row.DueKind = at, kind
}

// join adds the flags of a run to those of the order (FG51), and returns the number of rows that it changed.
func (o *order) join(flags runstate.Flags) int64 {
	if o.row.Flags.Holds(flags) {
		return 0
	}
	o.row.Flags = o.row.Flags.Join(flags)
	return 1
}

// waits reports whether an order has a sub-job that is still open (FG49).
func (db *Database) waits(parent *order) bool {
	for _, o := range db.orders {
		if o.row.Org == parent.row.Org && runstate.KeepsWaiting(parent.row.ID, o.row) {
			return true
		}
	}
	return false
}

// lastAttempt returns the number of the newest attempt, or 0.
func (o *order) lastAttempt() int16 {
	if n := len(o.runs); n > 0 {
		return o.runs[n-1].row.Attempt
	}
	return 0
}

// dropOpen takes a run that ended out of the list of its shard.
func (db *Database) dropOpen(r *run) {
	open := db.open[r.row.RunShard]
	if i, found := slices.BinarySearchFunc(open, runstate.RunCursor{Org: r.row.Org, Run: r.row.ID}, compareCursor); found {
		db.open[r.row.RunShard] = slices.Delete(open, i, i+1)
	}
}

// cloneRun copies a row, so that a caller cannot change the store through it.
func cloneRun(row runstate.RunRow) runstate.RunRow {
	row.Manifest, row.JobHandle = bytes.Clone(row.Manifest), bytes.Clone(row.JobHandle)
	return row
}

// cloneOrder copies a row, so that a caller cannot change the store through it.
func cloneOrder(row runstate.OrderRow) runstate.OrderRow {
	row.PrincipalRef, row.Evidence = bytes.Clone(row.PrincipalRef), bytes.Clone(row.Evidence)
	row.DoneParameters, row.Failures, row.Hosts = bytes.Clone(row.DoneParameters), slices.Clone(row.Failures), slices.Clone(row.Hosts)
	return row
}
