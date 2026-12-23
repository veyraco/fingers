package shard

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// movedAtOnce is how many shards a copy gives away at the same time to even out the load.
// A run in a shard that moves pauses until the next holder has claimed it.
const movedAtOnce = 16

// firstClaim is how many shards a copy that holds nothing claims in one round. After that a
// round claims at most as many as the copy has.
const firstClaim = 16

// handOverPause is the time between two rounds while another copy hands its shards over, and
// while this copy waits for its part of them. A round that finds nothing free writes nothing.
const handOverPause = 500 * time.Millisecond

// round is one visit to the shards at the store: a check of what the copy holds, a claim,
// or both. One runs at a time, so a check never sees half a claim.
type round struct {
	lapses int           // k.lapses when it began
	began  time.Duration // on the steady clock
	check  bool          // read which shards the store gives to this copy
	claim  bool          // claim what is free, as far as the copy may
	now    time.Time     // the store's time when it began
	load   load
	held   int // shards the copy had when it began

	// known holds the shards the copy had when the round began, those it was giving away
	// among them. Only a round claims, so whatever else the store gives to this copy came from a
	// claim whose answer was lost.
	known map[core.RunShard]core.Epoch

	// What the round learned. Its task fills this in and posts the round to the loop.

	checked bool
	shards  int                                   // the number of run shards
	mine    map[core.RunShard]runstate.ShardGrant // the shards the store gives to this copy

	leases []runstate.Lease // read before the claim, so that they show the last renewal of a copy that is dead by then
	split  split            // zero unless the leases were read
	grants []runstate.ShardGrant
	lost   bool // the claim ended with an error, so it may have been carried out
}

// split is how the shards are divided between the copies.
type split struct {
	share int       // how many shards one copy should hold at most
	least int       // how many a copy that takes shards can expect: the share rounded down
	want  int       // how many this copy may claim now
	next  time.Time // when the lease of a copy that has missed renewals ends, if that is before the next renewal
	soon  bool      // another copy hands its shards over, and this one may claim some of them
}

// mayStartRound reports whether a round could start if it were due. A copy that has no proof
// of its lease only checks. One that hands its shards over does not claim, and checks only
// while a claim may have been carried out without its knowing.
func (k *Keeper) mayStartRound() bool {
	return k.round == nil && (k.unproven || k.active && (!k.draining || k.doubt))
}

// startRound begins a round and leaves it to a task.
func (k *Keeper) startRound(now time.Duration) {
	r := &round{
		lapses: k.lapses,
		began:  now,
		check:  k.unproven || k.doubt,
		claim:  !k.unproven && !k.draining,
		now:    k.storeNow(now),
		load:   k.load(),
		held:   len(k.heldShards()) + len(k.waiting),
		shards: k.shards,
	}
	if r.check {
		r.known = k.known()
	}
	k.round, k.roundAt = r, never
	k.rt.Go("shard/round", func() {
		k.visit(r)
		k.post(func() { k.visited(r) })
	})
}

// visit is the part of a round that talks to the store.
func (k *Keeper) visit(r *round) {
	needed := false // whether the check is worth nothing without the leases
	if r.check {
		first := r.shards == 0
		if r.shards, r.mine, r.checked = k.checkShards(); !r.checked {
			return
		}
		needed = !first && r.foundTakeover()
	}
	if !r.claim && !needed {
		return
	}
	err := k.bounded(func(ctx context.Context) (err error) {
		r.leases, err = k.st.Leases(ctx)
		return err
	})
	if err != nil {
		// The owner must get the lease of a copy that died. The next round finds the shard again.
		r.checked = r.checked && !needed
		return
	}
	if !r.claim {
		return
	}
	r.split = k.cfg.split(k.self, r.shards, r.held, r.load, r.leases, r.now)
	if r.split.want <= 0 {
		return
	}
	err = k.bounded(func(ctx context.Context) (err error) {
		r.grants, err = k.st.ClaimShards(ctx, k.self, r.split.want)
		return err
	})
	if err != nil {
		r.grants, r.lost = nil, true
	}
}

// checkShards asks the store which shards this copy holds, and how many there are.
func (k *Keeper) checkShards() (shards int, mine map[core.RunShard]runstate.ShardGrant, ok bool) {
	var held []runstate.ShardGrant
	err := k.bounded(func(ctx context.Context) error {
		h, n, err := k.st.ShardsOf(ctx, k.self)
		held, shards = h, int(n)
		return err
	})
	if err != nil {
		return 0, nil, false
	}
	mine = make(map[core.RunShard]runstate.ShardGrant, len(held))
	for _, g := range held {
		mine[g.Shard] = g
	}
	return shards, mine, true
}

// known returns the shards the copy has, waits to adopt or is giving away.
func (k *Keeper) known() map[core.RunShard]core.Epoch {
	k.mu.Lock()
	known := maps.Clone(k.held)
	k.mu.Unlock()
	maps.Copy(known, k.leaving)
	for s, a := range k.waiting {
		// The actors of an earlier epoch may still stop. The store no longer names that one.
		known[s] = a.grant.Epoch
	}
	return known
}

// foundTakeover reports whether the check found a shard that a lost claim took from a dead copy.
func (r *round) foundTakeover() bool {
	for s, g := range r.mine {
		if r.known[s] != g.Epoch && g.Takeover() {
			return true
		}
	}
	return false
}

// split divides the shards evenly between the copies that take new ones: alive, not handing
// over, within the plan of runs and below the memory ceiling (FG48). It decides about load
// only. That a shard has one holder follows from the claim at the store.
func (c Config) split(self core.CopyID, shards, held int, own load, leases []runstate.Lease, now time.Time) split {
	var out split
	taking, leaving := 0, false
	if c.takes(own) {
		taking++
	}
	for _, l := range leases {
		if l.Copy == self || runstate.LeaseOver(l.Until, now) {
			continue
		}
		if l.Until.Sub(now) < c.Renew && (out.next.IsZero() || l.Until.Before(out.next)) {
			out.next = l.Until
		}
		leaving = leaving || l.Draining
		if c.otherTakes(self, l, now) {
			taking++
		}
	}
	out.share = shards
	if taking > 0 {
		out.share = (shards + taking - 1) / taking
	}
	if !c.takes(own) {
		return out
	}
	out.least = shards / taking // this copy is one of them
	// The store does not say how many runs a free shard has. So a round at most doubles what
	// the copy holds: the owner reports the runs of these shards before many more are taken.
	out.want = min(max(out.share-held, 0), max(held, firstClaim))
	if held > 0 && own.runs > 0 {
		// A new shard probably brings as many runs as one of those the copy has. One is
		// always allowed: otherwise a shard could stay without a holder while every copy
		// still has room for some runs.
		room := (c.PlanRuns - own.runs) * held / own.runs
		out.want = min(out.want, max(room, 1))
	}
	out.soon = leaving && out.want > 0
	return out
}

// takes reports whether a copy with this load takes new shards.
func (c Config) takes(l load) bool {
	return !l.draining && l.runs < c.PlanRuns && l.memory <= c.MemoryCeiling
}

// otherTakes reports whether another copy than self has this lease, is alive and takes new shards.
func (c Config) otherTakes(self core.CopyID, l runstate.Lease, now time.Time) bool {
	return l.Copy != self && !runstate.LeaseOver(l.Until, now) &&
		c.takes(load{runs: int(l.RunsHeld), memory: float64(l.MemoryFraction), draining: l.Draining})
}

// visited takes in what a round learned.
func (k *Keeper) visited(r *round) {
	k.round = nil
	now := k.rt.Steady()
	if r.lost {
		// The claim may have been carried out, or may still be on its way.
		k.doubt, k.doubtUntil = true, now+k.cfg.Lease
	}
	// A check that ran while the lease was over once more proves nothing. The renewal that
	// showed it has made the next round due.
	if r.checked && r.lapses == k.lapses {
		k.settle(r)
		if !r.lost && r.began >= k.doubtUntil {
			k.doubt = false
		}
		if !r.claim && !k.draining {
			k.roundAt = now
		}
	}
	k.take(r.grants, r.leases)
	if !r.split.next.IsZero() {
		// The lease of another copy ends before our next renewal. A round at that moment
		// keeps the takeover short.
		k.roundAt = min(k.roundAt, now+r.split.next.Sub(k.storeNow(now))+time.Millisecond)
	}
	if r.split.soon || k.looksOften(r, now) {
		// A shard that is released next should not wait for our next renewal.
		k.roundAt = min(k.roundAt, now+handOverPause)
	}
	if r.split.share > 0 && !k.draining {
		k.evenOut(r.split.share)
	}
}

// looksOften reports whether the copy has less than its part and looks again soon: other copies
// give shards away to even out the load, and their leases do not say so. It does that for one
// lease length after its last claim that brought something, or after its first look when none
// did. The end is needed because another copy may have a reason to keep its shards. The part is
// rounded down: with 5 shards and 2 copies one of them has 2 for good, and must not ask for a
// third.
func (k *Keeper) looksOften(r *round, now time.Duration) bool {
	if r.split.share == 0 {
		return false // the round did not come so far
	}
	if k.lookUntil == 0 || len(r.grants) > 0 {
		k.lookUntil = now + k.cfg.Lease
	}
	return len(k.heldShards())+len(k.waiting) < r.split.least && now+handOverPause <= k.lookUntil
}

// settle compares what the copy believes it holds with what the store said, and ends the
// time without a proof.
func (k *Keeper) settle(r *round) {
	first := k.shards == 0
	k.shards = r.shards

	k.mu.Lock()
	var lost []core.RunShard
	for _, s := range byNumber(k.held) {
		if r.mine[s].Epoch != k.held[s] {
			lost = append(lost, s)
		}
	}
	epochs := make([]core.Epoch, len(lost))
	for i, s := range lost {
		epochs[i] = k.held[s]
		delete(k.held, s)
	}
	k.report.ShardsLost += uint64(len(lost))
	k.unproven = false
	k.mu.Unlock()

	for i, s := range lost {
		if _, ends := k.leaving[s]; ends {
			continue // its Lose runs and sees that the fence is gone
		}
		k.leaving[s] = epochs[i]
		k.rt.Go("shard/lose", func() {
			k.owner.Lose(s)
			k.post(func() { k.left(s) })
		})
	}
	for _, s := range byNumber(k.waiting) {
		if r.mine[s].Epoch != k.waiting[s].grant.Epoch {
			delete(k.waiting, s)
		}
	}
	var found []runstate.ShardGrant
	for _, s := range byNumber(r.mine) {
		if g := r.mine[s]; r.known[s] != g.Epoch {
			found = append(found, g)
		}
	}
	if first {
		k.giveBack(found)
		return
	}
	// The answer to a claim was lost. Nobody has written under these epochs yet.
	k.take(found, r.leases)
}

// giveBack releases the shards that the store gives to this copy at its first look. Before the
// first claim nothing can be ours, so the id of this copy was used before. A fence cannot tell
// the two processes apart under this epoch; the next claim raises it.
func (k *Keeper) giveBack(found []runstate.ShardGrant) {
	for _, g := range found {
		k.leaving[g.Shard] = g.Epoch
		k.rt.Go("shard/give-back", func() {
			k.release(g.Shard, g.Epoch)
			k.post(func() { k.left(g.Shard) })
		})
	}
}

// take takes in the shards of a claim, whether its answer came or a check found them. They are
// adopted when the lease is proven: a claim whose answer came late may have been overtaken by
// another copy. A shard that was taken from a dead copy comes with the lease of that copy.
func (k *Keeper) take(grants []runstate.ShardGrant, leases []runstate.Lease) {
	var events []Takeover
	for _, g := range grants {
		a := adoption{grant: g}
		if g.Takeover() {
			a.previous = k.cfg.leaseBefore(leases, g)
			i := slices.IndexFunc(events, func(e Takeover) bool { return e.From == g.Previous && e.TakenAt.Equal(g.TakenAt) })
			if i < 0 {
				i = len(events)
				events = append(events, Takeover{From: g.Previous, LastRenewal: a.previous.RenewedAt, TakenAt: g.TakenAt})
			}
			events[i].Shards++
		}
		k.waiting[g.Shard] = a
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.report.TakeoverCount += uint64(len(events))
	all := append(k.report.Takeovers, events...)
	k.report.Takeovers = all[max(len(all)-keptTakeovers, 0):]
}

// leaseBefore returns the lease of the copy a shard was taken from, as it was when the shard
// was taken. A copy that left no lease gets one with its id alone, so that the owner still sees
// a takeover.
//
// A check reads the leases after the claim that it finds. The copy may have come back by then
// and renewed, and that renewal is no sign of life from before the takeover. Its lease was
// over when the shard was taken, so its last renewal before that was at least one lease length
// earlier. That time is given instead.
func (c Config) leaseBefore(leases []runstate.Lease, g runstate.ShardGrant) *runstate.Lease {
	for _, l := range leases {
		if l.Copy != g.Previous {
			continue
		}
		if !runstate.LeaseOver(l.Until, g.TakenAt) {
			l.Until, l.RenewedAt = g.TakenAt, g.TakenAt.Add(-c.Lease)
		}
		return &l
	}
	return &runstate.Lease{Copy: g.Previous}
}

// adoptWaiting gives the owner the shards that wait for it. It is called while the lease is
// proven.
func (k *Keeper) adoptWaiting() {
	for _, s := range byNumber(k.waiting) {
		if _, ends := k.leaving[s]; ends {
			continue // the actors of an earlier epoch still stop
		}
		a := k.waiting[s]
		delete(k.waiting, s)
		k.mu.Lock()
		k.held[s] = a.grant.Epoch
		k.mu.Unlock()
		k.owner.Adopt(a.grant, a.previous)
	}
}

// byNumber returns the shards of a map in the order of their numbers.
func byNumber[V any](m map[core.RunShard]V) []core.RunShard {
	return slices.Sorted(maps.Keys(m))
}
