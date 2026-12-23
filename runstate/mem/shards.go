package mem

import (
	"bytes"
	"context"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// RenewLease implements runstate.Store. A lease that was over is taken up again: until
// somebody claims the shards, their holder still holds them.
func (s *Store) RenewLease(ctx context.Context, in runstate.LeaseInput) (until, dbNow time.Time, err error) {
	if err := runstate.CheckLease(in); err != nil {
		return time.Time{}, time.Time{}, err
	}
	l, err := step(ctx, s, "runstate/RenewLease", "runstate/RenewLease"+answer,
		func(db *Database, now time.Time) (runstate.Lease, error) {
			l := db.leases[in.Copy]
			if l == nil {
				l = &runstate.Lease{Copy: in.Copy, StartedAt: now}
				db.leases[in.Copy] = l
			}
			l.Address, l.Zone = in.Address, in.Zone
			l.Until, l.RenewedAt = now.Add(in.Length).Truncate(time.Microsecond), now
			l.RunsHeld, l.MemoryFraction, l.Draining = in.RunsHeld, in.MemoryFraction, in.Draining
			db.writes.Copy++
			return *l, nil
		})
	return l.Until, l.RenewedAt, err
}

// ClaimShards implements runstate.Store. A copy without a valid lease of its own gets
// nothing: what it took could be taken from it at once.
func (s *Store) ClaimShards(ctx context.Context, copy core.CopyID, max int) ([]runstate.ShardGrant, error) {
	return step(ctx, s, "runstate/ClaimShards", "runstate/ClaimShards"+answer,
		func(db *Database, now time.Time) ([]runstate.ShardGrant, error) {
			if db.leaseOver(copy, now) || now.Before(db.primaryAt.Add(runstate.PrimaryGrace)) {
				return nil, nil
			}
			var grants []runstate.ShardGrant
			for i := range db.shards {
				if len(grants) >= max {
					break
				}
				sh := &db.shards[i]
				if !db.leaseOver(sh.Holder, now) {
					continue
				}
				*sh = sh.Claimed(copy, now)
				grants = append(grants, sh.Grant())
			}
			if len(grants) > 0 {
				db.writes.Copy++
			}
			return grants, nil
		})
}

// leaseOver reports whether a copy has no valid lease. Nobody, the zero copy, has none.
func (db *Database) leaseOver(copy core.CopyID, now time.Time) bool {
	l := db.leases[copy]
	return l == nil || runstate.LeaseOver(l.Until, now)
}

// ReleaseShard implements runstate.Store. The epoch stays, so that the next holder gets a
// higher one. The intervals of the shard's runs stay open: a planned hand-over is short and
// the runs keep their places.
func (s *Store) ReleaseShard(ctx context.Context, f core.Fence) error {
	_, err := step(ctx, s, "runstate/ReleaseShard", "runstate/ReleaseShard"+answer,
		func(db *Database, now time.Time) (nothing, error) {
			if !db.holds(f) {
				return nothing{}, runstate.ErrFenced
			}
			sh := &db.shards[f.Shard]
			*sh = sh.Released(now)
			db.writes.Copy++
			return nothing{}, nil
		})
	return err
}

// Leases implements runstate.Store. The leases of dead copies are among them: a takeover
// needs their last renewal. They are sorted by copy.
func (s *Store) Leases(ctx context.Context) ([]runstate.Lease, error) {
	return step(ctx, s, "runstate/Leases", "runstate/Leases"+answer,
		func(db *Database, _ time.Time) ([]runstate.Lease, error) {
			out := make([]runstate.Lease, 0, len(db.leases))
			for _, l := range db.leases {
				out = append(out, *l)
			}
			slices.SortFunc(out, func(a, b runstate.Lease) int { return bytes.Compare(a.Copy[:], b.Copy[:]) })
			return out, nil
		})
}

// holding is the answer of ShardsOf.
type holding struct {
	held   []runstate.ShardGrant
	shards uint16
}

// ShardsOf implements runstate.Store. It does not look at the lease: a copy whose lease is
// over still holds what nobody has claimed. Nobody, the zero copy, holds nothing.
func (s *Store) ShardsOf(ctx context.Context, copy core.CopyID) ([]runstate.ShardGrant, uint16, error) {
	h, err := step(ctx, s, "runstate/ShardsOf", "runstate/ShardsOf"+answer,
		func(db *Database, _ time.Time) (holding, error) {
			h := holding{shards: uint16(len(db.shards))} // New takes no more
			if copy.IsZero() {
				return h, nil
			}
			for i := range db.shards {
				if db.shards[i].Holder == copy {
					h.held = append(h.held, db.shards[i].Grant())
				}
			}
			return h, nil
		})
	return h.held, h.shards, err
}

// holder is the answer of HolderOf.
type holder struct {
	lease runstate.Lease
	epoch core.Epoch
}

// HolderOf implements runstate.Store. A free shard gives a zero lease. The lease of a
// holder may be over; the caller compares its end with the store's time.
func (s *Store) HolderOf(ctx context.Context, shard core.RunShard) (runstate.Lease, core.Epoch, error) {
	h, err := step(ctx, s, "runstate/HolderOf", "runstate/HolderOf"+answer,
		func(db *Database, _ time.Time) (holder, error) {
			if int(shard) >= len(db.shards) {
				return holder{}, runstate.ErrNotFound
			}
			sh := db.shards[shard]
			h := holder{epoch: sh.Epoch}
			if l := db.leases[sh.Holder]; l != nil {
				h.lease = *l
			}
			return h, nil
		})
	return h.lease, h.epoch, err
}
