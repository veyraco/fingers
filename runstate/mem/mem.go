// Package mem is the run store in memory: runstate.Store with the same rules as a store on
// a database, for the simulator, for tests and for a single process that needs no database
// (FG28, FG29, FG33).
//
// It is also the specification a store on a database is compared with. What a statement
// does under an old epoch, twice, or in a state that does not allow it, is decided by
// runstate/rules.go and shown here.
//
// A Database is the store itself, with its own clock. Every engine copy talks to it through
// a Store of its own, made by Connect. Each call is one atomic step: it does all of its work
// or none. The runtime of the caller is asked for a fault at two points of each call, both
// outside the step:
//
//	runstate/<Method>          before the step: a copy that dies here has written nothing
//	runstate/<Method>/answer   after the step: a copy that dies here has written, and does
//	                           not know it
//
// The methods of Database stand in for the platform around the engine: they take orders in,
// give runs a place, count signals and let a test look inside.
package mem

import (
	"context"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// answer ends the name of the point after a step.
const answer = "/answer"

// orderKey names an order. The organization is part of every key: no lookup crosses it.
type orderKey struct {
	org core.OrgID
	id  core.OrderID
}

// runKey names a run.
type runKey struct {
	org core.OrgID
	id  core.RunID
}

// order is one order with everything that hangs on it.
type order struct {
	row     runstate.OrderRow
	runs    []*run                // by attempt
	changes []*runstate.ChangeRow // oldest first, over all attempts
}

// run is one run with its held time.
type run struct {
	row        runstate.RunRow
	order      *order
	intervals  []runstate.IntervalRow // by segment; only the last one can be open
	triedUnder core.Epoch             // the epoch under which row.Tries was raised last
	lent       bool                   // that addition was for a reading, which ReturnTry may take back
	noHandle   error                  // why the handle cannot be opened (Database.SetHandleFault); nil: it can
}

// Database is the state all engine copies share (FG28, FG29). It is safe for use by any
// number of tasks. It never waits while it holds its lock.
type Database struct {
	clock  core.Clock
	base   time.Time     // the store's time when it was made
	steady time.Duration // the steady clock at that moment

	mu        sync.Mutex
	shards    []runstate.ShardRow // by number
	open      [][]*run            // per shard the runs that have not ended, by organization and id
	leases    map[core.CopyID]*runstate.Lease
	orders    map[orderKey]*order
	runs      map[runKey]*run
	trees     map[orderKey][]*runstate.ChangeRow   // by root order, oldest first
	changes   map[core.ToolKey]*runstate.ChangeRow // the key holds the organization
	primaryAt time.Time                            // when the store last changed its place; zero = never
	writes    Writes
}

// New returns an empty store with a fixed number of run shards, all of them free (FG29).
// The store's time begins at the wall clock time of clock and from then on follows its
// steady clock, so that it never goes back. New panics on zero shards, as core.ShardOf does.
func New(clock core.Clock, shards uint16) *Database {
	if shards == 0 {
		panic("runstate/mem: a store needs at least one run shard")
	}
	db := &Database{
		clock:   clock,
		base:    clock.Now().Round(0).UTC(),
		steady:  clock.Steady(),
		shards:  make([]runstate.ShardRow, shards),
		open:    make([][]*run, shards),
		leases:  map[core.CopyID]*runstate.Lease{},
		orders:  map[orderKey]*order{},
		runs:    map[runKey]*run{},
		trees:   map[orderKey][]*runstate.ChangeRow{},
		changes: map[core.ToolKey]*runstate.ChangeRow{},
	}
	for i := range db.shards {
		db.shards[i].Shard = core.RunShard(i)
	}
	return db
}

// Now returns the store's time, in the precision a database keeps: microseconds. Leases, due
// times and held time are measured on it.
func (db *Database) Now() time.Time {
	return db.base.Add(db.clock.Steady() - db.steady).Truncate(time.Microsecond)
}

// Connect returns the store as one engine copy sees it (FG33). rt is the runtime of that
// copy: its points are where the simulator can kill, freeze or delay the copy.
func (db *Database) Connect(rt core.Runtime) *Store { return &Store{db: db, rt: rt} }

// Store is the connection of one engine copy to a Database. It implements runstate.Store
// and is safe for use by any number of tasks.
type Store struct {
	db *Database
	rt core.Runtime
}

var _ runstate.Store = (*Store)(nil)

// step runs one atomic step between its two points. A call whose context is done before the
// step writes nothing; when it is done only after the step, the write stands and the caller
// learns no more than that it does not know.
func step[T any](ctx context.Context, s *Store, before, after string, fn func(db *Database, now time.Time) (T, error)) (T, error) {
	var none T
	s.rt.Point(before)
	if err := ctx.Err(); err != nil {
		return none, err
	}
	v, err := locked(s.db, fn)
	s.rt.Point(after)
	if err := ctx.Err(); err != nil {
		return none, err
	}
	return v, err
}

// locked runs fn alone. fn checks everything before it writes anything.
func locked[T any](db *Database, fn func(db *Database, now time.Time) (T, error)) (T, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return fn(db, db.Now())
}

// nothing is the result of a step that returns only an error.
type nothing = struct{}

// holds reports whether the fence holds (FG29, FG33).
func (db *Database) holds(f core.Fence) bool {
	return int(f.Shard) < len(db.shards) && db.shards[f.Shard].HeldBy(f)
}

// fenced returns a run the fence covers. The fence is looked at first: a copy that lost its
// shard learns that and nothing else. A fence for another shard than the run's covers
// nothing either.
func (db *Database) fenced(f core.Fence, org core.OrgID, id core.RunID) (*run, error) {
	if !db.holds(f) {
		return nil, runstate.ErrFenced
	}
	r := db.runs[runKey{org, id}]
	if r == nil {
		return nil, runstate.ErrNotFound
	}
	if r.row.RunShard != f.Shard {
		return nil, runstate.ErrFenced
	}
	return r, nil
}

// openInterval returns the open interval of a run, or nil.
func (r *run) openInterval() *runstate.IntervalRow {
	if n := len(r.intervals); n > 0 && r.intervals[n-1].Open() {
		return &r.intervals[n-1]
	}
	return nil
}

// closeInterval closes the open interval, when there is one, and returns the number of rows
// it wrote.
func (r *run) closeInterval(end time.Time, cause core.IntervalEnd) int64 {
	iv := r.openInterval()
	if iv == nil {
		return 0
	}
	iv.EndedAt, iv.Cause = end, cause
	return 1
}

// startInterval opens the next segment.
func (r *run) startInterval(at time.Time, holder core.CopyID) {
	r.intervals = append(r.intervals, runstate.IntervalRow{
		Attempt:   r.row.Attempt,
		Segment:   int16(len(r.intervals) + 1),
		StartedAt: at,
		Copy:      holder,
	})
}

// held returns the closed held time of the attempts of an order up to and including one
// attempt.
func (o *order) held(attempt int16) time.Duration {
	var sum time.Duration
	for _, r := range o.runs {
		if r.row.Attempt > attempt {
			break
		}
		for _, iv := range r.intervals {
			sum += iv.Held()
		}
	}
	return sum
}
