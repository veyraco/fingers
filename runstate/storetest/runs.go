package storetest

import (
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

func testFencedWritesChangeNothing(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	old := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(old, r)
	plan := change(o, r, old.Epoch, 1, 1, core.ScopeOutside)
	_, err := w.st.PlanChanges(ctx, old, org, []runstate.ChangePlan{plan}, runstate.Flags{})
	w.must(err)
	_, err = w.db.NoteSignal(org, r)
	w.must(err)
	w.clock.advance(lease)
	now := w.take(copyB)

	writes := map[string]func(f core.Fence) error{
		"ReleaseShard": func(f core.Fence) error { return w.st.ReleaseShard(ctx, f) },
		"RunsOfShard": func(f core.Fence) error {
			_, err := w.st.RunsOfShard(ctx, f, runstate.RunCursor{}, 10)
			return err
		},
		"BeginRun":   func(f core.Fence) error { _, err := w.st.BeginRun(ctx, f, org, r); return err },
		"AckSignals": func(f core.Fence) error { return w.st.AckSignals(ctx, f, org, r, 1) },
		"PlanChanges": func(f core.Fence) error {
			// The key has the epoch of the fence, as the calls of a late copy have.
			p := change(o, r, f.Epoch, 2, 1, core.ScopeInside)
			out, err := w.st.PlanChanges(ctx, f, org, []runstate.ChangePlan{p}, runstate.Flags{})
			if len(out) != 1 || out[0].Result != runstate.PlanFenced || out[0].Key != p.Key {
				t.Errorf("a fenced plan came back as %+v", out)
			}
			return err
		},
		"SettleChange":   func(f core.Fence) error { return w.st.SettleChange(ctx, f, org, plan.Key, core.ChangeDone, "x") },
		"MarkResultLost": func(f core.Fence) error { return w.st.MarkResultLost(ctx, f, org, plan.Key) },
		"Park":           func(f core.Fence) error { return w.st.Park(ctx, f, parkInput(o, r)) },
		"EndRun":         func(f core.Fence) error { _, err := w.st.EndRun(ctx, f, doneInput(o, r)); return err },
		"NoteListed":     func(f core.Fence) error { return w.st.NoteListed(ctx, f, org, r) },
		"ReturnTry":      func(f core.Fence) error { return w.st.ReturnTry(ctx, f, org, r) },
		"PauseInterval":  func(f core.Fence) error { return w.st.PauseInterval(ctx, f, org, r, time.Time{}) },
		"CountTry": func(f core.Fence) error {
			_, _, err := w.st.CountTry(ctx, f, org, r)
			return err
		},
		"ClearTries":         func(f core.Fence) error { return w.st.ClearTries(ctx, f, org, r) },
		"NoteSandboxSeconds": func(f core.Fence) error { return w.st.NoteSandboxSeconds(ctx, f, org, r, 5) },
		"NoteSpare":          func(f core.Fence) error { return w.st.NoteSpare(ctx, f, org, r, runstate.SpareRecord{}) },
		"CrashInterval": func(f core.Fence) error {
			return w.st.CrashInterval(ctx, f, runstate.CrashInput{Org: org, Run: r, DeadCopy: copyC, EndedAt: w.db.Now()})
		},
	}
	fences := map[string]core.Fence{
		"the holder before":         old,
		"its epoch, the new copy":   {Copy: copyB, Epoch: old.Epoch},
		"the new epoch, its copy":   {Copy: copyA, Epoch: now.Epoch},
		"nobody":                    {Epoch: now.Epoch},
		"a shard that is not there": {Shard: 9, Copy: copyB, Epoch: now.Epoch},
	}
	look := func() []any {
		changes, err := w.st.ChangesOfOrder(ctx, org, o)
		w.must(err)
		return []any{w.runRow(r), w.orderRow(o), w.db.Intervals(org, r), changes, w.db.Shards(), w.written()}
	}
	before := look()
	for name, write := range writes {
		for who, f := range fences {
			if err := write(f); !errors.Is(err, runstate.ErrFenced) {
				t.Errorf("%s by %s: %v, want ErrFenced", name, who, err)
			}
		}
	}
	if after := look(); !reflect.DeepEqual(before, after) {
		t.Errorf("fenced calls changed the store:\n%+v\n%+v", before, after)
	}

	// The same calls pass for the holder, so it was the fence that stopped them.
	w.must(w.st.SettleChange(ctx, now, org, plan.Key, core.ChangeDone, "x"))
	w.must(w.st.Park(ctx, now, parkInput(o, r)))
}

// A takeover is counted once under an epoch and only for a run that is in progress, and the holder before cannot take the
// number back.
func testCountTry(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 8)
	old := w.take(copyA)
	n := uint64(1)
	for core.ShardOf(numbered[core.RunID](n), 8) != old.Shard {
		n++
	}
	r := w.place(w.order(1), n)
	if _, _, err := w.st.CountTry(ctx, old, org, r); !errors.Is(err, runstate.ErrState) {
		t.Errorf("a run that is not running was counted: %v", err)
	}
	w.begin(old, r)
	for range 2 {
		tries, spent, err := w.st.CountTry(ctx, old, org, r)
		w.must(err)
		if tries != 1 || spent {
			t.Errorf("the run has %d tries, spent %v; want 1", tries, spent)
		}
	}
	w.clock.advance(lease)
	w.take(copyB)
	if err := w.st.ClearTries(ctx, old, org, r); !errors.Is(err, runstate.ErrFenced) {
		t.Errorf("the holder before set the number back: %v", err)
	}
	if tries := w.runRow(r).Tries; tries != 1 {
		t.Errorf("the run has %d tries, want 1", tries)
	}
}

// The count of a reading that the copy survived is taken back, and nothing else: not the count of a takeover, and not
// twice. A reading that is not survived stays counted, and at the limit the journal is not to be read.
func testReturnTry(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	r := w.place(w.order(1), 1)
	w.begin(f, r)
	count := func(f core.Fence, want int16, spent bool) {
		t.Helper()
		tries, over, err := w.st.CountTry(ctx, f, org, r)
		w.must(err)
		if tries != want || over != spent {
			t.Fatalf("the run has %d tries, spent %v; want %d, %v", tries, over, want, spent)
		}
	}
	giveBack := func(f core.Fence, want int16) {
		t.Helper()
		w.must(w.st.ReturnTry(ctx, f, org, r))
		if tries := w.runRow(r).Tries; tries != want {
			t.Fatalf("after the return the run has %d tries, want %d", tries, want)
		}
	}
	count(f, 1, false)
	giveBack(f, 1) // the count of a takeover
	w.must(w.st.Park(ctx, f, parkInput(numbered[core.OrderID](1), r)))
	count(f, 1, false) // counted under this epoch already, so this reading added nothing
	giveBack(f, 1)

	holder := copyA
	dies := func() core.Fence { // the holder stops renewing, and the other copy takes its shards
		w.clock.advance(lease)
		holder = map[core.CopyID]core.CopyID{copyA: copyB, copyB: copyA}[holder]
		return w.take(holder)
	}
	f = dies()
	for range 100 {
		count(f, 2, false)
		count(f, 2, false)
		giveBack(f, 1)
		giveBack(f, 1)
	}
	for want := int16(2); want <= runstate.MaxTries; want++ { // readings that kill their copy
		count(f, want, false)
		f = dies()
		giveBack(f, want) // the next holder added nothing yet
	}
	count(f, runstate.MaxTries, true)
	giveBack(f, runstate.MaxTries)
}

// While a run waits for its turn no interval is open: the one of the holder before ends at its last renewal, the next one
// begins with the turn, and a repeat changes nothing.
func testPauseInterval(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(f, r)
	w.clock.advance(time.Second)
	renewed := w.clock.Now()
	w.clock.advance(lease)
	f = w.take(copyB)
	for range 2 {
		w.must(w.st.PauseInterval(ctx, f, org, r, renewed))
		w.clock.advance(time.Minute)
	}
	held := w.db.Intervals(org, r)
	if len(held) != 1 || held[0].Cause != core.IntervalCrash || held[0].Held() != time.Second {
		t.Fatalf("the intervals are %+v; want one of 1s that ended with the dead copy", held)
	}
	for range 2 {
		w.must(w.st.CrashInterval(ctx, f, runstate.CrashInput{Org: org, Run: r, DeadCopy: copyA, EndedAt: renewed}))
		w.clock.advance(time.Second)
	}
	w.must(w.st.PauseInterval(ctx, f, org, r, renewed)) // the present holder's own interval ends now
	held = w.db.Intervals(org, r)
	if len(held) != 2 || held[1].Cause != core.IntervalParked || held[1].Held() != 2*time.Second {
		t.Fatalf("the intervals are %+v; want a second one of 2s", held)
	}
	w.clock.advance(time.Minute)
	w.begin(f, r) // a running run without an interval gets one
	if held = w.db.Intervals(org, r); len(held) != 3 || !held[2].Open() {
		t.Fatalf("the intervals are %+v; want a third, open one", held)
	}
	// Only a run that has its place can pause.
	refused := func(id core.RunID, what string) {
		t.Helper()
		if err := w.st.PauseInterval(ctx, f, org, id, renewed); !errors.Is(err, runstate.ErrState) {
			t.Fatalf("a pause of %s run gives %v", what, err)
		}
	}
	w.must(w.st.Park(ctx, f, parkInput(o, r)))
	refused(r, "a parked")
	second := w.order(2)
	ended := w.place(second, 2)
	w.begin(f, ended)
	_, err := w.st.EndRun(ctx, f, doneInput(second, ended))
	w.must(err)
	refused(ended, "an ended")
}

func testFenceDoesNotCoverARunOfAnotherShard(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 8)
	f := w.take(copyA)
	n := uint64(1)
	for core.ShardOf(numbered[core.RunID](n), 8) == f.Shard {
		n++
	}
	r := w.place(w.order(n), n)
	if _, err := w.st.BeginRun(ctx, f, org, r); !errors.Is(err, runstate.ErrFenced) {
		t.Errorf("a fence for shard %d began a run of another shard: %v", f.Shard, err)
	}
}

func testClaimTakesFreeAndOverdueShards(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 3)
	if grants, err := w.st.ClaimShards(ctx, copyA, 3); err != nil || len(grants) != 0 {
		t.Fatalf("a copy without a lease got %v, %v", grants, err)
	}
	w.renew(copyA)
	first, err := w.st.ClaimShards(ctx, copyA, 2)
	w.must(err)
	if len(first) != 2 || !first[0].Previous.IsZero() || first[0].Epoch != 1 || first[0].PreviousEpoch != 0 {
		t.Fatalf("the first claim gave %+v", first)
	}

	w.clock.advance(lease - time.Millisecond)
	w.renew(copyB)
	rest, err := w.st.ClaimShards(ctx, copyB, 3)
	w.must(err)
	if len(rest) != 1 || rest[0].Shard != 2 {
		t.Fatalf("while the lease of A runs, B got %+v; want the free shard 2", rest)
	}

	w.clock.advance(time.Millisecond)
	taken, err := w.st.ClaimShards(ctx, copyB, 3)
	w.must(err)
	if len(taken) != 2 || taken[0].Previous != copyA || taken[0].Epoch != 2 || taken[0].PreviousEpoch != 1 {
		t.Fatalf("after the lease of A, B got %+v", taken)
	}

	// The lease of the dead copy stays readable: the takeover needs its last renewal.
	leases, err := w.st.Leases(ctx)
	w.must(err)
	if len(leases) != 2 || leases[0].Copy != copyA || !leases[0].RenewedAt.Before(leases[1].RenewedAt) {
		t.Errorf("Leases = %+v", leases)
	}
}

func testReleasedShardGetsAHigherEpoch(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	w.must(w.st.ReleaseShard(ctx, f))
	if held, shards, err := w.st.ShardsOf(ctx, copyA); err != nil || len(held) != 0 || shards != 1 {
		t.Errorf("after the release A has %+v of %d shards, %v; want nothing of 1", held, shards, err)
	}
	if again := w.take(copyA); again.Epoch != f.Epoch+1 {
		t.Errorf("the epoch went from %d to %d", f.Epoch, again.Epoch)
	}
}

// The row of a shard says who held it before, and whether that copy gave it away or died. The
// grant of a claim and the later answer of ShardsOf are the same.
func testAShardKeepsWhoHeldItBefore(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	claim := func(what string, id core.CopyID, want runstate.ShardGrant, takeover bool) core.Fence {
		t.Helper()
		w.renew(id)
		want.TakenAt = w.db.Now()
		got, err := w.st.ClaimShards(ctx, id, 1)
		if err != nil || len(got) != 1 || got[0] != want || got[0].Takeover() != takeover {
			t.Fatalf("%s: the claim gave %+v, %v; want %+v, a takeover: %t", what, got, err, want, takeover)
		}
		w.clock.advance(time.Second)
		if held, shards, err := w.st.ShardsOf(ctx, id); err != nil || shards != 1 || !slices.Equal(held, got) {
			t.Fatalf("%s: ShardsOf = %+v, %d, %v; want the grant %+v", what, held, shards, err, got)
		}
		return core.Fence{Copy: id, Epoch: want.Epoch}
	}
	release := func(f core.Fence) time.Time {
		t.Helper()
		at := w.db.Now()
		w.must(w.st.ReleaseShard(ctx, f))
		want := runstate.ShardRow{Epoch: f.Epoch, Previous: f.Copy, PreviousEpoch: f.Epoch, ReleasedAt: at}
		if row := w.db.Shards()[0]; row != want {
			t.Fatalf("a released shard is %+v, want %+v", row, want)
		}
		w.clock.advance(time.Second)
		return at
	}

	a := claim("nobody ever held it", copyA, runstate.ShardGrant{Epoch: 1}, false)
	at := release(a)
	claim("A gave it away", copyB, runstate.ShardGrant{Epoch: 2, Previous: copyA, PreviousEpoch: 1, ReleasedAt: at}, false)
	w.clock.advance(lease)
	c := claim("B died", copyC, runstate.ShardGrant{Epoch: 3, Previous: copyB, PreviousEpoch: 2}, true)
	at = release(c)
	claim("C gave it away and takes it back", copyC, runstate.ShardGrant{Epoch: 4, Previous: copyC, PreviousEpoch: 3, ReleasedAt: at}, false)
}

func testShardsOfListsWhatACopyHolds(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 5)
	w.renew(copyA)
	w.renew(copyB)
	first, err := w.st.ClaimShards(ctx, copyA, 2)
	w.must(err)
	_, err = w.st.ClaimShards(ctx, copyB, 1)
	w.must(err)
	last, err := w.st.ClaimShards(ctx, copyA, 5)
	w.must(err)
	w.clock.advance(2 * lease) // nobody claimed them, so A still holds them
	held, shards, err := w.st.ShardsOf(ctx, copyA)
	if want := append(first, last...); err != nil || shards != 5 || len(want) != 4 || !slices.Equal(held, want) {
		t.Errorf("ShardsOf A = %+v, %d, %v; want %+v", held, shards, err, want)
	}
	for _, id := range []core.CopyID{copyC, {}} {
		if held, shards, err := w.st.ShardsOf(ctx, id); err != nil || len(held) != 0 || shards != 5 {
			t.Errorf("ShardsOf %s = %+v, %d, %v; want nothing of 5 shards", id, held, shards, err)
		}
	}
}

// HolderOf is the read of one shard for Wake.
func testHolderOfNamesTheHolderOfOneShard(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	w.must(w.st.ReleaseShard(ctx, f))
	if l, epoch, err := w.st.HolderOf(ctx, 0); err != nil || !l.Copy.IsZero() || epoch != f.Epoch {
		t.Errorf("HolderOf a free shard = %+v, %d, %v", l, epoch, err)
	}
	w.take(copyA)
	if l, _, err := w.st.HolderOf(ctx, 0); err != nil || l.Copy != copyA {
		t.Errorf("HolderOf = %+v, %v", l, err)
	}
	if _, _, err := w.st.HolderOf(ctx, 1); !errors.Is(err, runstate.ErrNotFound) {
		t.Errorf("HolderOf a shard that is not there: %v", err)
	}
}

func testNobodyTakesOverRightAfterAPrimaryChange(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	w.clock.advance(lease)
	w.db.ChangePrimary()
	w.clock.advance(runstate.PrimaryGrace - time.Millisecond)
	w.renew(copyB)
	if grants, err := w.st.ClaimShards(ctx, copyB, 1); err != nil || len(grants) != 0 {
		t.Fatalf("B took %+v, %v inside the grace", grants, err)
	}
	// The old holder comes back and goes on under its epoch.
	w.renew(copyA)
	w.clock.advance(time.Millisecond)
	if grants, err := w.st.ClaimShards(ctx, copyB, 1); err != nil || len(grants) != 0 {
		t.Fatalf("B took %+v, %v from a holder with a lease", grants, err)
	}
	if _, err := w.st.RunsOfShard(ctx, f, runstate.RunCursor{}, 1); err != nil {
		t.Errorf("the old holder lost its shard: %v", err)
	}
}

func testHeldTimeRunsFromPlaceToPlace(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	a := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.clock.advance(500 * time.Millisecond) // before the engine begins, the place is held already
	w.begin(a, r)
	w.clock.advance(time.Second)
	w.must(w.st.Park(ctx, a, parkInput(o, r))) // 1.5 s
	w.clock.advance(time.Hour)                 // parked: nothing counts
	if got, err := w.st.SpentSeconds(ctx, org, o); err != nil || got != 1 {
		t.Fatalf("SpentSeconds = %d, %v; want 1", got, err)
	}

	w.renew(copyA) // nobody took the shard, so the epoch is the same
	w.must(w.db.ResumeRun(org, r, []byte("handle 2")))
	w.begin(a, r)
	w.clock.advance(4 * time.Second)
	w.renew(copyA) // the last sign of life
	w.clock.advance(3 * lease)
	b := w.take(copyB)
	crash := runstate.CrashInput{Org: org, Run: r, DeadCopy: copyA, EndedAt: w.db.Now().Add(-3 * lease)}
	w.must(w.st.CrashInterval(ctx, b, crash)) // 4 s, the gap counts for nobody
	w.clock.advance(2 * time.Second)
	w.must(w.st.CrashInterval(ctx, b, crash)) // a repeat changes nothing
	w.clock.advance(500 * time.Millisecond)

	res, err := w.st.EndRun(ctx, b, doneInput(o, r)) // 2.5 s
	w.must(err)
	if res.IntervalSeconds != 2 || res.SpentSeconds != 8 || res.AttemptsUsed != 1 || !res.EndedAt.Equal(w.db.Now()) {
		t.Errorf("EndRun = %+v; want 2 s of 8 s", res)
	}
	want := []core.IntervalEnd{core.IntervalParked, core.IntervalCrash, core.IntervalEnded}
	intervals := w.db.Intervals(org, r)
	if len(intervals) != len(want) {
		t.Fatalf("%d intervals, want %d: %+v", len(intervals), len(want), intervals)
	}
	for i, iv := range intervals {
		if iv.Cause != want[i] || int(iv.Segment) != i+1 || iv.Attempt != 1 {
			t.Errorf("interval %d is %+v, want the cause %s", i, iv, want[i])
		}
	}
	if row := w.runRow(r); string(row.JobHandle) != "handle 2" {
		t.Errorf("the job handle after the resume is %q", row.JobHandle)
	}
}

// A gives its shard away, B dies with it, and A takes it back. The open interval is A's own
// old one; it must still end at the last sign of life of B.
func testCrashAfterAHandOverEndsTheIntervalOfAnEarlierCopy(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	a := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(a, r)
	w.clock.advance(2 * time.Second)
	w.must(w.st.ReleaseShard(ctx, a))
	w.take(copyB)
	lastSign := w.db.Now()
	w.clock.advance(time.Minute)
	a = w.take(copyA)
	w.must(w.st.CrashInterval(ctx, a, runstate.CrashInput{Org: org, Run: r, DeadCopy: copyB, EndedAt: lastSign}))
	if got, err := w.st.SpentSeconds(ctx, org, o); err != nil || got != 2 {
		t.Errorf("SpentSeconds = %d, %v; want 2, the minute counts for nobody", got, err)
	}
}

// A planned hand-over leaves the interval open. The next holder ends it at the release, also
// when it is the copy that gave the shard away: the gap counts for nobody.
func testTheIntervalEndsAtTheReleaseAfterAHandOver(t *testing.T, mk Maker) {
	for name, next := range map[string]core.CopyID{"to another copy": copyB, "back to the same copy": copyA} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, mk, 1)
			a := w.take(copyA)
			o := w.order(1)
			r := w.place(o, 1)
			w.begin(a, r)
			w.clock.advance(2 * time.Second)
			w.must(w.st.ReleaseShard(ctx, a)) // 2 s
			w.clock.advance(time.Minute)
			f := w.take(next)
			held, _, err := w.st.ShardsOf(ctx, next)
			w.must(err)
			w.clock.advance(time.Second)
			crash := runstate.CrashInput{Org: org, Run: r, DeadCopy: held[0].Previous, EndedAt: held[0].ReleasedAt}
			w.must(w.st.CrashInterval(ctx, f, crash))
			w.clock.advance(3 * time.Second)
			w.must(w.st.CrashInterval(ctx, f, crash)) // a repeat changes nothing
			res, err := w.st.EndRun(ctx, f, doneInput(o, r))
			w.must(err)
			if res.IntervalSeconds != 3 || res.SpentSeconds != 5 {
				t.Errorf("EndRun = %+v; want 3 s of 5 s", res)
			}
			intervals := w.db.Intervals(org, r)
			if len(intervals) != 2 || intervals[0].Cause != core.IntervalCrash || !intervals[0].EndedAt.Equal(held[0].ReleasedAt) {
				t.Errorf("the intervals are %+v, want the first one to end at %s", intervals, held[0].ReleasedAt)
			}
		})
	}
}

// The last sign of life of B is older than the interval: B renewed its lease, then the run got
// its place under A, and only then B took the shard and died. The gap still counts for nobody.
func testCrashIsSeenWhenTheLastSignIsOlderThanTheInterval(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	a := w.take(copyA)
	w.renew(copyB)
	lastSign := w.db.Now()
	w.clock.advance(time.Second)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(a, r)
	w.clock.advance(time.Second)
	w.must(w.st.ReleaseShard(ctx, a))
	if grants, err := w.st.ClaimShards(ctx, copyB, 1); err != nil || len(grants) != 1 {
		t.Fatalf("B got %+v, %v; want the shard", grants, err)
	}
	w.clock.advance(lease)
	a = w.take(copyA)
	w.must(w.st.CrashInterval(ctx, a, runstate.CrashInput{Org: org, Run: r, DeadCopy: copyB, EndedAt: lastSign}))
	w.clock.advance(3 * time.Second)
	res, err := w.st.EndRun(ctx, a, doneInput(o, r))
	w.must(err)
	if res.IntervalSeconds != 3 || res.SpentSeconds != 3 {
		t.Errorf("EndRun = %+v; want 3 s, the gap counts for nobody", res)
	}
}

// The last sign of life of A is a journal time from a clock that runs ahead. A repeat comes
// after that time and must not cut the interval of the living holder.
func testRepeatedCrashChangesNothingWhenTheLastSignRunsAhead(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	a := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(a, r)
	w.clock.advance(2 * lease)
	b := w.take(copyB)
	crash := runstate.CrashInput{Org: org, Run: r, DeadCopy: copyA, EndedAt: w.db.Now().Add(3 * time.Second)}
	w.must(w.st.CrashInterval(ctx, b, crash))
	intervals, writes := w.db.Intervals(org, r), w.written()
	if len(intervals) != 2 {
		t.Fatalf("after the crash the intervals are %+v; want 2", intervals)
	}

	w.clock.advance(5 * time.Second)
	w.must(w.st.CrashInterval(ctx, b, crash))
	if got := w.db.Intervals(org, r); !reflect.DeepEqual(got, intervals) || w.written() != writes {
		t.Errorf("a repeat changed the intervals from %+v to %+v", intervals, got)
	}
	res, err := w.st.EndRun(ctx, b, doneInput(o, r))
	w.must(err)
	if res.IntervalSeconds != 5 {
		t.Errorf("EndRun = %+v; want the 5 s that B held", res)
	}
}

func testSandboxSecondsAddUpBesideTheHeldTime(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(f, r)
	spent := func(want int64) {
		t.Helper()
		if got, err := w.st.SpentSeconds(ctx, org, o); err != nil || got != want {
			t.Errorf("SpentSeconds = %d, %v; want %d", got, err, want)
		}
	}
	w.clock.advance(12 * time.Second)
	w.must(w.st.NoteSandboxSeconds(ctx, f, org, r, 5))
	w.must(w.st.NoteSandboxSeconds(ctx, f, org, r, 7))
	writes := w.written()
	w.must(w.st.NoteSandboxSeconds(ctx, f, org, r, 7)) // the note again: the run has held 12 s, and all are noted
	if w.written() != writes {
		t.Errorf("the repeated note wrote: %+v", w.written())
	}
	if err := w.st.NoteSandboxSeconds(ctx, f, org, r, -1); !errors.Is(err, runstate.ErrInput) {
		t.Errorf("a negative number of seconds: %v, want ErrInput", err)
	}
	if got := w.db.Intervals(org, r); len(got) != 1 || !got[0].Open() || got[0].SandboxSeconds != 12 {
		t.Errorf("the intervals are %+v; want one open interval with 12 s of sandbox time", got)
	}
	spent(0)
	w.clock.advance(3 * time.Second)
	w.must(w.st.Park(ctx, f, parkInput(o, r)))
	w.clock.advance(time.Hour) // parked: the run holds nothing
	w.must(w.db.ResumeRun(org, r, nil))
	w.begin(f, r)
	w.clock.advance(2 * time.Second)
	w.must(w.st.NoteSandboxSeconds(ctx, f, org, r, 60))
	if got := w.db.Intervals(org, r); len(got) != 2 || got[0].SandboxSeconds+got[1].SandboxSeconds != 17 {
		t.Errorf("the intervals are %+v; want the 17 s the run has held, over both", got)
	}
	_, err := w.st.EndRun(ctx, f, doneInput(o, r))
	w.must(err)
	spent(17)
}

func testSecondEndFindsTheFirst(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(f, r)
	w.clock.advance(3 * time.Second)
	first, err := w.st.EndRun(ctx, f, doneInput(o, r))
	w.must(err)
	row, order, writes := w.runRow(r), w.orderRow(o), w.written()

	w.clock.advance(5 * time.Second)
	second, err := w.st.EndRun(ctx, f, doneInput(o, r))
	if err != nil || second != first {
		t.Errorf("the second end gave %+v, %v; want %+v", second, err, first)
	}
	other := doneInput(o, r)
	other.Outcome, other.OrderState, other.Evidence = core.OutcomeStopped, core.OrderCancelled, nil
	if third, err := w.st.EndRun(ctx, f, other); !errors.Is(err, runstate.ErrState) || third != first {
		t.Errorf("an end with another outcome gave %+v, %v", third, err)
	}
	if err := w.st.Park(ctx, f, parkInput(o, r)); !errors.Is(err, runstate.ErrState) {
		t.Errorf("an ended run parked: %v", err)
	}
	if !reflect.DeepEqual(row, w.runRow(r)) || !reflect.DeepEqual(order, w.orderRow(o)) || writes != w.written() {
		t.Error("a second end changed the store")
	}
	if order.State != core.OrderDone || order.ClosedAt.IsZero() || len(order.Evidence) == 0 {
		t.Errorf("the order is %+v", order)
	}
}

func testParkedRunStopsWithoutAPlace(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(f, r)
	w.clock.advance(time.Second)
	in := parkInput(o, r)
	in.DueAt, in.DueKind, in.CheckpointRef = w.db.Now().Add(time.Hour), core.DueApprovalDeadline, "files/1"
	w.must(w.st.Park(ctx, f, in))
	w.must(w.st.Park(ctx, f, in)) // a repeat
	if order := w.orderRow(o); order.State != core.OrderParked || order.DueKind != core.DueApprovalDeadline {
		t.Errorf("the parked order is %+v", order)
	}
	if err := w.st.NoteSandboxSeconds(ctx, f, org, r, 1); !errors.Is(err, runstate.ErrState) {
		t.Errorf("a parked run noted sandbox time: %v", err)
	}

	seq, err := w.db.NoteSignal(org, r)
	w.must(err)
	page, err := w.st.RunsOfShard(ctx, f, runstate.RunCursor{}, 5)
	if err != nil || len(page) != 1 || page[0].ID != r {
		t.Fatalf("a parked run with a stop is not in the sweep: %+v, %v", page, err)
	}
	w.must(w.st.AckSignals(ctx, f, org, r, seq))
	res, err := w.st.EndRun(ctx, f, runstate.EndInput{
		Org: org, Run: r, Order: o, Outcome: core.OutcomeStopped, OrderState: core.OrderCancelled,
	})
	if err != nil || res.IntervalSeconds != 0 || res.SpentSeconds != 1 {
		t.Errorf("EndRun = %+v, %v; want no interval and 1 s", res, err)
	}
	row, order := w.runRow(r), w.orderRow(o)
	if len(w.db.Intervals(org, r)) != 1 || row.CheckpointRef != "files/1" || row.LastNumber != in.LastNumber {
		t.Errorf("the stopped run is %+v", row)
	}
	if !order.DueAt.IsZero() || order.State != core.OrderCancelled {
		t.Errorf("the stopped order is %+v", order)
	}
}

func testOrderClosedOutsideStaysAsItWasClosed(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(f, r)
	w.must(w.db.MoveOrder(org, o, core.OrderCancelled))
	closed := w.orderRow(o)
	if err := w.st.Park(ctx, f, parkInput(o, r)); !errors.Is(err, runstate.ErrState) {
		t.Errorf("the run of a closed order parked: %v", err)
	}
	w.clock.advance(time.Second)
	_, err := w.st.EndRun(ctx, f, doneInput(o, r))
	w.must(err)
	if got := w.orderRow(o); !reflect.DeepEqual(got, closed) {
		t.Errorf("a cancelled order became %+v", got)
	}
	if row := w.runRow(r); row.State != core.RunEnded {
		t.Errorf("the run lives on: %+v", row)
	}
}

func testNextAttemptCountsOnTheSameOrder(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	first := w.place(o, 1)
	w.begin(f, first)
	w.clock.advance(3 * time.Second)
	failed := runstate.EndInput{Org: org, Run: first, Order: o, Outcome: core.OutcomeFailed, OrderState: core.OrderQueued}
	res, err := w.st.EndRun(ctx, f, failed)
	w.must(err)

	second := w.place(o, 2)
	w.begin(f, second)
	w.clock.advance(4 * time.Second)
	if again, err := w.st.EndRun(ctx, f, failed); err != nil || again != res {
		t.Errorf("a repeat during the next attempt gave %+v, %v; want %+v", again, err, res)
	}
	last, err := w.st.EndRun(ctx, f, doneInput(o, second))
	w.must(err)
	if last.AttemptsUsed != 2 || last.SpentSeconds != 7 || last.IntervalSeconds != 4 {
		t.Errorf("the second attempt ended with %+v", last)
	}
	if row := w.orderRow(o); row.AttemptsUsed != 2 || row.State != core.OrderDone {
		t.Errorf("the order is %+v", row)
	}
}

func testPlanAndSettleChanges(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	one := change(o, r, f.Epoch, 1, 1, core.ScopeOutside)
	two := change(o, r, f.Epoch, 1, 2, core.ScopeInside)
	three := change(o, r, f.Epoch, 1, 3, core.ScopeOutside)
	if _, err := w.st.PlanChanges(ctx, f, org, []runstate.ChangePlan{one}, runstate.Flags{}); !errors.Is(err, runstate.ErrState) {
		t.Fatalf("a run that has not begun planned a change: %v", err)
	}
	w.begin(f, r)

	stranger := three
	stranger.Order = numbered[core.OrderID](99)
	if _, err := w.st.PlanChanges(ctx, f, org, []runstate.ChangePlan{one, stranger}, runstate.Flags{}); !errors.Is(err, runstate.ErrInput) {
		t.Fatalf("a change for another order was planned: %v", err)
	}
	if rows, err := w.st.ChangesOfOrder(ctx, org, o); err != nil || len(rows) != 0 {
		t.Fatalf("a refused step wrote %+v, %v", rows, err)
	}

	out, err := w.st.PlanChanges(ctx, f, org, []runstate.ChangePlan{one, two}, runstate.Flags{})
	w.must(err)
	if out[0].Result != runstate.PlanWritten || out[1].Result != runstate.PlanWritten {
		t.Fatalf("new plans came back as %+v", out)
	}
	w.must(w.st.SettleChange(ctx, f, org, one.Key, core.ChangeUnknown, ""))
	w.must(w.st.SettleChange(ctx, f, org, one.Key, core.ChangeDone, "result 1"))
	w.must(w.st.SettleChange(ctx, f, org, one.Key, core.ChangeDone, "result 2"))
	w.must(w.st.SettleChange(ctx, f, org, two.Key, core.ChangeDone, "result 3"))
	if err := w.st.SettleChange(ctx, f, org, one.Key, core.ChangeRefused, ""); !errors.Is(err, runstate.ErrState) {
		t.Errorf("a change that was made is refused now: %v", err)
	}
	if err := w.st.SettleChange(ctx, f, org, three.Key, core.ChangeDone, ""); !errors.Is(err, runstate.ErrNotFound) {
		t.Errorf("a change nobody planned was settled: %v", err)
	}

	one.Digest = core.DigestOf("docs__write", []byte(`{"other":true}`))
	out, err = w.st.PlanChanges(ctx, f, org, []runstate.ChangePlan{one, three}, runstate.Flags{})
	w.must(err)
	if out[0].Result != runstate.PlanExists || out[0].Row.ResultRef != "result 1" || out[0].Row.Digest == one.Digest {
		t.Errorf("a plan that exists came back as %+v; want the first row", out[0])
	}
	if out[1].Result != runstate.PlanWritten {
		t.Errorf("a new plan beside an old one came back as %+v", out[1])
	}
	rows, err := w.st.ChangesOfOrder(ctx, org, o)
	w.must(err)
	if len(rows) != 3 || rows[0].Key != one.Key || rows[1].Key != two.Key || rows[2].State != core.ChangePlanned {
		t.Fatalf("the rows of the order are %+v", rows)
	}
	if rows[1].ResultRef != "" {
		t.Error("the result of an inside change is stored; it is read from the owner")
	}
}

func testSignalsAreAcknowledgedOnlyWhenCounted(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	r := w.place(w.order(1), 1)
	for range 2 {
		_, err := w.db.NoteSignal(org, r)
		w.must(err)
	}
	w.must(w.st.AckSignals(ctx, f, org, r, 2))
	w.must(w.st.AckSignals(ctx, f, org, r, 1))
	if row := w.runRow(r); row.SignalApplied != 2 {
		t.Errorf("SignalApplied went back to %d", row.SignalApplied)
	}
	if err := w.st.AckSignals(ctx, f, org, r, 3); !errors.Is(err, runstate.ErrState) {
		t.Errorf("a signal nobody sent was acknowledged: %v", err)
	}
}

func testSweepGoesPageByPage(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	const n = 7
	for i := uint64(n); i > 0; i-- { // placed in another order than they are read
		w.place(w.order(i), i)
	}
	ended, parked := numbered[core.RunID](3), numbered[core.RunID](5)
	w.begin(f, ended)
	_, err := w.st.EndRun(ctx, f, doneInput(numbered[core.OrderID](3), ended))
	w.must(err)
	w.begin(f, parked)
	in := parkInput(numbered[core.OrderID](5), parked)
	in.DueAt = w.db.Now().Add(time.Second)
	w.must(w.st.Park(ctx, f, in))

	sweep := func() []uint64 {
		var got []uint64
		var after runstate.RunCursor
		for {
			page, err := w.st.RunsOfShard(ctx, f, after, 2)
			w.must(err)
			if len(page) == 0 {
				return got
			}
			for _, row := range page {
				got = append(got, uint64(row.ID[15]))
				after = runstate.RunCursor{Org: row.Org, Run: row.ID}
			}
		}
	}
	if got, want := sweep(), []uint64{1, 2, 4, 6, 7}; !reflect.DeepEqual(got, want) {
		t.Errorf("the sweep found %v, want %v", got, want)
	}
	w.clock.advance(time.Second)
	if got, want := sweep(), []uint64{1, 2, 4, 5, 6, 7}; !reflect.DeepEqual(got, want) {
		t.Errorf("when run 5 is due the sweep found %v, want %v", got, want)
	}
	if _, err := w.st.RunsOfShard(ctx, f, runstate.RunCursor{}, 0); !errors.Is(err, runstate.ErrInput) {
		t.Errorf("a page of no runs: %v", err)
	}
}

// A list carries no job handle (runstate.Store): the runs of a shard belong to many organizations, and a handle proves the
// rights of a run. Whoever needs it reads the one run, with Run or with BeginRun.
func testAListCarriesNoJobHandle(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	const handle = "the job handle"
	placed, running, parked := numbered[core.RunID](1), numbered[core.RunID](2), numbered[core.RunID](3)
	for i, id := range []core.RunID{placed, running, parked} {
		o := w.order(uint64(i + 1))
		w.must(w.db.PlaceRun(runstate.RunRow{
			Org: org, ID: id, Order: o, Loop: core.LoopEngine, Manifest: []byte(`{"format":1}`), JobHandle: []byte(handle),
		}))
	}
	begun, err := w.st.BeginRun(ctx, f, org, running)
	w.must(err)
	if string(begun.JobHandle) != handle {
		t.Errorf("BeginRun gives the job handle %q", begun.JobHandle)
	}
	w.begin(f, parked)
	in := parkInput(numbered[core.OrderID](3), parked)
	in.DueAt = w.db.Now()
	w.must(w.st.Park(ctx, f, in))

	page, err := w.st.RunsOfShard(ctx, f, runstate.RunCursor{}, 10)
	w.must(err)
	if len(page) != 3 {
		t.Fatalf("the list holds %d runs, want 3", len(page))
	}
	for _, row := range page {
		if len(row.JobHandle) != 0 {
			t.Errorf("the list carries the job handle %q of the %s run %s", row.JobHandle, row.State, row.ID)
		}
	}
	for _, id := range []core.RunID{placed, running, parked} {
		if got := w.runRow(id).JobHandle; string(got) != handle {
			t.Errorf("the run %s read alone has the job handle %q", id, got)
		}
	}
}

func testNothingCrossesOrganizations(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(f, r)
	other := core.OrgID{0xb2}
	_, orderErr := w.st.Order(ctx, other, o)
	_, spentErr := w.st.SpentSeconds(ctx, other, o)
	_, changesErr := w.st.ChangesOfOrder(ctx, other, o)
	_, beginErr := w.st.BeginRun(ctx, f, other, r)
	end := doneInput(o, r)
	end.Org = other
	_, endErr := w.st.EndRun(ctx, f, end)
	for name, err := range map[string]error{
		"Order": orderErr, "SpentSeconds": spentErr, "ChangesOfOrder": changesErr, "BeginRun": beginErr, "EndRun": endErr,
	} {
		if !errors.Is(err, runstate.ErrNotFound) {
			t.Errorf("%s for another organization: %v, want ErrNotFound", name, err)
		}
	}
}

func testCallerCannotChangeTheStoreThroughARow(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	r := w.place(w.order(1), 1)
	row, err := w.st.BeginRun(ctx, f, org, r)
	w.must(err)
	row.Manifest[0] = 'x'
	if got := w.runRow(r); got.Manifest[0] == 'x' {
		t.Error("a caller changed the stored manifest")
	}
}

// The race detector runs over this test. Of many tasks that want the same thing at the same
// moment, one gets it.
func testOnlyOneWinsWhenTasksRace(t *testing.T, mk Maker) {
	const tasks = 16
	w := newWorld(t, mk, 64)
	copies := make([]core.CopyID, tasks)
	for i := range copies {
		copies[i] = numbered[core.CopyID](uint64(i + 1))
		w.renew(copies[i])
	}
	together := func(fn func(i int)) {
		var wg sync.WaitGroup
		for i := range tasks {
			wg.Add(1)
			go func() {
				defer wg.Done()
				fn(i)
			}()
		}
		wg.Wait()
	}

	grants := make([][]runstate.ShardGrant, tasks)
	together(func(i int) {
		g, err := w.st.ClaimShards(ctx, copies[i], 9)
		if err != nil {
			t.Error(err)
		}
		grants[i] = g
	})
	fences := map[core.RunShard]core.Fence{}
	for i, list := range grants {
		for _, g := range list {
			if other, twice := fences[g.Shard]; twice {
				t.Errorf("shard %d went to %s and %s", g.Shard, other.Copy, copies[i])
			}
			fences[g.Shard] = core.Fence{Shard: g.Shard, Copy: copies[i], Epoch: g.Epoch}
		}
	}
	if len(fences) != 64 {
		t.Fatalf("%d of 64 shards were taken", len(fences))
	}

	o := w.order(1)
	r := w.place(o, 1)
	f := fences[core.ShardOf(r, 64)]
	w.begin(f, r)
	before := w.writes()
	results := make([]runstate.PlanResult, tasks)
	together(func(i int) {
		out, err := w.st.PlanChanges(ctx, f, org, []runstate.ChangePlan{change(o, r, f.Epoch, 1, 1, core.ScopeInside)}, runstate.Flags{})
		if err != nil {
			t.Error(err)
			return
		}
		results[i] = out[0].Result
	})
	written := 0
	for _, res := range results {
		if res == runstate.PlanWritten {
			written++
		}
	}
	together(func(int) {
		if _, err := w.st.EndRun(ctx, f, doneInput(o, r)); err != nil {
			t.Error(err)
		}
	})
	if steps := w.writes().Steps - before.Steps; written != 1 || w.counts() && steps != 2 {
		t.Errorf("one key was written %d times, one plan and one end took %d steps", written, steps)
	}
}

// The result of a command of the sandbox is stored when the sandbox is lost, also when the row says already that the command is
// done: it takes the first result that comes, and no other. An inside change keeps none, because its owner has it (FG39, FG58).
func testARowOfTheSandboxTakesItsResultLater(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(f, r)
	command, inside := change(o, r, f.Epoch, 1, 1, core.ScopeInside), change(o, r, f.Epoch, 1, 2, core.ScopeInside)
	command.Sandbox = true
	_, err := w.st.PlanChanges(ctx, f, org, []runstate.ChangePlan{command, inside}, runstate.Flags{})
	w.must(err)
	for _, result := range []string{"", "first", "second", ""} {
		w.must(w.st.SettleChange(ctx, f, org, command.Key, core.ChangeDone, result))
		w.must(w.st.SettleChange(ctx, f, org, inside.Key, core.ChangeDone, result))
	}
	rows, err := w.st.ChangesOfOrder(ctx, org, o)
	w.must(err)
	if len(rows) != 2 || rows[0].ResultRef != "first" || rows[1].ResultRef != "" {
		t.Errorf("the rows are %+v", rows)
	}
}

// The end of a run marks the row when nobody listed the journal, in the same step (FG34). Only the first end counts. The marked
// runs are found page by page, and the mark goes when the journal was listed.
func testAJournalThatWasNotListedLeavesAMark(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	var runs []core.RunID
	for n := uint64(1); n <= 4; n++ {
		o := w.order(n)
		r := w.place(o, n)
		w.begin(f, r)
		in := doneInput(o, r)
		in.JournalNotListed = n != 3
		_, err := w.st.EndRun(ctx, f, in)
		w.must(err)
		in.JournalNotListed = n == 3
		_, err = w.st.EndRun(ctx, f, in) // a repeat
		w.must(err)
		runs = append(runs, r)
	}
	page := func(after core.RunID, limit int, want ...core.RunID) {
		t.Helper()
		got, err := w.st.JournalsNotListed(ctx, runstate.RunCursor{Org: org, Run: after}, limit)
		w.must(err)
		var ids []core.RunID
		for _, r := range got {
			if r.Org != org || r.RunShard != f.Shard {
				t.Errorf("a marked run is %+v", r)
			}
			ids = append(ids, r.Run)
		}
		if !slices.Equal(ids, want) {
			t.Errorf("after %s come %v, want %v", after, ids, want)
		}
	}
	page(core.RunID{}, 2, runs[0], runs[1])
	page(runs[1], 2, runs[3])
	if _, err := w.st.JournalsNotListed(ctx, runstate.RunCursor{}, 0); !errors.Is(err, runstate.ErrInput) {
		t.Errorf("a page of no runs: %v", err)
	}

	if err := w.st.NoteListed(ctx, f, core.OrgID{0xb2}, runs[0]); !errors.Is(err, runstate.ErrNotFound) {
		t.Errorf("another organization took the mark away: %v", err)
	}
	w.must(w.st.NoteListed(ctx, f, org, runs[0]))
	page(core.RunID{}, 9, runs[1], runs[3])
	before := w.written()
	w.must(w.st.NoteListed(ctx, f, org, runs[0]))
	if after := w.written(); !reflect.DeepEqual(before, after) {
		t.Errorf("a repeat wrote: %+v, then %+v", before, after)
	}
}

// What a run notes about machines that may be taken back never goes down, lost time is at most the held time, and the lost
// time of an order is that of all its attempts.
func testSpareNotesOnlyGrow(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	first := w.place(o, 1)
	w.begin(f, first)
	lost := func(want int64) {
		t.Helper()
		if got, err := w.st.FaultSeconds(ctx, org, o); err != nil || got != want {
			t.Errorf("FaultSeconds = %d, %v; want %d", got, err, want)
		}
	}
	noted := func(r core.RunID, want runstate.SpareRecord) {
		t.Helper()
		if got := w.runRow(r).SpareRecord; got != want {
			t.Errorf("the run notes %+v, want %+v", got, want)
		}
	}
	w.clock.advance(12 * time.Second)
	w.must(w.st.NoteSpare(ctx, f, org, first, runstate.SpareRecord{Repeating: true}))
	noted(first, runstate.SpareRecord{SpareUsed: true, Repeating: true})
	w.must(w.st.NoteSpare(ctx, f, org, first, runstate.SpareRecord{FaultSeconds: 100, RedoThrough: 5}))
	all := runstate.SpareRecord{SpareUsed: true, FaultSeconds: 12, RedoThrough: 5}
	noted(first, all)
	writes := w.written()
	w.must(w.st.NoteSpare(ctx, f, org, first, runstate.SpareRecord{FaultSeconds: 3, RedoThrough: 2}))
	noted(first, all)
	if w.written() != writes {
		t.Errorf("a note of less wrote: %+v", w.written())
	}
	below := runstate.SpareRecord{FaultSeconds: -1}
	if err := w.st.NoteSpare(ctx, f, org, first, below); !errors.Is(err, runstate.ErrInput) {
		t.Errorf("less than no time: %v, want ErrInput", err)
	}
	if _, err := w.st.FaultSeconds(ctx, core.OrgID{0xb2}, o); !errors.Is(err, runstate.ErrNotFound) {
		t.Errorf("the order of another organization: %v, want ErrNotFound", err)
	}
	_, err := w.st.EndRun(ctx, f, runstate.EndInput{Org: org, Run: first, Order: o, Outcome: core.OutcomeFailed, OrderState: core.OrderQueued})
	w.must(err)
	second := w.place(o, 2)
	w.begin(f, second)
	w.clock.advance(4 * time.Second)
	w.must(w.st.NoteSpare(ctx, f, org, second, runstate.SpareRecord{FaultSeconds: 3}))
	lost(15)
}

// A handle that cannot be opened is told apart from one that never will be, and neither answer writes anything
// (runstate.ErrHandle). The list of the shard still shows the run.
func testAHandleThatDoesNotOpenWritesNothing(t *testing.T, mk Maker) {
	for name, lost := range map[string]bool{"not now": false, "never": true} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, mk, 1)
			f := w.take(copyA)
			r := w.place(w.order(1), 1)
			why := runstate.ErrHandle
			if lost {
				why = runstate.ErrHandleLost
			}
			before, intervals := w.runRow(r), w.db.Intervals(org, r)
			w.must(w.db.SetHandleFault(org, r, why))
			_, beginErr := w.st.BeginRun(ctx, f, org, r)
			_, readErr := w.st.Run(ctx, org, r)
			for name, err := range map[string]error{"BeginRun": beginErr, "Run": readErr} {
				if !errors.Is(err, runstate.ErrHandle) || errors.Is(err, runstate.ErrHandleLost) != lost {
					t.Errorf("%s: %v, want the answer %v", name, err, why)
				}
			}
			page, err := w.st.RunsOfShard(ctx, f, runstate.RunCursor{}, 10)
			w.must(err)
			if len(page) != 1 {
				t.Errorf("the list holds %d runs, want 1", len(page))
			}
			w.must(w.db.SetHandleFault(org, r, nil)) // Run gives the row only with a handle that opens
			if after := w.runRow(r); after.State != before.State || !slices.Equal(w.db.Intervals(org, r), intervals) {
				t.Errorf("the run went from %s to %s, or its intervals changed", before.State, after.State)
			}
		})
	}
}

// A run that was never begun is parked for its handle and for no other reason, and a resume brings it a new one.
func testAPlacedRunParksOnlyForItsHandle(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.must(w.db.SetHandleFault(org, r, runstate.ErrHandle))
	in := parkInput(o, r)
	in.LastEpoch, in.LastNumber = 0, 0
	if err := w.st.Park(ctx, f, in); !errors.Is(err, runstate.ErrState) {
		t.Errorf("a placed run parked for %s: %v, want ErrState", in.Reason, err)
	}
	in.Reason = core.ParkHandleUnavailable
	w.must(w.st.Park(ctx, f, in))
	w.must(w.st.Park(ctx, f, in)) // the answer of the first one was lost
	w.must(w.db.SetHandleFault(org, r, nil))
	if row := w.runRow(r); row.State != core.RunParked || row.ParkReason != core.ParkHandleUnavailable {
		t.Errorf("the run is %s for %s", row.State, row.ParkReason)
	}
	for _, iv := range w.db.Intervals(org, r) {
		if iv.EndedAt.IsZero() {
			t.Error("the parked run still has an open interval")
		}
	}
	w.must(w.db.ResumeRun(org, r, []byte("handle 2")))
	row, err := w.st.BeginRun(ctx, f, org, r)
	w.must(err)
	if string(row.JobHandle) != "handle 2" {
		t.Errorf("the job handle after the resume is %q", row.JobHandle)
	}
}

// An ended run may carry no handle, and reading it does not fail for that.
func testAnEndedRunNeedsNoHandle(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(f, r)
	_, err := w.st.EndRun(ctx, f, doneInput(o, r))
	w.must(err)
	w.must(w.db.SetHandleFault(org, r, runstate.ErrHandleLost))
	row, err := w.st.Run(ctx, org, r)
	w.must(err)
	if row.State != core.RunEnded {
		t.Errorf("the run is %s", row.State)
	}
}
