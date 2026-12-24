package shard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

const (
	// releasePause is the time between two attempts to release a shard.
	releasePause = time.Second
	// drainPause is how often Drain looks at its context and at the shards. A context cannot
	// wake a task of a core.Runtime.
	drainPause = 50 * time.Millisecond
	// evenOutLimit is how long the runs of a shard that is given away only to even out the load
	// have to end their turn. Then the copy keeps the shard: evening out is worth no lost call,
	// and what comes for the runs of the shard waits all that time.
	evenOutLimit = HandOverLimit
	// keptFor is for how long a shard that was kept is not chosen again.
	keptFor = 10 * time.Minute
)

// Drain hands every shard over and ends the lease (FG29). The copy claims nothing more; each
// shard is given away when Owner.Lose returns, which is at the end of a turn. Until then its
// lease is renewed and its runs go on.
//
// The other copies are told first. The first Lose is called when Config.Renew and half a
// second have passed since a renewal that says "leaving" was confirmed: a shard that is
// released earlier would wait for a copy that does not look for it yet. Until then the runs
// go on as usual, with new turns. When no other live copy takes shards, there is nobody to
// wait for.
//
// Drain returns nil when nothing is left. After a claim whose answer was lost it first waits
// until that claim can no longer be carried out, about one lease length, and gives back what
// the claim took.
//
// When ctx is done or HandOverLimit has passed, the copy stops at once: Valid and Fence say
// no, the lease is not renewed again, no further shard is released, and the error wraps
// ErrNotHandedOver and the cause. In both cases the Keeper has ended, and a further call
// returns the same result.
func (k *Keeper) Drain(ctx context.Context) error {
	k.mu.Lock()
	if !k.started {
		k.closed = true // nothing is held, and Start does nothing any more
	}
	k.mu.Unlock()

	k.post(k.beginDrain)
	until := k.rt.Steady() + HandOverLimit
	for {
		if over, result := k.over(); over {
			return result
		}
		left := until - k.rt.Steady()
		cause := ctx.Err()
		if cause == nil && left <= 0 {
			cause = ErrTime
		}
		if cause != nil {
			k.close(fmt.Errorf("%w: %w", ErrNotHandedOver, cause))
			continue
		}
		k.rt.Sleep(min(left, drainPause))
	}
}

// over reports whether the Keeper has ended, and with which result.
func (k *Keeper) over() (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.closed, k.result
}

// beginDrain starts the hand-over on the loop. One renewal goes out early: the other copies
// claim this copy's shards only when its lease says that it is leaving.
func (k *Keeper) beginDrain() {
	if !k.draining {
		k.draining = true
		k.renewAt = k.rt.Steady()
	}
}

// askAlone asks once whether another copy can take the shards. When none can, the copy does not
// wait before it gives them away. When the question fails, it waits.
func (k *Keeper) askAlone() {
	k.rt.Go("shard/alone", func() {
		var leases []runstate.Lease
		err := k.bounded(func(ctx context.Context) (err error) {
			leases, err = k.st.Leases(ctx)
			return err
		})
		if err != nil {
			return
		}
		k.post(func() {
			now := k.storeNow(k.rt.Steady())
			if !slices.ContainsFunc(leases, func(l runstate.Lease) bool { return k.cfg.otherTakes(k.self, l, now) }) {
				k.giveAt = 0
			}
		})
	})
}

// giveAll gives away every shard that is not on its way already.
func (k *Keeper) giveAll() {
	for _, s := range k.staying() {
		k.give(s)
	}
}

// evenOut gives away shards above the share of one copy, a few at a time, so that a copy that
// joined gets its part. It takes the highest numbers, and passes over the shards that it had to
// keep a short time ago.
func (k *Keeper) evenOut(share int) {
	now := k.rt.Steady()
	staying := k.staying()
	extra := len(staying) + len(k.waiting) - share
	free := slices.DeleteFunc(staying, func(s core.RunShard) bool { return false }) // PROOF
	extra = min(extra, movedAtOnce-len(k.leaving), len(free))
	for ; extra > 0; extra-- {
		s := free[len(free)-1]
		free = free[:len(free)-1]
		delete(k.kept, s)
		k.backAt[s] = now + evenOutLimit
		k.give(s)
	}
}

// takeBack ends the hand-overs that only even out the load and have taken too long. Nothing was
// given up yet, so the shard stays under its epoch. The owner decides whether it is still in time.
// It is called while the lease is proven and the copy does not end: a copy that ends gives
// everything away, whatever the reason was at first.
func (k *Keeper) takeBack(now time.Duration) {
	for _, s := range byNumber(k.backAt) {
		switch {
		case now < k.backAt[s]:
		case k.owner.Keep(s):
			delete(k.backAt, s)
			k.kept[s] = now + keptFor
		default:
			// The last turn has just ended, or Lose has not begun yet. When the shard has left,
			// nobody asks again.
			k.backAt[s] = now + releasePause
		}
	}
}

// staying returns the held shards that are not being given away, by number.
func (k *Keeper) staying() []core.RunShard {
	var out []core.RunShard
	for _, s := range k.heldShards() {
		if _, leaves := k.leaving[s]; !leaves {
			out = append(out, s)
		}
	}
	return out
}

// give hands one shard over. The order is what keeps it safe: first the actors end, then the
// copy gives up the fence, and only then may the store give the shard to somebody else.
//
// When the Keeper was closed before the actors ended, they may have stopped in the middle of
// a turn. The shard is not released then: a free shard needs no takeover, and this one does.
func (k *Keeper) give(s core.RunShard) {
	f, held := k.Fence(s)
	if !held {
		return
	}
	k.leaving[s] = f.Epoch
	k.rt.Go("shard/hand-over", func() {
		if !k.owner.Lose(s) {
			k.post(func() { k.stays(s, f.Epoch) })
			return // the fence was never given up
		}
		k.mu.Lock()
		delete(k.held, s)
		closed := k.closed
		k.mu.Unlock()
		if closed {
			return
		}
		k.release(s, f.Epoch)
		k.post(func() { k.left(s) })
	})
}

// release gives a shard back to the store. A release whose answer was lost is made again:
// ErrFenced then says that the shard is no longer ours, which is what was wanted. It is not
// made again once the Keeper has ended.
func (k *Keeper) release(s core.RunShard, epoch core.Epoch) {
	f := core.Fence{Shard: s, Copy: k.self, Epoch: epoch}
	for {
		err := k.bounded(func(ctx context.Context) error { return k.st.ReleaseShard(ctx, f) })
		if err == nil || errors.Is(err, runstate.ErrFenced) {
			return
		}
		k.rt.Sleep(releasePause)
		if k.isClosed() {
			return
		}
	}
}

// left notes that a shard has left the copy for good.
func (k *Keeper) left(s core.RunShard) {
	delete(k.leaving, s)
	delete(k.backAt, s)
}

// stays notes that the owner has kept a shard. Until now the shard counted as leaving, so that no
// second Lose began beside the first. When another copy took it in this short time, settle left it
// to that Lose, which did not see it any more: the owner is told again.
func (k *Keeper) stays(s core.RunShard, epoch core.Epoch) {
	k.left(s)
	if f, held := k.Fence(s); !k.isClosed() && (!held || f.Epoch != epoch) {
		_ = epoch // PROOF
	}
}

// lose tells the owner that another copy has a shard. The fence is gone already.
func (k *Keeper) lose(s core.RunShard, epoch core.Epoch) {
	k.leaving[s] = epoch
	k.rt.Go("shard/lose", func() {
		k.owner.Lose(s)
		k.post(func() { k.left(s) })
	})
}
