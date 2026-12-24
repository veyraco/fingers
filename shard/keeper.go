package shard

import (
	"context"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// The defaults of Config.
const (
	defaultRenew         = 3 * time.Second
	defaultStopAfter     = 7 * time.Second
	defaultLease         = 10 * time.Second
	defaultPlanRuns      = 5000
	defaultMemoryCeiling = 0.70
)

// keptTakeovers is how many takeovers a Snapshot lists.
const keptTakeovers = 32

// never is a moment of the steady clock that does not come.
const never = time.Duration(math.MaxInt64)

// The reasons an owner is given for a Suspend.
const (
	reasonNoRenewal = "no renewal of the lease was confirmed in time"
	reasonLapsed    = "the lease was over for a while; the shards are being checked"
	reasonClosed    = "the copy has given up its lease"
)

// Keeper holds the lease and the shards of one engine copy (FG29). Its methods are safe for
// use by any number of tasks.
//
// One task, the loop, decides everything and calls the owner. It never waits for the store:
// every call of the store runs in a task of its own and posts what it learned back to the
// loop. So a call that hangs delays no renewal.
type Keeper struct {
	rt    core.Runtime
	st    runstate.Store
	self  core.CopyID
	cfg   Config
	owner Owner
	bell  core.Queue // wakes the loop; the values mean nothing

	mu      sync.Mutex // never held during a call of the store, the owner or the runtime's waits
	started bool
	closed  bool  // the copy acts no more, for good
	result  error // what Drain returns once closed is set
	inbox   []func()
	report  Snapshot // the counters; the other fields are filled in by Snapshot
	held    map[core.RunShard]core.Epoch

	// The proof of the lease. The loop alone writes these two.
	deadline time.Duration // the steady time at which the last confirmed renewal stops counting
	unproven bool          // the lease was over between two renewals, or was never checked: somebody may hold our shards

	// The rest belongs to the loop.

	active   bool // the owner was told to Resume
	draining bool

	renewAt   time.Duration // when the next renewal goes out
	sent      time.Duration // when the last confirmed renewal was sent
	until     time.Time     // the end of the lease it gave, on the store's clock
	storeTime time.Time     // the store's time in its answer ...
	storeSeen time.Duration // ... and when the answer came
	lapses    int           // how often the lease was found to have been over

	shards  int           // the number of run shards of the installation; 0 until the first check
	round   *round        // the round at the store that runs now, or nil
	roundAt time.Duration // when the next one is due

	doubt      bool // a claim may have been carried out without our knowing
	doubtUntil time.Duration

	waiting map[core.RunShard]adoption   // shards of ours the owner does not have yet
	leaving map[core.RunShard]core.Epoch // shards whose Lose or release still runs

	backAt map[core.RunShard]time.Duration // when a hand-over that only evens out the load is taken back
	kept   map[core.RunShard]time.Duration // until when a shard whose hand-over was taken back is not chosen again

	giveAt     time.Duration // from when on a copy that leaves gives its shards away; never while the others do not know
	askedAlone bool          // whether Drain has asked if another copy can take the shards

	lookUntil time.Duration // how long a copy below its part looks often; 0 before the first look
}

// adoption is what Adopt will be called with.
type adoption struct {
	grant    runstate.ShardGrant
	previous *runstate.Lease
}

// New returns a Keeper for one engine copy. It does nothing before Start.
//
// copy must be new for every start of a process: a fence can tell two copies apart only by
// their ids (FG29). New panics on a zero id, on a negative number, and unless
// Renew < StopAfter < Lease; these are faults of the program and not of its surroundings.
func New(rt core.Runtime, st runstate.Store, copy core.CopyID, cfg Config, o Owner) *Keeper {
	cfg = cfg.withDefaults()
	switch {
	case copy.IsZero():
		panic("shard: a keeper needs the id of its copy")
	case cfg.Renew <= 0 || cfg.Renew >= cfg.StopAfter || cfg.StopAfter >= cfg.Lease:
		panic("shard: a lease needs 0 < Renew < StopAfter < Lease")
	case cfg.PlanRuns < 0 || cfg.MemoryCeiling < 0:
		panic("shard: a limit is below zero")
	}
	return &Keeper{
		rt:       rt,
		st:       st,
		self:     copy,
		cfg:      cfg,
		owner:    o,
		bell:     rt.NewQueue(1),
		held:     map[core.RunShard]core.Epoch{},
		unproven: true,
		sent:     -1,
		roundAt:  never,
		giveAt:   never,
		waiting:  map[core.RunShard]adoption{},
		leaving:  map[core.RunShard]core.Epoch{},
		backAt:   map[core.RunShard]time.Duration{},
		kept:     map[core.RunShard]time.Duration{},
	}
}

// withDefaults fills in the numbers that are zero.
func (c Config) withDefaults() Config {
	if c.Renew == 0 {
		c.Renew = defaultRenew
	}
	if c.StopAfter == 0 {
		c.StopAfter = defaultStopAfter
	}
	if c.Lease == 0 {
		c.Lease = defaultLease
	}
	if c.PlanRuns == 0 {
		c.PlanRuns = defaultPlanRuns
	}
	if c.MemoryCeiling == 0 {
		c.MemoryCeiling = defaultMemoryCeiling
	}
	return c
}

// Start begins to renew the lease and to claim shards. A second call does nothing, and
// neither does a call after Drain.
func (k *Keeper) Start() {
	k.mu.Lock()
	begin := !k.started && !k.closed
	k.started = k.started || begin
	k.mu.Unlock()
	if begin {
		k.rt.Go("shard/loop", k.loop)
	}
}

// Valid reports whether the copy may start a model call or a change: its lease is proven,
// and less than StopAfter has passed since the last confirmed renewal was sent (FG29). It
// reads the steady clock on every call, so a copy that slept gets the right answer before
// anything else has noticed.
func (k *Keeper) Valid() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.validAt(k.rt.Steady())
}

func (k *Keeper) validAt(now time.Duration) bool {
	return !k.closed && !k.unproven && now < k.deadline
}

// Fence returns the fence every write to a run of the shard carries, and whether the copy
// holds the shard (FG29, FG33). It says who may write, and Valid says whether to start: an
// actor asks both.
func (k *Keeper) Fence(s core.RunShard) (core.Fence, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	epoch, ok := k.held[s]
	if !ok || k.closed {
		return core.Fence{}, false
	}
	return core.Fence{Shard: s, Copy: k.self, Epoch: epoch}, true
}

// Snapshot returns what the Keeper reports about itself. The caller owns the result.
func (k *Keeper) Snapshot() Snapshot {
	k.mu.Lock()
	defer k.mu.Unlock()
	r := k.report
	r.Takeovers = slices.Clone(r.Takeovers)
	r.Valid = k.validAt(k.rt.Steady())
	if !k.closed {
		r.Held = len(k.held)
	}
	return r
}

// loop is the one task that decides. It ends when the Keeper is closed.
func (k *Keeper) loop() {
	for {
		for _, learned := range k.takeInbox() {
			learned()
		}
		now := k.rt.Steady()
		if !k.step(now) {
			return
		}
		k.bell.Take(k.nextWake() - now)
	}
}

// post hands the loop something a task learned. The loop runs it.
func (k *Keeper) post(learned func()) {
	k.mu.Lock()
	k.inbox = append(k.inbox, learned)
	k.mu.Unlock()
	k.bell.Put(struct{}{}) // a full bell has rung already
}

func (k *Keeper) takeInbox() []func() {
	k.mu.Lock()
	defer k.mu.Unlock()
	learned := k.inbox
	k.inbox = nil
	return learned
}

// step does everything that is due at now and reports whether the loop goes on.
func (k *Keeper) step(now time.Duration) bool {
	if k.isClosed() {
		k.follow(now)
		return false
	}
	if now >= k.renewAt {
		// Counted from now and not from the last due time: after a pause the copy does
		// not catch up on renewals, so it never sends two within Renew.
		k.renewAt = now + k.cfg.Renew
		k.renew()
	}
	k.follow(now)
	if k.active {
		k.adoptWaiting()
		if k.draining || !k.draining { // PROOF
			k.takeBack(now)
		}
	}
	if k.draining {
		if now >= k.giveAt {
			k.giveAll()
		} else if k.giveAt != never && !k.askedAlone {
			k.askedAlone = true
			k.askAlone()
		}
		if k.round == nil && !k.doubt && len(k.leaving) == 0 && len(k.waiting) == 0 && len(k.heldShards()) == 0 {
			k.close(nil)
			k.follow(now)
			return false
		}
	}
	if k.mayStartRound() && now >= k.roundAt {
		k.startRound(now)
	}
	return true
}

// nextWake returns the next moment at which step has something to do. After a step it lies
// in the future.
func (k *Keeper) nextWake() time.Duration {
	next := k.renewAt
	if k.active {
		next = min(next, k.deadline)
		if k.draining || !k.draining { // PROOF
			for _, at := range k.backAt {
				next = min(next, at)
			}
		}
	}
	if k.mayStartRound() {
		next = min(next, k.roundAt)
	}
	if k.draining && len(k.staying()) > 0 {
		next = min(next, k.giveAt) // when that has passed, no shard stays
	}
	return next
}

// follow tells the owner when the answer of Valid has changed.
func (k *Keeper) follow(now time.Duration) {
	k.mu.Lock()
	valid, reason := k.validAt(now), reasonNoRenewal
	switch {
	case k.closed:
		reason = reasonClosed
	case k.unproven:
		reason = reasonLapsed
	}
	was := k.active
	k.active = valid
	if was && !valid && !k.closed {
		k.report.Suspensions++
	}
	k.mu.Unlock()
	switch {
	case valid && !was:
		k.owner.Resume()
	case was && !valid:
		k.owner.Suspend(reason)
	}
}

// renew sends one renewal. It does not wait for the one before: a renewal that hangs must
// not keep the next one from going out.
func (k *Keeper) renew() {
	l := k.load()
	in := runstate.LeaseInput{
		Copy:           k.self,
		Address:        k.cfg.Address,
		Zone:           k.cfg.Zone,
		Length:         k.cfg.Lease,
		RunsHeld:       int32(min(max(l.runs, 0), math.MaxInt32)),
		MemoryFraction: float32(l.memory),
		Draining:       l.draining,
	}
	k.rt.Go("shard/renew", func() {
		// The time counts from before the renewal is sent. How long the message was under
		// way is not known, and the store's lease may have begun at any moment since.
		sent := k.rt.Steady()
		var until, storeTime time.Time
		err := k.bounded(func(ctx context.Context) (err error) {
			until, storeTime, err = k.st.RenewLease(ctx, in)
			return err
		})
		answered := k.rt.Steady()
		k.post(func() { k.renewed(sent, answered, until, storeTime, in.Draining, err) })
	})
}

// renewed takes in the answer to a renewal. leaves is what the renewal said about this copy.
func (k *Keeper) renewed(sent, answered time.Duration, until, storeTime time.Time, leaves bool, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err != nil {
		k.report.RenewalsFailed++
		return
	}
	k.report.Renewals++
	k.report.RenewTime = answered - sent
	k.report.RenewTimeMax = max(k.report.RenewTimeMax, k.report.RenewTime)
	if sent <= k.sent {
		return // a later renewal was confirmed already, and it counts for longer
	}
	// The store kept the lease up to k.until for certain. When this renewal came later, there
	// may have been a time without a lease, and in it another copy may have claimed our shards.
	// Both times are the store's, so no clock of ours can hide that.
	if !k.until.IsZero() && runstate.LeaseOver(k.until, storeTime) {
		k.unproven = true
		k.lapses++
	}
	k.sent, k.until = sent, until
	k.storeTime, k.storeSeen = storeTime, answered
	k.deadline = sent + k.cfg.StopAfter
	k.roundAt = answered // a look at the shards after every renewal
	switch {
	case !leaves:
		k.giveAt = never
	case k.giveAt == never:
		// Counted from the first of them: by then every other copy has renewed its lease,
		// has read ours after that, and looks for our shards every handOverPause.
		k.giveAt = answered + k.cfg.Renew + handOverPause
	}
}

// storeNow returns the store's time at now, or a little less: the time the last answer was
// under way is missing.
func (k *Keeper) storeNow(now time.Duration) time.Time {
	return k.storeTime.Add(now - k.storeSeen)
}

// load is the owner's answer to Load.
type load struct {
	runs     int
	memory   float64
	draining bool
}

func (k *Keeper) load() load {
	runs, memory, draining := k.owner.Load()
	return load{runs: runs, memory: memory, draining: draining || k.draining}
}

// bounded makes one call of the store and cancels it after StopAfter: an answer that comes
// later proves nothing any more.
func (k *Keeper) bounded(call func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := k.rt.After(k.cfg.StopAfter, cancel)
	defer stop()
	return call(ctx)
}

func (k *Keeper) isClosed() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.closed
}

// close ends the Keeper: from now on Valid and Fence say no. The first call decides what
// Drain returns.
func (k *Keeper) close(result error) {
	k.mu.Lock()
	if !k.closed {
		k.closed, k.result = true, result
	}
	k.mu.Unlock()
	k.bell.Put(struct{}{})
}

// heldShards returns the held shards by number. The loop goes through them in this order,
// so that the simulator can replay it.
func (k *Keeper) heldShards() []core.RunShard {
	k.mu.Lock()
	defer k.mu.Unlock()
	return byNumber(k.held)
}
