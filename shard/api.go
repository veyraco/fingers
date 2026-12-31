// Package shard decides which runs an engine copy may work on. A Keeper holds the lease of
// one copy, claims run shards, hands out their fences, and stops the copy when it can no
// longer prove that its lease holds (FG29).
//
// Safety does not rest on the Keeper's clock. Every write of a run is fenced at the store,
// and the owner of a changing tool keeps closed keys closed; the local time limit only
// narrows the window in which a copy that lost its shards still tries (board 126).
//
// This file is the contract of the package. docs/architecture/ownership.md states its rules
// so that a test can check them; the numbers are in docs/architecture/limits-and-clock.md.
//
// Sources: decisions FG29, FG30, FG48, FG55, RC5, RC8 and RC23; boards 126 and 129.
package shard

import (
	"errors"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// ErrNotHandedOver is wrapped by the error of Keeper.Drain when time ran out before every
// shard was given away (FG29). The copy has stopped; its lease runs out at the store, and
// the shards that are left are taken over as after a crash.
var ErrNotHandedOver = errors.New("shard: shards are left to their lease")

// ErrTime is wrapped, together with ErrNotHandedOver, when HandOverLimit ended the hand-over
// and not the caller's context (FG29).
var ErrTime = errors.New("shard: the time for the hand-over is over")

// HandOverLimit is the longest Keeper.Drain takes (FG29).
const HandOverLimit = 60 * time.Second

// Owner is the engine as the Keeper sees it: the actors of the runs in the held shards
// (FG29, FG48). The engine implements it.
//
// The Keeper calls Adopt, Suspend, Resume and Load one at a time from its own loop. They
// return at once and leave longer work to tasks of their own: while one of them blocks, the
// Keeper renews nothing and the copy loses its lease. The same holds for Keep. Lose is called
// from a task of its own for each shard, and it is the only one that may take long.
type Owner interface {
	// Adopt starts the actors of a shard the copy now holds. It is called only while
	// Keeper.Valid is true, after Keeper.Fence has begun to answer for the shard, and never
	// while a Lose of the same shard still runs.
	//
	// previous is the lease of the copy that held the shard before, as it was when the
	// shard was taken; its RenewedAt is that copy's last renewal (FG42). It is given only
	// for a takeover (runstate.ShardGrant.Takeover). It is nil after a planned hand-over,
	// and for a shard that nobody ever held: the grant then names the copy before and the
	// time of its release. A claim that was carried out while its answer was lost is adopted
	// with the same grant and the same lease as any other.
	Adopt(g runstate.ShardGrant, previous *runstate.Lease)
	// Lose stops the actors of a shard and returns when none of them will write again.
	// Keeper.Fence tells how much time they have, and its answer can change while Lose
	// runs:
	//
	//   - While it still answers for the shard, this is a planned hand-over. Every actor
	//     ends its turn first, with the change it is in the middle of, and no turn starts.
	//     A takeover that Adopt began is finished as far as the old holder's intervals are
	//     closed. One wait does not let its turn end: a question about the rights of a run
	//     that is still open at the first look (250 ms) ends with ErrLost, inside a turn too.
	//   - When it no longer does, the shard is lost. Every actor stops before its next
	//     write.
	//
	// Lose returns false when Keep ended the hand-over: the owner still has the shard, under
	// the same epoch, and nothing is released. After true the owner has nothing of it any more.
	Lose(s core.RunShard) (gone bool)
	// Keep takes back the planned hand-over of a shard whose Lose still runs, because its actors
	// did not end their turn in time and the shard was given away only to even out the load. After
	// true the actors begin turns again, what waited is served, and Lose returns false. It
	// answers false when no Lose runs or when the last actor has ended: Lose then returns true. So
	// exactly one of the two happens, also when the last turn ends at the same moment: the shard
	// is released, or it is kept.
	Keep(s core.RunShard) bool
	// Suspend says that Keeper.Valid is false: no model call and no change starts. The
	// shards are kept, and work that only waits goes on waiting. The reason is for logs.
	Suspend(reason string)
	// Resume ends a Suspend. An owner begins suspended, so the first call is a Resume.
	Resume()
	// Load returns the runs the copy holds, the used share of its memory limit, and
	// whether it takes no new work. The runs of an adopted shard count as soon as the owner
	// has listed them: the Keeper judges by this number how many more shards it may claim.
	Load() (runs int, memoryFraction float64, draining bool)
}

// Config holds the settings of a Keeper (FG29, FG48). A number that is zero takes the
// default named beside it.
type Config struct {
	Renew     time.Duration // 3 s: the pause between two renewals
	StopAfter time.Duration // 7 s: how long a renewal counts, from the moment before it was sent
	Lease     time.Duration // 10 s: how long the store keeps the lease after a renewal

	PlanRuns      int     // 5,000: a copy with this many runs claims no shard
	MemoryCeiling float64 // 0.70: a copy above this share of its memory limit claims no shard

	Zone    string // the zone the copy runs in (FG60)
	Address string // where Wake reaches the copy
}

// Snapshot is what a Keeper reports about itself (FG29, RC23): the numbers behind the
// metrics "shards held", "renewal time" and "takeover time". Counters rise for the life of
// the Keeper.
type Snapshot struct {
	Valid bool // what Keeper.Valid answers
	Held  int  // shards the copy holds

	Renewals       uint64        // confirmed renewals
	RenewalsFailed uint64        // renewals without a confirmed answer
	RenewTime      time.Duration // from sending the last confirmed renewal to its answer
	RenewTimeMax   time.Duration // the longest of them

	Suspensions uint64 // how often the copy had to stop its work
	ShardsLost  uint64 // shards another copy took from this one

	TakeoverCount uint64     // takeovers from another copy, also those no longer listed
	Takeovers     []Takeover // the newest ones, oldest first, at most 32
}

// Takeover is one claim that took shards from a copy whose lease was over (FG29, FG30).
// TakenAt minus LastRenewal is how long the shards had no holder that proved itself.
type Takeover struct {
	From        core.CopyID
	Shards      int
	LastRenewal time.Time // the store's clock; zero when the old holder left no lease
	TakenAt     time.Time // the store's clock
}
