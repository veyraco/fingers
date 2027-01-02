package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

const (
	pageOfRuns = 500                   // the runs of a shard that are read at once
	leaveLook  = 50 * time.Millisecond // how often Lose and Drain look whether the runs are gone
	leftOver   = 10 * time.Second      // how long after an adoption a run in progress may still be missing here
)

// Engine runs the turns of the runs whose shards its copy holds (FG1, FG7). It implements shard.Owner. All methods may be
// called by several tasks at once.
type Engine struct {
	d   Deps
	c   Config
	h   Hooks
	ids *core.IDSource

	mu        sync.Mutex // guards what follows; never held while something waits
	shards    map[core.RunShard]*shardRuns
	suspended bool
	draining  bool
	stats     Stats

	pools pools // the pool records of moved routes; it has its own lock
}

// shardRuns is a shard of this copy and the runs of it that something is done for.
type shardRuns struct {
	id       core.RunShard
	epoch    core.Epoch
	previous *runstate.Lease
	grant    runstate.ShardGrant
	ctx      context.Context // ends when the shard is lost
	cancel   context.CancelFunc

	adopting bool                 // recovery still works on it
	freed    bool                 // recovery has taken the runs that only have their place from the holder before
	adopted  time.Duration        // when it was through, on the steady clock
	here     map[journal.Ref]bool // while it works: the runs that this copy has worked on since it began
	passed   bool                 // recovery was told that the shard is leaving, so it may have passed over runs
	undone   bool                 // recovery ended while the shard was leaving, so runs may be left for it
	leaving  bool                 // it goes to another copy at the end of the turns
	listed   int                  // the runs that were counted last
	tasks    int                  // that may still write
	actors   map[journal.Ref]*actor
	left     map[journal.Ref]leftRun // runs that ended their work here while the shard was leaving
	visited  map[journal.Ref]int32   // parked runs whose signals wait for a place: up to which one they were read
}

// leftRun is what the copy knows of such a run, for the case that the shard is kept.
type leftRun struct {
	began time.Duration // since when it had its place
}

// New returns the engine of a copy. It begins suspended and without a shard; shard.Keeper gives it both.
func New(d Deps) *Engine {
	e := &Engine{d: d, c: d.Config.withDefaults(), ids: core.NewIDs(d.RT), shards: map[core.RunShard]*shardRuns{}, suspended: true}
	e.d.Model = Idle(d.Model, d.RT, e.c.ModelIdle)
	e.h = d.Hooks.withDefaults(func(r Run) runstate.Store {
		if a, ok := r.(*actor); ok {
			return a.state
		}
		return d.State
	}, core.EntropyOf(d.RT))
	return e
}

func (c Config) withDefaults() Config {
	or(&c.RunCap, 8000)
	or(&c.MemoryCeiling, 0.70)
	or(&c.IdleRelease, time.Minute)
	or(&c.Turns, 200)
	or(&c.NoticeAt, 80)
	or(&c.HoldLongest, 3*time.Minute)
	or(&c.HoldPart, 10)
	or(&c.MemoryWait, 300*time.Millisecond)
	or(&c.LiveFrame, 50*time.Millisecond)
	or(&c.RetryFor, 5*time.Minute)
	or(&c.StopGrace, 2*time.Second)
	or(&c.ModelIdle, modelIdle)
	or(&c.ToolMargin, 30*time.Second)
	or(&c.JournalFor, 30*time.Second)
	or(&c.HandleFor, time.Minute)
	or(&c.UpdateEntries, 100)
	or(&c.ScriptCalls, 200)
	return c
}

// or sets a number that is not set.
func or[T cmp.Ordered](v *T, value T) {
	var zero T
	if *v <= zero {
		*v = value
	}
}

func (e *Engine) count(fn func(*Stats)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	fn(&e.stats)
}

// goes runs fn in a task of its own. A panic in it is counted and goes no further (DV-10).
func (e *Engine) goes(name string, fn func()) {
	e.d.RT.Go(name, func() { e.caught(guarded(func() error { fn(); return nil })) })
}

// caught counts err when it was a panic.
func (e *Engine) caught(err error) {
	if f, ok := errors.AsType[*fault](err); ok {
		e.count(func(s *Stats) { s.Panics, s.LastPanic = s.Panics+1, f.Error()+"\n"+string(f.stack) })
	}
}

// holdsShard reports whether the copy holds a shard under the epoch of s.
func (e *Engine) holdsShard(s *shardRuns) bool {
	f, ok := e.d.Lease.Fence(s.id)
	return ok && f.Epoch == s.epoch
}

func (e *Engine) fence(s *shardRuns) core.Fence {
	return core.Fence{Shard: s.id, Copy: e.d.Copy, Epoch: s.epoch}
}

// Adopt implements shard.Owner. It returns at once: a task of its own lists the runs, lets recovery look after those that
// another copy ran, and starts the others.
func (e *Engine) Adopt(g runstate.ShardGrant, previous *runstate.Lease) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &shardRuns{
		id: g.Shard, epoch: g.Epoch, previous: previous, grant: g, ctx: ctx, cancel: cancel, adopting: true, tasks: 1,
		actors: map[journal.Ref]*actor{}, here: map[journal.Ref]bool{}, visited: map[journal.Ref]int32{},
		left: map[journal.Ref]leftRun{},
	}
	e.mu.Lock()
	e.shards[g.Shard] = s
	e.mu.Unlock()
	e.goes("engine/adopt", func() { e.adopt(s) })
}

// adopt lets recovery look after the runs of a shard. It ends when recovery is through, or when the shard goes away.
func (e *Engine) adopt(s *shardRuns) {
	defer func() {
		e.mu.Lock()
		s.tasks--
		e.mu.Unlock()
	}()
	for try := 0; ; try++ {
		err := guarded(func() error { return e.h.Recovery.Adopt(s.ctx, e, s.grant, s.previous) })
		e.caught(err)
		passed, ends := e.breaksOff(s)
		if ends || err != nil && !e.holdsShard(s) {
			return
		}
		if err == nil && !passed {
			break
		}
		e.d.RT.Sleep(min(pauseTo, pauseFrom<<min(try, 10)))
	}
	e.mu.Lock()
	s.adopting, s.adopted, s.here = false, e.d.RT.Steady(), nil
	e.mu.Unlock()
	_ = e.sweepShard(s.ctx, s) // the next sweep does what this one could not
}

// breaksOff reports whether recovery ends because the shard leaves, and notes it for Keep. Recovery passes over what is left
// then and returns no error, so its answer does not say whether it is through: passed says that it was told so, and has to look
// again when the shard was kept while it still worked.
func (e *Engine) breaksOff(s *shardRuns) (passed, ends bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	passed, s.passed = s.passed, false
	s.undone = s.leaving
	return passed, s.leaving
}

// recoverAgain asks for recovery once more, because an actor found that another copy ran its run and that nobody took it
// over.
func (e *Engine) recoverAgain(s *shardRuns, a *actor) {
	e.mu.Lock()
	again := !s.adopting && !s.leaving
	if again {
		s.adopting, s.here = true, map[journal.Ref]bool{}
		for ref := range s.actors {
			s.here[ref] = ref != a.ref
		}
		s.tasks++
	}
	e.mu.Unlock()
	if again {
		e.goes("engine/adopt", func() { e.adopt(s) })
	}
}

// LeftOver returns the runs of a shard that are in progress and that nobody here works on, in the order of the store: what
// Recovery has to look after. From the first call on, the runs that only have their place start. So before it, Recovery ends
// the held time of the holder before for them; otherwise the time in which nobody ran them would count (FG42).
func (e *Engine) LeftOver(ctx context.Context, id core.RunShard) ([]runstate.RunRow, error) {
	s := e.shard(id)
	if s == nil {
		return nil, ErrLost
	}
	rows, err := e.list(ctx, s)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	s.freed = true
	return slices.DeleteFunc(rows, func(r runstate.RunRow) bool {
		return r.State != core.RunRunning || s.here[journal.Ref{Org: r.Org, Run: r.ID}]
	}), nil
}

// LetGo says whether an earlier call of LeftOver let the runs of a shard that only have their place start. From then on
// such a run can have had its turn and be in progress here, with an interval of this holder.
func (e *Engine) LetGo(id core.RunShard) bool {
	s := e.shard(id)
	if s == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return s.freed
}

// list reads the runs of a shard that need this copy. Load counts them from then on.
func (e *Engine) list(ctx context.Context, s *shardRuns) ([]runstate.RunRow, error) {
	var rows []runstate.RunRow
	var after runstate.RunCursor
	for {
		var page []runstate.RunRow
		err := bounded(e.d.RT, ctx, callFor, func(ctx context.Context) (err error) {
			page, err = e.d.State.RunsOfShard(ctx, e.fence(s), after, pageOfRuns)
			return err
		})
		if errors.Is(err, runstate.ErrFenced) {
			return nil, ErrLost
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows, page...)
		done := len(page) < pageOfRuns
		e.mu.Lock()
		if s.listed = max(s.listed, len(rows)); done {
			s.listed = len(rows)
		}
		e.mu.Unlock()
		if done {
			return rows, nil
		}
		last := &page[len(page)-1]
		after = runstate.RunCursor{Org: last.Org, Run: last.ID}
	}
}

func (e *Engine) shard(id core.RunShard) *shardRuns {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.shards[id]
}

// TakeOver lets a run go on that recovery has looked after (FG30): the open entry of this epoch is written, and every
// call that another copy began has its result or may run again.
func (e *Engine) TakeOver(t Taken) error {
	s := e.shard(t.Row.RunShard)
	if s == nil {
		return ErrLost
	}
	a := newActor(e, s, t.Row, e.fence(s))
	a.taken = &t
	if !e.start(s, a) {
		return ErrLost
	}
	return nil
}

// park parks a run of another copy without going on with it. The time in which nobody ran it is taken out first (FG42).
func (e *Engine) park(ctx context.Context, row runstate.RunRow, previous *runstate.Lease, why core.ParkReason, note string) error {
	s := e.shard(row.RunShard)
	if s == nil {
		return ErrLost
	}
	a := newActor(e, s, row, e.fence(s))
	defer a.halt.close()
	entries, last, err := a.read()
	if err != nil {
		return err
	}
	a.last = last
	if previous != nil && previous.Copy != e.d.Copy {
		ended := previous.RenewedAt
		if n := len(entries); n > 0 && entries[n-1].At.After(ended) {
			ended = entries[n-1].At
		}
		if err := a.state.try(ctx, func(ctx context.Context) error {
			return e.d.State.CrashInterval(ctx, a.fence, runstate.CrashInput{Org: row.Org, Run: row.ID, DeadCopy: previous.Copy, EndedAt: ended})
		}); err != nil {
			return err
		}
	}
	if err := e.h.Lifecycle.Park(ctx, a, why, time.Time{}, note); err != nil {
		return err
	}
	e.count(func(st *Stats) { st.Parked++ })
	return nil
}

// start starts the task of a run, unless there is one or the shard goes away.
func (e *Engine) start(s *shardRuns, a *actor) bool {
	e.mu.Lock()
	ok := e.shards[s.id] == s && !s.leaving && s.actors[a.ref] == nil
	if ok {
		s.actors[a.ref] = a
		s.tasks++
		if left, was := s.left[a.ref]; was {
			delete(s.left, a.ref)
			if a.taken == nil && a.row.State == core.RunRunning {
				a.began = left.began // its interval in the store is still the same one, so its time goes on counting (FG45)
			}
		}
		if s.adopting {
			s.here[a.ref] = true
		}
	}
	e.mu.Unlock()
	if ok {
		e.goes("engine/run", a.life)
	}
	return ok
}

// gone is the last thing the task of a run does.
func (e *Engine) gone(a *actor) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(a.shard.actors, a.ref)
	a.shard.tasks--
	if a.shard.leaving || a.leaves { // Keep can come between the moment at which the run saw it and this one
		a.shard.left[a.ref] = leftRun{began: a.began}
	}
}

// visited notes that the signals of a parked run were looked at, up to this one.
func (e *Engine) visited(s *shardRuns, ref journal.Ref, seq int32) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s.visited[ref] = seq
}

// look reads the row of one run and does what it asks for.
func (e *Engine) look(s *shardRuns, ref journal.Ref) {
	e.goes("engine/look", func() {
		var page []runstate.RunRow
		err := bounded(e.d.RT, s.ctx, callFor, func(ctx context.Context) (err error) {
			page, err = e.d.State.RunsOfShard(ctx, e.fence(s), before(ref), 1)
			return err
		})
		if err == nil && len(page) == 1 && page[0].Org == ref.Org && page[0].ID == ref.Run {
			e.take(s, page[0])
		} // otherwise the next sweep finds it, if there is something to do
	})
}

// before returns the cursor right in front of a run.
func before(ref journal.Ref) runstate.RunCursor {
	c := runstate.RunCursor{Org: ref.Org, Run: ref.Run}
	for i := len(c.Run) - 1; i >= 0; i-- {
		if c.Run[i]--; c.Run[i] != 0xff {
			break
		}
	}
	return c
}

// take does what the row of a run asks for: a run that got its place starts, and signals reach a run that is here. In a shard
// that the copy gives away nothing starts, and signals still reach the runs.
func (e *Engine) take(s *shardRuns, row runstate.RunRow) {
	ref := journal.Ref{Org: row.Org, Run: row.ID}
	e.mu.Lock()
	a := s.actors[ref]
	starts := a == nil && !s.leaving && !e.suspended
	switch row.State {
	case core.RunPlaced:
		starts = starts && (s.freed || !s.adopting) && !e.draining && e.hasRoom()
	case core.RunRunning:
		// It is in progress and not here: recovery has not come to it, or its end could not be written.
		// One that ended its turn here because the shard was leaving goes on at once when the shard was kept.
		_, left := s.left[ref]
		starts = starts && (left || !s.adopting && e.d.RT.Steady()-s.adopted >= leftOver)
	case core.RunParked:
		starts = starts && row.SignalSeq > max(row.SignalApplied, s.visited[ref])
	}
	if starts && row.State != core.RunParked {
		delete(s.visited, ref)
	}
	e.mu.Unlock()
	switch {
	case a != nil:
		a.listen(row.SignalSeq)
	case starts:
		e.start(s, newActor(e, s, row, e.fence(s)))
	}
}

// hasRoom reports whether the copy may start another run (FG48). The caller holds the lock.
func (e *Engine) hasRoom() bool {
	runs := 0
	for _, s := range e.shards {
		runs += len(s.actors)
	}
	return runs < e.c.RunCap && e.memory() <= e.c.MemoryCeiling
}

func (e *Engine) memory() float64 {
	if e.c.Memory == nil {
		return 0
	}
	return e.c.Memory()
}

// Wake says that something happened to a run (FP10). It only looks where the run is: the rest is done by a task, and what
// a lost wake would have brought is found by the next Sweep.
//
// shard is the run shard that the run's row holds, as the caller read it there: the engine never computes it, so a run
// keeps its shard when the number of run shards grows. A wrong shard starts nothing: the run is looked for among the rows
// of that shard only, and the sweep of its holder finds it.
//
// While the copy gives the shard away, a wake for a signal still reaches a run that is here, because a stop must not wait for
// the next holder (GT6). Every other wake gets WakeNotHolder: the copy starts no run of the shard any more.
func (e *Engine) Wake(org core.OrgID, run core.RunID, shard core.RunShard, why WakeReason) WakeStatus {
	s, ref := e.shard(shard), journal.Ref{Org: org, Run: run}
	if s == nil || !e.holdsShard(s) {
		return WakeNotHolder
	}
	e.mu.Lock()
	hears := !s.leaving || why == WakeSignal && s.actors[ref] != nil
	e.mu.Unlock()
	if !hears {
		return WakeNotHolder
	}
	if why != WakeSignal {
		e.mu.Lock()
		draining, room := e.draining, e.hasRoom()
		e.mu.Unlock()
		switch {
		case draining:
			return WakeDraining
		case !room:
			return WakeOverCapacity
		}
	}
	e.look(s, ref)
	return WakeAccepted
}

// Approve gives a yes to a run that keeps its place while it waits (S-101, U18): of a person, or of the host for a call that
// it holds. It reports false when the run does not wait for one of these calls at this moment, when the end of the yes for
// it has come, or when the copy gives the shard away, and the yes is then not used: the run gets it from Lifecycle.Resume.
// After true the call runs here, also when the shard begins to leave at that moment. It does not run when the run has to
// stop or to park first, or when the end of its yes comes before it starts. When a service is away (core.ParkServiceDown),
// the yes comes again from Lifecycle.Resume.
//
// Each yes comes with its end, as from the port (port.Yes, GR667); the zero time says that it has none. The end counts until
// the call is handed to its tool: a yes whose end has come when the last question about the rights of the run is answered
// (Access.StillAllowed) does not count, the run waits for a new yes, and the tool does not start. Of several yeses for the
// call the one that ends first is taken, and the run gets one of them. The end is not written into the journal: a copy that
// takes the run over gets the same yes with the same end from Lifecycle.Resume, so the host stores it before it hands it in.
//
// A yes carries no source, and the engine can add a person to a call that the plan only held. Such a call gets an entry
// port.UpdateRequest and parks with core.ParkApproval, and the host must not give its own yes to it until a person has
// approved it (U18). The entry can be missing: the call names no target, the run has no task, or the write failed. A
// missing entry does not mean that only the host's yes is needed. While the run keeps its place, the host gives its own
// yes only when the engine has written port.UpdateHostHolds for this call since the run got its place last. Otherwise it
// waits until the run has parked and reads the park reason: core.ParkHostHolds allows its own yes, core.ParkApproval
// needs a person first. The host never decides by the text of an entry.
//
// A call that waits because of what an earlier attempt did never waits here: the run parks at once, with
// core.ParkEarlierPayment after a payment, and with core.ParkApproval after another change to the same outside target. A park
// whose runstate.ParkInput.Earlier names rows is answered only by a person, never by a rule, an agent or the host, whatever its
// reason is, and that yes comes through Lifecycle.Resume.
func (e *Engine) Approve(org core.OrgID, run core.RunID, yeses ...port.Yes) bool {
	s, a := e.actorOf(journal.Ref{Org: org, Run: run})
	if a == nil {
		return false
	}
	e.mu.Lock()
	leaving := s.leaving
	e.mu.Unlock()
	return !leaving && a.approved(yeses)
}

// actorOf returns the actor of a run that is here, with the shard it is in; both are nil when the run is not here. An
// actor stands in the shard that its row names, so no shard is computed from the run id.
func (e *Engine) actorOf(ref journal.Ref) (*shardRuns, *actor) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range e.shards {
		if a := s.actors[ref]; a != nil {
			return s, a
		}
	}
	return nil, nil
}

// held returns the shards of the copy in the order of their numbers, so that a schedule can be repeated.
func (e *Engine) held() []*shardRuns {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]*shardRuns, 0, len(e.shards))
	for _, s := range e.shards {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b *shardRuns) int { return cmp.Compare(a.id, b.id) })
	return out
}

// Sweep looks through the runs of all shards (FP10). Somebody calls it once a second, one call at a time: it finds what no
// wake told about, and lets runs that wait for long give up memory when it is short. A shard that the copy gives away is
// looked through as well: the runs that are still here hear of a stop within a second (GT6), and take starts none.
func (e *Engine) Sweep(ctx context.Context) error {
	var first error
	for _, s := range e.held() {
		if err := e.sweepShard(ctx, s); err != nil && !errors.Is(err, ErrLost) && first == nil {
			first = err
		}
	}
	if e.memory() > e.c.MemoryCeiling {
		for _, a := range e.actors() {
			a.dropPieces(e.c.IdleRelease)
		}
	}
	return first
}

func (e *Engine) sweepShard(ctx context.Context, s *shardRuns) error {
	rows, err := e.list(ctx, s)
	if err != nil {
		return err
	}
	for _, row := range rows {
		e.take(s, row)
	}
	return nil
}

// actors returns the runs that are here, in a fixed order.
func (e *Engine) actors() []*actor {
	var out []*actor
	for _, s := range e.held() {
		e.mu.Lock()
		from := len(out)
		for _, a := range s.actors {
			out = append(out, a)
		}
		e.mu.Unlock()
		slices.SortFunc(out[from:], func(a, b *actor) int {
			return cmp.Or(bytes.Compare(a.ref.Org[:], b.ref.Org[:]), bytes.Compare(a.ref.Run[:], b.ref.Run[:]))
		})
	}
	return out
}

func (e *Engine) leaves(s *shardRuns) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return s.leaving
}

// Leaving reports whether a shard goes to another copy, or is not here. Recovery finishes what it is in the middle of and
// takes no other run over.
func (e *Engine) Leaving(id core.RunShard) bool {
	s := e.shard(id)
	if s == nil {
		return true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if s.leaving && s.adopting {
		s.passed = true
	}
	return s.leaving
}

// Lose implements shard.Owner. In a planned hand-over the runs end their turn, with the call they are in the middle of;
// when the copy does not hold the shard any more, they stop before their next write. One wait does not let its turn end: a
// question about the rights of a run that is still open at the first look (250 ms) ends with ErrLost, inside a turn too
// (askRights). It returns false when Keep came first.
func (e *Engine) Lose(id core.RunShard) (gone bool) {
	s := e.shard(id)
	if s == nil {
		return true
	}
	e.mu.Lock()
	s.leaving = true
	e.mu.Unlock()
	for _, a := range e.actors() {
		if a.shard == s {
			a.bell.Put(nil)
		}
	}
	for {
		if !e.holdsShard(s) {
			s.cancel()
			for _, a := range e.actors() {
				if a.shard == s {
					a.halt.set(byLoss)
				}
			}
		}
		e.mu.Lock()
		kept, left := !s.leaving, s.tasks
		if !kept && left == 0 && e.shards[id] == s {
			delete(e.shards, id)
		}
		e.mu.Unlock()
		if kept {
			return false
		}
		if left == 0 {
			s.cancel()
			return true
		}
		e.d.RT.Sleep(leaveLook)
	}
}

// Keep implements shard.Owner. The lock decides between it and the end of Lose. The runs that still work take their next turn
// here. Those that ended their turn for the hand-over, and whatever came for a run in the meantime, are found by a look through
// the shard at once, or by the next Sweep.
func (e *Engine) Keep(id core.RunShard) bool {
	e.mu.Lock()
	s := e.shards[id]
	kept := s != nil && s.leaving && s.tasks > 0
	again := false
	if kept {
		s.leaving = false
		if again = s.undone; again {
			s.undone = false
			s.tasks++
		}
	}
	e.mu.Unlock()
	if again {
		e.goes("engine/adopt", func() { e.adopt(s) })
	}
	if kept {
		e.goes("engine/keep", func() { _ = e.sweepShard(s.ctx, s) })
	}
	return kept
}

// Suspend implements shard.Owner. The runs ask the lease themselves before a model call and before a change; here only no
// run starts any more.
func (e *Engine) Suspend(string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.suspended = true
}

// Resume implements shard.Owner.
func (e *Engine) Resume() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.suspended = false
}

// Load implements shard.Owner.
func (e *Engine) Load() (runs int, memoryFraction float64, draining bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.runs(), e.memory(), e.draining
}

// runs counts the runs of all shards. The caller holds the lock.
func (e *Engine) runs() int {
	n := 0
	for _, s := range e.shards {
		n += max(s.listed, len(s.actors))
	}
	return n
}

// Drain lets the copy take no new work, and returns when every shard is given away or ctx is over. The runs that are here
// go on, new turns included, until shard.Keeper.Drain gives their shard away; call both at the same time.
func (e *Engine) Drain(ctx context.Context) error {
	e.mu.Lock()
	e.draining = true
	e.mu.Unlock()
	for {
		if len(e.held()) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		e.d.RT.Sleep(leaveLook)
	}
}

// Stats returns what the engine counts about itself (FG53).
func (e *Engine) Stats() Stats {
	phases := map[string]int{}
	for _, a := range e.actors() {
		phases[a.loop.phase().String()]++
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.stats
	out.Shards, out.Runs, out.Phases, out.Draining = len(e.shards), e.runs(), phases, e.draining
	return out
}
