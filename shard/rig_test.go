package shard

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/sim/kernel"
)

// rig is one installation in the simulator: a store and the engine copies that use it.
type rig struct {
	w      *kernel.World
	db     *mem.Database
	copies []*member
}

// newRig makes a store with this many shards. Each copy is a group of its own.
func newRig(w *kernel.World, shards uint16) *rig {
	return &rig{w: w, db: mem.New(w.Runtime("store"), shards)}
}

// member is one engine copy of a rig.
type member struct {
	name  string
	rt    core.Runtime
	line  *line
	owner *engine
	k     *Keeper
}

// add makes a copy. It does nothing before its keeper is started.
func (r *rig) add(name string, id core.CopyID, cfg Config) *member {
	rt := r.w.Runtime(name)
	m := &member{name: name, rt: rt}
	m.line = &line{Store: r.db.Connect(rt), rt: rt, calls: map[string]int{}}
	m.owner = &engine{rt: rt, now: r.w.Now, actors: map[core.RunShard]*actor{}, suspended: true}
	cfg.Address, cfg.Zone = name, "zone-1"
	m.k = New(rt, m.line, id, cfg, m.owner)
	m.owner.k = m.k
	r.copies = append(r.copies, m)
	return m
}

// at runs fn at a moment of true time, outside every copy.
func (r *rig) at(t time.Duration, fn func()) { r.w.Runtime("test").After(t, fn) }

// run runs the installation with the invariants that always hold.
func (r *rig) run(t *testing.T, until time.Duration) {
	t.Helper()
	r.guard()
	if err := r.w.Run(until); err != nil {
		t.Fatal(err)
	}
}

// acts reports whether a copy acts as the holder of a shard: it holds the fence and believes
// that its lease is proven. A copy that was killed does nothing.
func (r *rig) acts(m *member, s core.RunShard) (core.Fence, bool) {
	if r.w.Killed(m.name) {
		return core.Fence{}, false
	}
	f, ok := m.k.Fence(s)
	return f, ok && m.k.Valid()
}

// guard sets the invariants of docs/architecture/ownership.md, "The rules a test checks".
func (r *rig) guard() {
	r.w.Check("one holder", func() error {
		for _, row := range r.db.Shards() {
			first := ""
			for _, m := range r.copies {
				f, ok := r.acts(m, row.Shard)
				if !ok {
					continue
				}
				if first != "" {
					return fmt.Errorf("%s and %s act as holder of shard %d", first, m.name, row.Shard)
				}
				first = m.name
				if !row.HeldBy(f) {
					return fmt.Errorf("%s acts under epoch %d of shard %d, which the store has given away at epoch %d",
						m.name, f.Epoch, row.Shard, row.Epoch)
				}
			}
		}
		return nil
	})
	r.w.Check("stop in time", func() error {
		for _, m := range r.copies {
			if m.line.confirmed == nil || r.w.Killed(m.name) || !m.k.Valid() {
				continue
			}
			if since := m.rt.Steady() - *m.line.confirmed; since >= m.k.cfg.StopAfter {
				return fmt.Errorf("%s is still valid %s after it sent its last confirmed renewal", m.name, since)
			}
		}
		return nil
	})
	r.w.Check("one renewal per interval", func() error {
		for _, m := range r.copies {
			most := 1 + int(m.rt.Steady()/defaultRenew)
			if m.line.drained {
				most++
			}
			if n := m.line.calls["RenewLease"]; n > most {
				return fmt.Errorf("%s sent %d renewals in %s", m.name, n, m.rt.Steady())
			}
		}
		return nil
	})
	r.w.Check("promises to the owner", func() error {
		for _, m := range r.copies {
			if m.owner.broken != nil {
				return fmt.Errorf("%s: %w", m.name, m.owner.broken)
			}
		}
		return nil
	})
}

// drain runs Keeper.Drain as a task of the copy and stores what it returned and when.
func (m *member) drain(ctx context.Context, done *ending) {
	m.line.drained = true
	m.rt.Go("drain", func() {
		began := m.rt.Steady()
		err := m.k.Drain(ctx)
		*done = ending{returned: true, err: err, took: m.rt.Steady() - began}
	})
}

type ending struct {
	returned bool
	err      error
	took     time.Duration
}

// line is the way from one copy to the store. It can be slow, and it can lose the request
// or the answer.
type line struct {
	runstate.Store
	rt     core.Runtime
	travel func() time.Duration                    // how long one message is under way; nil: no time
	fail   func(method string, n int) breakage     // what happens to the n-th call of a method, from 1; nil: nothing
	alter  func(a renewal, last time.Time) renewal // changes a confirmed answer; a planted bug

	calls     map[string]int
	told      []runstate.ShardGrant // the grants of every claim whose answer came
	drained   bool
	confirmed *time.Duration // when the last confirmed renewal was sent, on the copy's clock
	until     time.Time      // the end of the lease it gave
}

type breakage int

const (
	works breakage = iota
	requestLost
	answerLost
)

var errLine = errors.New("the line is broken")

type renewal struct{ until, now time.Time }

// over carries one call over the line. On a slow line the message goes on by itself: when the
// caller has given up, the store may still carry the call out.
func over[T any](ctx context.Context, l *line, method string, call func(context.Context) (T, error)) (T, error) {
	var none T
	l.calls[method]++
	broken := works
	if l.fail != nil {
		broken = l.fail(method, l.calls[method])
	}
	send := func(ctx context.Context) (T, error) {
		if broken == requestLost {
			return none, errLine
		}
		v, err := call(ctx)
		if broken == answerLost {
			return none, errLine
		}
		return v, err
	}
	if l.travel == nil {
		return send(ctx)
	}

	type answer struct {
		v   T
		err error
	}
	answers := l.rt.NewQueue(1)
	l.rt.Go("message", func() {
		l.rt.Sleep(l.travel())
		v, err := send(context.WithoutCancel(ctx))
		l.rt.Sleep(l.travel())
		answers.Put(answer{v, err})
	})
	for {
		if a, ok := answers.Take(time.Second); ok {
			return a.(answer).v, a.(answer).err
		}
		if err := ctx.Err(); err != nil {
			return none, err
		}
	}
}

func (l *line) RenewLease(ctx context.Context, in runstate.LeaseInput) (until, now time.Time, err error) {
	sent := l.rt.Steady()
	a, err := over(ctx, l, "RenewLease", func(ctx context.Context) (a renewal, err error) {
		a.until, a.now, err = l.Store.RenewLease(ctx, in)
		return a, err
	})
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if l.alter != nil {
		a = l.alter(a, l.until)
	}
	if l.confirmed == nil || sent > *l.confirmed {
		l.confirmed, l.until = &sent, a.until
	}
	return a.until, a.now, nil
}

func (l *line) ClaimShards(ctx context.Context, id core.CopyID, most int) ([]runstate.ShardGrant, error) {
	grants, err := over(ctx, l, "ClaimShards", func(ctx context.Context) ([]runstate.ShardGrant, error) {
		return l.Store.ClaimShards(ctx, id, most)
	})
	l.told = append(l.told, grants...)
	return grants, err
}

func (l *line) ReleaseShard(ctx context.Context, f core.Fence) error {
	_, err := over(ctx, l, "ReleaseShard", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, l.Store.ReleaseShard(ctx, f)
	})
	return err
}

func (l *line) Leases(ctx context.Context) ([]runstate.Lease, error) {
	return over(ctx, l, "Leases", l.Store.Leases)
}

func (l *line) ShardsOf(ctx context.Context, id core.CopyID) ([]runstate.ShardGrant, uint16, error) {
	type holding struct {
		held   []runstate.ShardGrant
		shards uint16
	}
	h, err := over(ctx, l, "ShardsOf", func(ctx context.Context) (h holding, err error) {
		h.held, h.shards, err = l.Store.ShardsOf(ctx, id)
		return h, err
	})
	return h.held, h.shards, err
}

// HolderOf is for whoever wakes a run. A keeper asks for its own shards only.
func (l *line) HolderOf(context.Context, core.RunShard) (runstate.Lease, core.Epoch, error) {
	panic("a keeper asked who holds a shard")
}

// engine stands in for the engine behind a keeper. Every adopted shard gets one actor that
// makes changes, one after another, for as long as it may.
type engine struct {
	rt     core.Runtime
	k      *Keeper
	now    func() time.Duration
	change func() time.Duration // how long a change takes; nil: 300 ms
	// busy says how much longer a change of a shard goes on after that; nil or 0: no longer.
	busy func(core.RunShard) time.Duration

	runs     int
	perShard int // runs that come with every adopted shard
	memory   float64
	draining bool

	actors    map[core.RunShard]*actor
	suspended bool
	events    []event
	changes   []time.Duration // the true time at which each change began
	cut       int             // changes that lost their fence or the proof of the lease in the middle
	broken    error           // the first promise the keeper did not keep
}

type event struct {
	at       time.Duration // true time
	what     string        // adopt, lose, keep, suspend, resume
	shard    core.RunShard
	grant    runstate.ShardGrant
	previous *runstate.Lease
}

type actor struct {
	fence       core.Fence
	stop, ended bool
	kept        bool // Keep ended the Lose that runs
}

func (e *engine) breaks(format string, args ...any) {
	if e.broken == nil {
		e.broken = fmt.Errorf(format, args...)
	}
}

func (e *engine) Adopt(g runstate.ShardGrant, previous *runstate.Lease) {
	e.events = append(e.events, event{at: e.now(), what: "adopt", shard: g.Shard, grant: g, previous: previous})
	f, held := e.k.Fence(g.Shard)
	switch {
	case !held || f.Epoch != g.Epoch:
		e.breaks("shard %d was adopted without its fence", g.Shard)
	case !e.k.Valid() || e.suspended:
		e.breaks("shard %d was adopted without a proven lease", g.Shard)
	case e.actors[g.Shard] != nil:
		e.breaks("shard %d was adopted while its actors still ran", g.Shard)
	}
	a := &actor{fence: f}
	e.actors[g.Shard] = a
	e.rt.Go("actor", func() { e.act(a) })
}

func (e *engine) act(a *actor) {
	for !a.stop {
		if e.may(a) {
			e.changes = append(e.changes, e.now())
			length := 300 * time.Millisecond
			if e.change != nil {
				length = e.change()
			}
			e.rt.Sleep(length)
			for e.busy != nil {
				more := e.busy(a.fence.Shard)
				if more <= 0 {
					break
				}
				e.rt.Sleep(more)
			}
			if !e.may(a) {
				e.cut++
			}
		}
		e.rt.Sleep(700 * time.Millisecond)
	}
	a.ended = true
}

func (e *engine) may(a *actor) bool {
	f, held := e.k.Fence(a.fence.Shard)
	return held && f == a.fence && e.k.Valid()
}

func (e *engine) Lose(s core.RunShard) bool {
	e.events = append(e.events, event{at: e.now(), what: "lose", shard: s})
	a := e.actors[s]
	if a == nil || a.stop {
		e.breaks("shard %d was lost without being adopted, or twice", s)
		return true
	}
	a.stop = true
	for !a.ended {
		if a.kept {
			a.kept = false
			return false
		}
		e.rt.Sleep(10 * time.Millisecond)
	}
	delete(e.actors, s)
	return true
}

func (e *engine) Keep(s core.RunShard) bool {
	a := e.actors[s]
	if a == nil || !a.stop || a.ended {
		return false
	}
	if !e.k.Valid() {
		e.breaks("shard %d was kept without a proven lease", s)
	}
	e.events = append(e.events, event{at: e.now(), what: "keep", shard: s})
	a.stop, a.kept = false, true
	return true
}

func (e *engine) Suspend(reason string) {
	e.events = append(e.events, event{at: e.now(), what: "suspend"})
	if e.suspended || reason == "" {
		e.breaks("Suspend(%q) of an owner that was suspended: %t", reason, e.suspended)
	}
	e.suspended = true
}

func (e *engine) Resume() {
	e.events = append(e.events, event{at: e.now(), what: "resume"})
	if !e.suspended || !e.k.Valid() {
		e.breaks("Resume without a proven lease, or without a Suspend")
	}
	e.suspended = false
}

func (e *engine) Load() (int, float64, bool) {
	return e.runs + e.perShard*len(e.actors), e.memory, e.draining
}

// all returns the events of one kind.
func (e *engine) all(what string) []event {
	var out []event
	for _, ev := range e.events {
		if ev.what == what {
			out = append(out, ev)
		}
	}
	return out
}
