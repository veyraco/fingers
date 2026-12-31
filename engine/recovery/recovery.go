// Package recovery takes over the runs of a shard that another engine copy held (FG30, FG42, FG59). It is the hook
// engine.Recovery.
//
// The files:
//
//	recovery.go    what the package works with, and the takeover of one shard
//	run.go         what is done for one run, in its order
//	restart.go     a run whose journal has lost entries: its attempt ends, and the life cycle decides about the next one
//	held.go        a run while recovery looks after it, as the life cycle sees it, and the writer of its journal
//	line.go        whose turn it is, and how fast models are asked again
//
// Three fences together make a copy harmless that lost its shard and does not know it yet: the run store refuses its
// change rows, the owner of a tool refuses its keys once they are closed, and the epoch rule of the journal leaves its late
// entries out. No clock is among them.
//
// Invariants:
//
//   - A run is handed to the engine only when its journal has the open entry of the new epoch, and that entry names the
//     last entry that counts. What the old holder writes later changes nothing for the run.
//   - The held time of the holder before ends before anything else is written for the run, and the next stretch begins at
//     that moment. The time in between belongs to nobody (FG42).
//   - A run whose journal ends with a park or a close entry is asked about at the life cycle first (Lifecycle.Settle). When
//     that settles it, the run is not handed to the engine.
//   - The owner of a call whose answer is in no journal is asked to close its key before the run goes on. When it gives no
//     answer, the run goes on only if the change may be repeated; any other run is treated as one whose journal has lost
//     entries, and the change counts as unknown. The tool gateway is never asked about the key of a call whose row says that
//     it works in the sandbox, and such a call alone does not keep the run from going on. The rule stands in
//     engine/internal/unanswered, and the engine follows it for every run that it takes up, also one that was parked.
//   - The engine closes the keys of the answered turn, because only it can add their results to the conversation
//     (engine/actor.go, reconcile).
//   - A run whose journal has lost entries never goes on and never begins again under its own id: the calls of its next
//     attempt are compared with its change rows, its own would not be (FG58).
//   - Runs that a person waits for come first, then ordered work, then background work (FG44), over all shards that the copy
//     takes over at the same time.
//   - After a takeover all copies together ask models again for at most Config.AsksPerSecond runs a second (FG30).
//   - At most Config.AtOnce journals are in memory here.
//   - What goes wrong with one run holds no other run up, but for the runs that are taken up alone.
//   - After a takeover, and only then, a run is counted in the run store before its journal is read (CountTry). A run with
//     runstate.AloneFrom takeovers or more is taken up after all others, one at a time on a copy, and the next one begins
//     when it has got further, has parked or has ended, at the latest after aloneFor. A run with as many that gets its place
//     is begun by the engine in the same line (Alone), and is not counted for that. A run that waits for its turn has no open
//     interval: the wait is nobody's time (FG42), and a new interval opens when the turn comes. A run that stands at
//     runstate.MaxTries parks with core.ParkNoProgress by its row alone: its journal is not read, and its rows stay as they
//     are.
package recovery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

const (
	pageOfRuns = 500                    // the runs of a shard that are read at once
	callFor    = 10 * time.Second       // the longest one try may take
	pauseFrom  = 100 * time.Millisecond // the first wait between two tries; each next one is twice as long
	pauseTo    = 2 * time.Second
	closeTries = 3 // how often the tool gateway is asked for the plan or the fate of a call
	runTries   = 5 // how often one run is looked after before the others stop waiting for it
	lookAgain  = 250 * time.Millisecond
	aloneFor   = 5 * time.Minute // the longest a run that is taken up alone keeps the next one waiting (estimate)
)

// ErrJournalLost is why an attempt ends whose journal has lost entries that were confirmed (FG16, FG58). The life cycle
// gets it as the cause.
var ErrJournalLost = errors.New("recovery: the journal of the run has lost entries")

// errJournal means that the journal did not answer for as long as it is asked. The run parks without an entry.
var errJournal = errors.New("recovery: the journal does not answer")

// Deps is what recovery works with (FG30). All fields are needed, except Config.
type Deps struct {
	RT      core.Runtime
	Copy    core.CopyID
	Lease   engine.LeaseView
	Journal journal.Store
	Signals journal.Signals
	Sealer  journal.Sealer
	State   runstate.Store
	Tools   port.ToolGateway
	// Lifecycle is that of the engine. Settle, Park and Fail are used; the run that the last two get has no conversation, only
	// its row, its context, its journal and its totals.
	Lifecycle engine.Lifecycle
	Config    Config
}

// Config holds the numbers of recovery (FG30). A number that is zero takes the default named beside it.
type Config struct {
	// AsksPerSecond is for how many runs a second all copies of the cell together ask a model again after a takeover:
	// 1,000. Each copy takes its part of it.
	AsksPerSecond int
	AtOnce        int           // 32: how many runs a copy looks after at the same time; each has its journal in memory
	JournalFor    time.Duration // 30 s: how long a journal is asked again before the run parks
}

// Stats is what recovery reports about itself (FG53). The counters rise for the life of the value.
type Stats struct {
	TakenOver uint64 // runs that went on here
	Settled   uint64 // runs that had parked or ended already
	Restarted uint64 // attempts that ended because their journal had lost entries
	Parked    uint64 // runs whose journal did not answer
	LeftOver  uint64 // runs that could not be looked after; the engine asks for them again
	Panics    uint64
	// NoProgress counts the runs that parked with core.ParkNoProgress. The fault is ours, so the host makes an alarm of it.
	NoProgress uint64
	// NoHandle counts the runs that recovery parked with core.ParkHandleUnavailable.
	NoHandle  uint64
	LastPanic string // the last one, with its stack
	Waiting   int    // runs whose turn has not come
}

// Recovery takes over the runs of one engine copy (FG30). It implements engine.Recovery, for any number of shards at the
// same time.
type Recovery struct {
	d     Deps
	line  line
	alone line // the runs that are taken up one at a time
	pace  pace

	mu     sync.Mutex // never held while something waits
	stats  Stats
	silent silence
}

// silence is a stretch of time in which no journal answered, on the steady clock.
type silence struct {
	on         bool
	from, last time.Duration // the first and the last try in it
}

var _ engine.Recovery = (*Recovery)(nil)

// New returns the recovery of a copy, for engine.Hooks.
func New(d Deps) *Recovery {
	c := &d.Config
	c.AsksPerSecond = cmp.Or(max(c.AsksPerSecond, 0), 1000)
	c.AtOnce = cmp.Or(max(c.AtOnce, 0), 32)
	c.JournalFor = cmp.Or(max(c.JournalFor, 0), 30*time.Second)
	r := &Recovery{d: d}
	broke := func(what string) {
		r.count(func(s *Stats) { s.Panics, s.LastPanic = s.Panics+1, what })
	}
	r.line = line{rt: d.RT, size: c.AtOnce, broke: broke}
	r.alone = line{rt: d.RT, size: 1, broke: broke}
	r.pace = pace{rt: d.RT, perSecond: c.AsksPerSecond, copies: 1}
	return r
}

// Stats returns what recovery counts about itself (FG53).
func (r *Recovery) Stats() Stats {
	r.mu.Lock()
	out := r.stats
	r.mu.Unlock()
	out.Waiting = r.line.length() + r.alone.length()
	return out
}

func (r *Recovery) count(fn func(*Stats)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn(&r.stats)
}

// takeover is the work on one shard.
type takeover struct {
	r     *Recovery
	ctx   context.Context // ends when the shard is lost
	e     *engine.Engine
	grant runstate.ShardGrant
	f     core.Fence
	sign  time.Time // the last sign of life of the holder before, apart from the journals; the time of its release
}

// Adopt implements engine.Recovery. First the held time of the runs that only have their place is taken from the holder
// before: Engine.LeftOver lets the engine start them. Then every run in progress is looked after.
//
// It returns an error only when the runs cannot be listed, or when the shard is lost. A run that cannot be looked after
// stays in progress, and the engine asks for it again.
func (r *Recovery) Adopt(ctx context.Context, e *engine.Engine, g runstate.ShardGrant, previous *runstate.Lease) error {
	t := &takeover{r: r, ctx: ctx, e: e, grant: g, f: core.Fence{Shard: g.Shard, Copy: r.d.Copy, Epoch: g.Epoch}, sign: g.ReleasedAt}
	if g.Takeover() {
		t.sign = time.Unix(0, 0) // nobody knows that the holder before ever renewed, so nothing is counted for it
		if previous != nil && !previous.RenewedAt.IsZero() {
			t.sign = previous.RenewedAt
		}
	}
	if err := t.countCopies(); err != nil {
		return err
	}
	// Adopt runs again when it failed. Once the runs that only have their place may start, the interval of one of them can
	// be the one that this holder opened, and nothing would open another: those that wait for their turn are left as they
	// are, and pause themselves before they are begun.
	letGo := e.LetGo(g.Shard)
	placed, err := t.placed()
	if err != nil {
		return err
	}
	r.line.each(len(placed), func(int) core.Priority { return first }, func(i int) {
		if placed[i].Tries >= runstate.AloneFrom { // it waits for its turn (Alone): CrashInterval would open an interval
			if !letGo {
				t.pauseInterval(placed[i])
			}
		} else {
			t.free(placed[i])
		}
	})
	rows, err := e.LeftOver(ctx, g.Shard)
	if err != nil {
		return err
	}
	// Only the order says who waits for a run, so the orders are read before the first run is looked after.
	turns := make([]core.Priority, len(rows))
	r.line.each(len(rows), func(int) core.Priority { return first }, func(i int) {
		turns[i] = core.PriorityBackground
		if order, err := t.order(&rows[i]); err == nil {
			turns[i] = cmp.Or(order.Priority, core.PriorityBackground)
		}
	})
	var together, alone []int
	for i := range rows {
		if rows[i].Tries >= runstate.AloneFrom {
			alone = append(alone, i)
		} else {
			together = append(together, i)
		}
	}
	// The runs that wait for their turn hold no interval meanwhile (FG42): closed before anything else is looked after, so
	// that a death of this copy finds none open.
	r.line.each(len(alone), func(int) core.Priority { return first }, func(i int) { t.pauseInterval(rows[alone[i]]) })
	r.line.each(len(together), func(i int) core.Priority { return turns[together[i]] }, func(i int) { t.look(rows[together[i]]) })
	r.alone.each(len(alone), func(i int) core.Priority { return aloneTurn(rows[alone[i]].Tries, turns[alone[i]]) },
		func(i int) { t.lookAlone(rows[alone[i]]) })
	return t.holds()
}

// placed lists the runs that have their place and were not begun. Nothing was done for them, but the clock of the holder
// before runs for them. A shard that nobody held before has none.
func (t *takeover) placed() ([]runstate.RunRow, error) {
	var out []runstate.RunRow
	var after runstate.RunCursor
	for more := !t.grant.Previous.IsZero(); more; {
		var page []runstate.RunRow
		if err := t.write(func(ctx context.Context) (err error) {
			page, err = t.r.d.State.RunsOfShard(ctx, t.f, after, pageOfRuns)
			return err
		}); err != nil {
			return nil, err
		}
		for _, row := range page {
			if row.State == core.RunPlaced {
				out = append(out, row)
			}
		}
		if more = len(page) == pageOfRuns; more {
			after = runstate.RunCursor{Org: page[len(page)-1].Org, Run: page[len(page)-1].ID}
		}
	}
	return out, nil
}

// free takes the held time of a run that was not begun from the holder before.
func (t *takeover) free(row runstate.RunRow) { _ = t.closeInterval(&row, nil) } // it fails only with the shard

// pauseInterval closes the held time of a run that waits for its turn among the runs that are taken up alone, and opens
// none. It ends at the last renewal of the holder before; an entry of the journal that is a few seconds newer is not looked
// at, and those seconds are Veyra's. It fails only with the shard.
func (t *takeover) pauseInterval(row runstate.RunRow) {
	if t.grant.Previous.IsZero() {
		return
	}
	_ = t.write(func(ctx context.Context) error {
		err := t.r.d.State.PauseInterval(ctx, t.f, row.Org, row.ID, t.sign)
		if errors.Is(err, runstate.ErrState) || errors.Is(err, runstate.ErrNotFound) {
			return nil // the run has no place any more
		}
		return err
	})
}

// countCopies learns how many copies share the rate at which models are asked again: those that lived when the shard was
// taken and are not on their way out.
func (t *takeover) countCopies() error {
	if t.grant.Previous.IsZero() {
		return nil
	}
	var leases []runstate.Lease
	if err := t.write(func(ctx context.Context) (err error) {
		leases, err = t.r.d.State.Leases(ctx)
		return err
	}); err != nil {
		return err
	}
	copies := 0
	for i := range leases {
		if !leases[i].Draining && !runstate.LeaseOver(leases[i].Until, t.grant.TakenAt) {
			copies++
		}
	}
	t.r.pace.share(copies)
	return nil
}

// holds returns engine.ErrLost when the copy does not hold the shard any more under the epoch of the grant.
func (t *takeover) holds() error {
	if f, ok := t.r.d.Lease.Fence(t.f.Shard); !ok || f.Epoch != t.f.Epoch || t.ctx.Err() != nil {
		return engine.ErrLost
	}
	return nil
}

func (t *takeover) leaving() bool { return t.e.Leaving(t.f.Shard) }

// pause waits before the next try. It ends with a loss.
func (t *takeover) pause(try int) error {
	if err := t.holds(); err != nil {
		return err
	}
	t.r.d.RT.Sleep(min(pauseFrom<<min(try, 10), pauseTo))
	return t.holds()
}

// once calls fn at a point that can fail, with a context that ends after callFor.
func (t *takeover) once(point string, fn func(ctx context.Context) error) error {
	if err := core.PointErr(t.r.d.RT, point); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	defer t.r.d.RT.After(callFor, cancel)()
	return fn(ctx)
}

// write calls the run store until it has answered, or until the shard is lost: what stands in the rows must be true before
// the run goes on, and nobody else may write it. The refusals of the store are answers. The reads go the same way.
func (t *takeover) write(fn func(ctx context.Context) error) error {
	for try := 0; ; try++ {
		err := t.once("recovery/state", fn)
		switch {
		case errors.Is(err, runstate.ErrFenced):
			return fmt.Errorf("%w: %w", engine.ErrLost, err)
		case err == nil, errors.Is(err, runstate.ErrInput), errors.Is(err, runstate.ErrState), errors.Is(err, runstate.ErrNotFound):
			return err
		}
		if err := t.pause(try); err != nil {
			return err
		}
	}
}

// ask calls a journal, or what belongs to it, until it answers. After Config.JournalFor it gives up with errJournal, and at
// once when no journal has answered anybody here for that long: thousands of runs must not wait one after the other. final
// says which errors are answers.
func (t *takeover) ask(point string, fn func(ctx context.Context) error, final ...error) error {
	r := t.r
	until := r.d.RT.Steady() + r.d.Config.JournalFor
	for try := 0; ; try++ {
		err := t.once(point, fn)
		answered := err == nil
		for _, f := range final {
			answered = answered || errors.Is(err, f)
		}
		if silent := r.heard(answered); answered {
			return err
		} else if silent >= r.d.Config.JournalFor || r.d.RT.Steady() >= until || t.leaving() {
			if lost := t.holds(); lost != nil {
				return lost
			}
			return fmt.Errorf("%w: %w", errJournal, err)
		}
		if err := t.pause(try); err != nil {
			return err
		}
	}
}

// heard notes whether a journal answered, and returns for how long none has.
func (r *Recovery) heard(answered bool) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	now, s := r.d.RT.Steady(), &r.silent
	if !s.on || now-s.last > 2*callFor { // nobody asked in the meantime, so nobody knows how it was
		s.from = now
	}
	s.on, s.last = !answered, now
	return now - s.from
}

func (t *takeover) order(row *runstate.RunRow) (o runstate.OrderRow, err error) {
	err = t.write(func(ctx context.Context) error {
		o, err = t.r.d.State.Order(ctx, row.Org, row.Order)
		return err
	})
	return o, err
}

// line returns the line of a run of an order.
func (t *takeover) line(row *runstate.RunRow, of runstate.OrderRow) (line core.RunLine, err error) {
	err = t.write(func(ctx context.Context) error {
		line, err = runstate.LineOf(row.ID, of, func(id core.OrderID) (runstate.OrderRow, error) {
			return t.r.d.State.Order(ctx, row.Org, id)
		})
		return err
	})
	return line, err
}

// closeInterval ends the held time of the holder before and begins that of this copy (FG42). After a hand-over it ended with
// the release; after a takeover with the last sign of life, which is the last entry of the journal or the last renewal. It is
// done once per epoch, whoever asks for it again.
func (t *takeover) closeInterval(row *runstate.RunRow, entries []journal.Entry) error {
	if t.grant.Previous.IsZero() {
		return nil
	}
	in := runstate.CrashInput{Org: row.Org, Run: row.ID, DeadCopy: t.grant.Previous, EndedAt: t.sign}
	if n := len(entries); t.grant.Takeover() && n > 0 && entries[n-1].At.After(in.EndedAt) {
		in.EndedAt = entries[n-1].At
	}
	err := t.write(func(ctx context.Context) error { return t.r.d.State.CrashInterval(ctx, t.f, in) })
	if errors.Is(err, runstate.ErrState) || errors.Is(err, runstate.ErrNotFound) {
		return nil // the run has no place any more
	}
	return err
}
