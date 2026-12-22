package shard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/sim/kernel"
)

// The engine sees a Keeper through this interface.
var _ interface {
	Valid() bool
	Fence(core.RunShard) (core.Fence, bool)
} = (*Keeper)(nil)

var (
	idA = core.CopyID{0xa}
	idB = core.CopyID{0xb}
)

// shardsOf returns the shards a copy acts for.
func (r *rig) shardsOf(m *member) []core.RunShard {
	var out []core.RunShard
	for _, row := range r.db.Shards() {
		if _, ok := r.acts(m, row.Shard); ok {
			out = append(out, row.Shard)
		}
	}
	return out
}

// want checks at a moment which shards a copy acts for.
func (r *rig) want(t *testing.T, at time.Duration, m *member, shards ...core.RunShard) {
	r.at(at, func() {
		if got := r.shardsOf(m); !slices.Equal(got, shards) {
			t.Errorf("at %s %s acts for the shards %v, want %v", at, m.name, got, shards)
		}
	})
}

// after returns the events of a kind that fell after a moment.
func (e *engine) after(at time.Duration, what string) []event {
	return slices.DeleteFunc(e.all(what), func(ev event) bool { return ev.at <= at })
}

func TestNothingStartsAfterSevenSecondsWithoutARenewal(t *testing.T) {
	r := newRig(kernel.New(1), 2)
	a := r.add("a", idA, Config{})
	// The renewals of 0 s and 3 s are confirmed, the second one only at 8 s. From the third on
	// every one fails, half of them after the store has carried them out.
	r.w.OnPoint("a", "runstate/RenewLease"+answerPoint, kernel.Delay(5*time.Second).OnlyNth(2))
	a.line.fail = func(method string, n int) breakage {
		switch {
		case method != "RenewLease" || n <= 2:
			return works
		case n%2 == 0:
			return answerLost
		}
		return requestLost
	}
	a.k.Start()

	const end = 10 * time.Second // 3 s + 7 s, and not 8 s + 7 s
	r.at(end-time.Millisecond, func() {
		if !a.k.Valid() {
			t.Error("the lease stopped counting before 7 s had passed since the renewal was sent")
		}
	})
	r.w.Check("7 s", func() error {
		if r.w.Now() >= end && a.k.Valid() {
			return errors.New("the lease still counts 7 s after the last confirmed renewal was sent")
		}
		return nil
	})
	r.run(t, 40*time.Second)

	// Between 7 s and 8 s the first renewal no longer counted, and the second was not confirmed yet.
	stops := a.owner.all("suspend")
	if len(stops) != 2 || stops[0].at != 7*time.Second || stops[1].at != end {
		t.Errorf("the owner was suspended at %v, want 7 s and 10 s", stops)
	}
	if n := len(a.owner.changes); n == 0 || a.owner.changes[n-1] >= end {
		t.Errorf("the last of %d changes began at %v, want one before 10 s", n, a.owner.changes[max(n-1, 0):])
	}
	if s := a.k.Snapshot(); s.Valid || s.Held != 2 || s.Renewals != 2 || s.RenewalsFailed == 0 || s.Suspensions != 2 ||
		s.RenewTime != 5*time.Second || s.RenewTimeMax != 5*time.Second {
		t.Errorf("snapshot %+v", s)
	}
}

func TestACopyThatSleptDoesNothingAfterWaking(t *testing.T) {
	const asleep, awake = 20 * time.Second, 50 * time.Second
	r := newRig(kernel.New(2), 4)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	a.k.Start()
	b.k.Start()
	r.at(asleep, func() { r.w.Freeze("a", awake-asleep) })
	r.w.Check("asleep", func() error {
		if now := r.w.Now(); now >= asleep+defaultStopAfter && now < awake && a.k.Valid() {
			return errors.New("the copy that sleeps still trusts its lease")
		}
		return nil
	})
	r.run(t, 80*time.Second)

	// A change that began before the sleep is over. The next one waits for the check.
	back := a.owner.after(asleep, "resume")
	if len(back) != 1 || back[0].at < awake {
		t.Fatalf("the copy resumed at %v, want once after %s", back, awake)
	}
	for _, at := range a.owner.changes {
		if at > asleep && at < back[0].at {
			t.Errorf("a change began at %s, before the copy had proved its lease again", at)
		}
	}
	lost := a.owner.after(asleep, "lose")
	if len(lost) != 2 || a.k.Snapshot().ShardsLost != 2 {
		t.Errorf("the copy lost %v, want the two shards it had", lost)
	}
	// Later the copies share again.
	if n := len(r.shardsOf(a)); n != 2 {
		t.Errorf("at the end the copy has %d shards, want 2", n)
	}
}

func TestTakeoverCarriesTheLastRenewal(t *testing.T) {
	r := newRig(kernel.New(3), 4)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	a.owner.runs = 7
	a.k.Start()
	b.k.Start()
	r.at(20*time.Second, func() { r.w.Kill("a") })
	began := r.db.Now()
	r.run(t, 40*time.Second)

	// The last renewal went out at 18 s, so the lease was over at 28 s.
	last := began.Add(18 * time.Second)
	took := b.owner.after(20*time.Second, "adopt")
	if len(took) != 2 {
		t.Fatalf("b adopted %d shards, want the 2 of the copy that died", len(took))
	}
	for _, ev := range took {
		if ev.at < 28*time.Second || ev.at > 28100*time.Millisecond {
			t.Errorf("shard %d was taken over at %s, want right after 28 s", ev.shard, ev.at)
		}
		p := ev.previous
		if p == nil || p.Copy != idA || !p.RenewedAt.Equal(last) || p.RunsHeld != 7 || p.Address != "a" {
			t.Errorf("shard %d came with the lease %+v, want a's, renewed at %s", ev.shard, p, last)
		}
		if ev.grant.Previous != idA || ev.grant.Epoch != ev.grant.PreviousEpoch+1 {
			t.Errorf("grant %+v", ev.grant)
		}
	}
	s := b.k.Snapshot()
	if s.Held != 4 || s.TakeoverCount != 1 || len(s.Takeovers) != 1 {
		t.Fatalf("snapshot %+v", s)
	}
	if e := s.Takeovers[0]; e.From != idA || e.Shards != 2 || !e.LastRenewal.Equal(last) ||
		e.TakenAt.Sub(e.LastRenewal) > defaultLease+100*time.Millisecond {
		t.Errorf("takeover %+v", e)
	}
}

func TestAnIdleCopyWritesOneRenewalEveryThreeSeconds(t *testing.T) {
	r := newRig(kernel.New(4), 100)
	a := r.add("a", idA, Config{})
	a.owner.runs = 1000
	a.k.Start()
	r.run(t, 60*time.Second)

	// 21 renewals at 0, 3, ... 60 s for 100 shards and 1,000 runs. One check at the start, and claims
	// of 16, 16, 32 and 36 shards; after that there is nothing to claim.
	want := map[string]int{"RenewLease": 21, "ClaimShards": 4, "HolderOf": 101}
	for method, n := range want {
		if a.line.calls[method] != n {
			t.Errorf("%d calls of %s, want %d", a.line.calls[method], method, n)
		}
	}
	if n := r.db.Writes().Copy; n != 25 {
		t.Errorf("the copy wrote %d times, want 25", n)
	}
	if n := len(r.shardsOf(a)); n != 100 {
		t.Errorf("the copy holds %d shards, want 100", n)
	}
}

func TestARenewalThatHangsHoldsUpNoOther(t *testing.T) {
	r := newRig(kernel.New(5), 1)
	a := r.add("a", idA, Config{})
	r.w.OnPoint("a", "runstate/RenewLease", kernel.Delay(20*time.Second).OnlyNth(3))
	a.k.Start()
	r.run(t, 60*time.Second)
	if stops := a.owner.all("suspend"); len(stops) != 0 {
		t.Errorf("one slow renewal suspended the copy: %v", stops)
	}
	if s := a.k.Snapshot(); s.RenewalsFailed != 1 {
		t.Errorf("snapshot %+v, want one failed renewal", s)
	}
}

func TestAClaimWhoseAnswerWasLostIsFound(t *testing.T) {
	r := newRig(kernel.New(6), 3)
	a := r.add("a", idA, Config{})
	a.line.fail = func(method string, n int) breakage {
		if method == "ClaimShards" && n == 1 {
			return answerLost
		}
		return works
	}
	a.k.Start()
	r.want(t, 20*time.Second, a, 0, 1, 2)
	r.run(t, 30*time.Second)
	got := a.owner.all("adopt")
	if len(got) != 3 {
		t.Fatalf("%d shards were adopted, want 3", len(got))
	}
	for _, ev := range got {
		if ev.grant.Epoch != 1 || !ev.grant.TakenAt.IsZero() || ev.previous != nil {
			t.Errorf("shard %d came with %+v and %+v, want a grant without a time", ev.shard, ev.grant, ev.previous)
		}
	}
	if lost := a.owner.all("lose"); len(lost) != 0 {
		t.Errorf("shards were lost: %v", lost)
	}
}

// The answer to a claim comes when another copy has taken the shards already.
func TestAClaimThatWasOvertakenIsNotAdopted(t *testing.T) {
	const back = 12 * time.Second
	r := newRig(kernel.New(14), 2)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	// The only renewal is that of 0 s, so the lease is over at 10 s. The claim goes out at 5 s and
	// is carried out at once; its answer comes at 11.5 s.
	a.line.fail = func(method string, n int) breakage {
		if method == "RenewLease" && n > 1 && r.w.Now() < back {
			return requestLost
		}
		return works
	}
	r.w.OnPoint("a", "runstate/Leases", kernel.Delay(5*time.Second).OnlyNth(1))
	r.w.OnPoint("a", "runstate/ClaimShards"+answerPoint, kernel.Delay(6500*time.Millisecond).OnlyNth(1))
	a.k.Start()
	r.at(9*time.Second, b.k.Start)
	r.want(t, back-time.Millisecond, b, 0, 1)
	r.run(t, 40*time.Second)

	if s := a.k.Snapshot(); s.Suspensions != 1 || s.Held != 1 {
		t.Errorf("snapshot %+v", s)
	}
	for _, ev := range a.owner.all("adopt") {
		if ev.grant.Epoch == 1 {
			t.Errorf("shard %d was adopted at %s under the epoch that b had ended", ev.shard, ev.at)
		}
	}
}

// A check reads the holders one after another. What the copy gave away in the meantime is not
// its own again.
func TestACheckDoesNotTakeBackWhatWasGivenAway(t *testing.T) {
	r := newRig(kernel.New(15), 4)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	// The answer to the first claim is lost, so the copy checks its shards in every round until
	// 10 s: 5 reads each at 0, 3, 6 and 9 s. The last read of the check at 9 s takes 2 s.
	a.line.fail = func(method string, n int) breakage {
		if method == "ClaimShards" && n == 1 {
			return answerLost
		}
		return works
	}
	r.w.OnPoint("a", "runstate/HolderOf", kernel.Delay(2*time.Second).OnlyNth(20))
	// The shards 2 and 3 leave from 6 s on, and their actors end at 9.7 s.
	a.owner.change = func() time.Duration { return 6 * time.Second }
	a.k.Start()
	r.at(time.Second, b.k.Start)
	r.want(t, 20*time.Second, a, 0, 1)
	r.want(t, 20*time.Second, b, 2, 3)
	r.run(t, 30*time.Second)

	gave := a.owner.all("lose")
	if len(gave) != 2 || gave[0].at != 6*time.Second {
		t.Errorf("a gave away %v, want two shards from 6 s on", gave)
	}
	if n := len(a.owner.all("adopt")); n != 4 {
		t.Errorf("a adopted %d shards, want 4", n)
	}
	if n := a.line.calls["HolderOf"]; n < 20 {
		t.Errorf("only %d reads, so the check at 9 s was not the slow one", n)
	}
}

func TestDrainHandsOverAtTheEndOfAChange(t *testing.T) {
	const at = 20 * time.Second
	r := newRig(kernel.New(7), 4)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	a.owner.change = func() time.Duration { return 5 * time.Second }
	a.k.Start()
	r.at(time.Second, b.k.Start) // a has every shard by then, and gives away 2 and 3
	var done ending
	r.at(at, func() { a.drain(context.Background(), &done) })
	r.want(t, at+15*time.Second, b, 0, 1, 2, 3)
	r.run(t, 60*time.Second)

	if !done.returned || done.err != nil || done.took > 10*time.Second {
		t.Fatalf("Drain: %+v", done)
	}
	if a.owner.cut != 0 {
		t.Errorf("%d changes were broken off by a planned hand-over", a.owner.cut)
	}
	if a.k.Valid() || a.k.Snapshot().Held != 0 || !a.owner.suspended {
		t.Error("the copy still acts after Drain")
	}
	took := b.owner.after(at, "adopt")
	if len(took) != 2 {
		t.Fatalf("b adopted %d shards, want 2", len(took))
	}
	for _, ev := range took {
		if ev.previous != nil || !ev.grant.Previous.IsZero() || ev.grant.Epoch != 2 {
			t.Errorf("shard %d came with %+v and %+v, want a free shard at epoch 2", ev.shard, ev.grant, ev.previous)
		}
		// b renews at 22 s and sees that a leaves. The shards are released before Drain returns.
		if last := at + done.took + handOverPause; ev.at > last {
			t.Errorf("shard %d was taken at %s, want at most %s after its release, so by %s", ev.shard, ev.at, handOverPause, last)
		}
	}
	if n := b.k.Snapshot().TakeoverCount; n != 0 {
		t.Errorf("a planned hand-over was counted as %d takeovers", n)
	}
	r.again(t, a)
}

// again checks that a Keeper that has ended stays ended, also after its World.
func (r *rig) again(t *testing.T, m *member) {
	t.Helper()
	m.k.Start()
	if _, held := m.k.Fence(0); held || m.k.Valid() {
		t.Error("Start brought a Keeper back that had ended")
	}
}

func TestDrainThatRunsOutOfTimeStopsTheCopy(t *testing.T) {
	const at = 10 * time.Second
	// The change ends while the lease of the copy still runs, so its actor stops and Lose returns.
	const soon = 3 * time.Second
	for _, tc := range []struct {
		name  string
		after time.Duration // when the caller gives up; zero: never
		cause error
		took  time.Duration
		ends  time.Duration // when the change ends, counted from the end of Drain
	}{
		{"the limit", 0, ErrTime, HandOverLimit, time.Hour},
		{"the limit, and the change ends", 0, ErrTime, HandOverLimit, soon},
		{"the caller gives up", 4 * time.Second, context.Canceled, 4 * time.Second, time.Hour},
		{"the caller gives up, and the change ends", 4 * time.Second, context.Canceled, 4 * time.Second, soon},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(kernel.New(8), 1)
			a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
			a.owner.change = func() time.Duration { return at + tc.took + tc.ends - r.w.Now() }
			a.k.Start()
			r.at(5*time.Second, b.k.Start)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var done ending
			r.at(at, func() { a.drain(ctx, &done) })
			if tc.after > 0 {
				r.at(at+tc.after, cancel)
			}
			r.w.Check("stopped", func() error {
				if _, held := a.k.Fence(0); done.returned && (held || a.k.Valid()) {
					return errors.New("the copy acts after Drain gave up")
				}
				return nil
			})
			r.run(t, at+HandOverLimit+20*time.Second)

			if !errors.Is(done.err, ErrNotHandedOver) || !errors.Is(done.err, tc.cause) {
				t.Errorf("Drain returned %v, want %v and %v", done.err, ErrNotHandedOver, tc.cause)
			}
			if done.took < tc.took || done.took > tc.took+2*drainPause {
				t.Errorf("Drain took %s, want %s", done.took, tc.took)
			}
			if ended := len(a.owner.actors) == 0; ended != (tc.ends == soon) {
				t.Errorf("Lose returned: %t", ended)
			}
			// The shard was never released, so b learns that this was not a planned hand-over.
			if n := a.line.calls["ReleaseShard"]; n != 0 {
				t.Errorf("%d releases after Drain gave up", n)
			}
			took := b.owner.all("adopt")
			if len(took) != 1 || took[0].previous == nil || took[0].previous.Copy != idA || !took[0].previous.Draining {
				t.Errorf("b adopted %+v, want the shard with a's lease", took)
			}
		})
	}
}

func TestAReleaseIsNotRepeatedAfterDrainGaveUp(t *testing.T) {
	const at, gaveUp = 10 * time.Second, 13500 * time.Millisecond
	r := newRig(kernel.New(16), 1)
	a := r.add("a", idA, Config{})
	a.line.fail = func(method string, _ int) breakage {
		if method == "ReleaseShard" {
			return requestLost
		}
		return works
	}
	a.k.Start()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var done ending
	r.at(at, func() { a.drain(ctx, &done) })
	r.at(gaveUp, cancel)
	tried := 0
	r.at(gaveUp+2*drainPause, func() { tried = a.line.calls["ReleaseShard"] })
	r.run(t, 30*time.Second)

	if !errors.Is(done.err, ErrNotHandedOver) || tried < 2 {
		t.Fatalf("Drain: %+v after %d releases, want several and no success", done, tried)
	}
	if n := a.line.calls["ReleaseShard"]; n != tried {
		t.Errorf("%d more releases after Drain gave up", n-tried)
	}
}

// The answer to the claim of 0 s is lost, and the copy leaves before it has looked again.
func TestDrainGivesBackAClaimWhoseAnswerWasLost(t *testing.T) {
	r := newRig(kernel.New(17), 3)
	a := r.add("a", idA, Config{})
	a.line.fail = func(method string, n int) breakage {
		if method == "ClaimShards" && n == 1 {
			return answerLost
		}
		return works
	}
	a.k.Start()
	var done ending
	r.at(time.Second, func() { a.drain(context.Background(), &done) })
	r.w.Check("nothing left", func() error {
		if !done.returned || done.err != nil {
			return nil
		}
		for _, row := range r.db.Shards() {
			if row.Holder == idA {
				return errors.New("Drain returned nil while the store still names the copy as a holder")
			}
		}
		return nil
	})
	r.run(t, 30*time.Second)

	// Until 10 s the claim could still have been on its way.
	if !done.returned || done.err != nil || done.took < 9*time.Second || done.took > 9*time.Second+defaultRenew+2*drainPause {
		t.Errorf("Drain: %+v, want nil once one lease length had passed since the claim", done)
	}
	if got, gave := len(a.owner.all("adopt")), len(a.owner.all("lose")); got != 3 || gave != 3 {
		t.Errorf("%d shards were found and %d given back, want 3 and 3", got, gave)
	}
	if n := a.line.calls["ClaimShards"]; n != 1 {
		t.Errorf("%d claims, want none after the hand-over began", n)
	}
}

func TestDrainBeforeStart(t *testing.T) {
	r := newRig(kernel.New(9), 1)
	a := r.add("a", idA, Config{})
	var done ending
	a.drain(context.Background(), &done)
	r.at(time.Second, a.k.Start)
	r.run(t, 20*time.Second)
	if !done.returned || done.err != nil || a.line.calls["RenewLease"] != 0 {
		t.Errorf("Drain: %+v, renewals %d", done, a.line.calls["RenewLease"])
	}
}

func TestAPrimaryChangeMovesNoShard(t *testing.T) {
	const down, up = 20 * time.Second, 32 * time.Second
	r := newRig(kernel.New(10), 4)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	for _, m := range []*member{a, b} {
		m.line.fail = func(string, int) breakage {
			if now := r.w.Now(); now >= down && now < up {
				return requestLost
			}
			return works
		}
		m.k.Start()
	}
	r.at(up, r.db.ChangePrimary)
	r.run(t, 60*time.Second)

	// The last renewals went out at 18 s. Both copies stop at 25 s, both leases are over at 28 s, and
	// the store comes back at 32 s. Nobody may claim before 42 s, and by then both have renewed.
	for _, m := range []*member{a, b} {
		stops, back := m.owner.all("suspend"), m.owner.after(down, "resume")
		if len(stops) != 1 || stops[0].at != 25*time.Second || len(back) != 1 || back[0].at > up+4*time.Second {
			t.Errorf("%s stopped at %v and resumed at %v", m.name, stops, back)
		}
		if n := len(m.owner.after(down, "adopt")) + len(m.owner.after(down, "lose")); n != 0 {
			t.Errorf("%d shards of %s moved", n, m.name)
		}
		if n := len(r.shardsOf(m)); n != 2 {
			t.Errorf("%s has %d shards, want 2", m.name, n)
		}
	}
}

func TestACopyThatJoinsGetsItsPart(t *testing.T) {
	const joins = 10 * time.Second
	r := newRig(kernel.New(11), 5)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	a.k.Start()
	r.at(joins, b.k.Start)
	r.want(t, joins, a, 0, 1, 2, 3, 4)
	r.want(t, joins+10*time.Second, a, 0, 1, 2)
	r.want(t, joins+10*time.Second, b, 3, 4)
	r.run(t, 90*time.Second)
	if len(a.owner.all("adopt")) != 5 || len(b.owner.all("adopt")) != 2 {
		t.Errorf("shards went on moving: %v %v", a.owner.events, b.owner.events)
	}
	if a.owner.cut != 0 {
		t.Errorf("%d changes were broken off to even out the load", a.owner.cut)
	}
}

func TestACopyIdThatIsUsedAgainGetsANewEpoch(t *testing.T) {
	r := newRig(kernel.New(12), 2)
	a := r.add("a", idA, Config{})
	again := r.add("a-restarted", idA, Config{})
	a.k.Start()
	r.at(10*time.Second, func() {
		r.w.Kill("a")
		again.k.Start()
	})
	r.want(t, 20*time.Second, again, 0, 1)
	r.run(t, 30*time.Second)
	for _, ev := range again.owner.all("adopt") {
		if ev.grant.Epoch != 2 {
			t.Errorf("shard %d was adopted under epoch %d, which the dead process had used", ev.shard, ev.grant.Epoch)
		}
	}
}

func TestACopyWithoutRoomClaimsNothing(t *testing.T) {
	r := newRig(kernel.New(13), 2)
	a := r.add("a", idA, Config{})
	a.owner.memory = 0.71
	a.k.Start()
	r.want(t, 10*time.Second, a)
	r.at(11*time.Second, func() { a.owner.memory, a.owner.draining = 0.5, true })
	r.want(t, 20*time.Second, a)
	r.at(21*time.Second, func() { a.owner.draining, a.owner.runs = false, defaultPlanRuns })
	r.want(t, 30*time.Second, a)
	r.at(31*time.Second, func() { a.owner.runs = defaultPlanRuns - 1 })
	r.want(t, 40*time.Second, a, 0, 1)
	// What a copy has it keeps, whatever its load.
	r.at(41*time.Second, func() { a.owner.memory = 0.95 })
	r.want(t, 50*time.Second, a, 0, 1)
	r.run(t, 55*time.Second)
}

// After a restart of the whole installation the first copy finds every shard free, with 15,000
// runs in them.
func TestTheFirstCopyDoesNotTakeEveryRun(t *testing.T) {
	const perShard = 150
	r := newRig(kernel.New(18), 100)
	a := r.add("a", idA, Config{})
	a.owner.perShard = perShard
	a.k.Start()
	r.w.Check("the plan of runs", func() error {
		if runs := perShard * a.k.Snapshot().Held; runs > defaultPlanRuns+perShard {
			return fmt.Errorf("the copy has %d runs", runs)
		}
		return nil
	})
	r.run(t, 60*time.Second)
	if runs := perShard * a.k.Snapshot().Held; runs < defaultPlanRuns {
		t.Errorf("the copy stopped at %d runs", runs)
	}
}

func TestSplit(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	other := func(n byte, left time.Duration, l load) runstate.Lease {
		return runstate.Lease{Copy: core.CopyID{n}, Until: now.Add(left), RunsHeld: int32(l.runs),
			MemoryFraction: float32(l.memory), Draining: l.draining}
	}
	fresh := 9 * time.Second
	for _, tc := range []struct {
		name   string
		held   int
		own    load
		leases []runstate.Lease
		want   split
	}{
		{"nothing held yet", 0, load{}, nil, split{share: 100, want: 16}},
		{"nothing held yet, a small share", 0, load{}, slices.Repeat([]runstate.Lease{other(1, fresh, load{})}, 9), split{share: 10, want: 10}},
		{"nothing held, but runs", 0, load{runs: 10}, nil, split{share: 100, want: 16}},
		{"few shards without runs", 10, load{}, nil, split{share: 100, want: 16}},
		{"more shards without runs", 30, load{}, nil, split{share: 100, want: 30}},
		{"few runs reported yet", 30, load{runs: 3}, nil, split{share: 100, want: 30}},
		{"its own lease does not count twice", 50, load{}, []runstate.Lease{other(0xa, fresh, load{})}, split{share: 100, want: 50}},
		{"three copies", 20, load{}, []runstate.Lease{other(1, fresh, load{}), other(2, fresh, load{})}, split{share: 34, want: 14}},
		{"more than its part", 50, load{}, []runstate.Lease{other(1, fresh, load{}), other(2, fresh, load{})}, split{share: 34}},
		{"a dead copy does not count", 50, load{}, []runstate.Lease{other(1, 0, load{})}, split{share: 100, want: 50}},
		{"nor does a full one", 50, load{}, []runstate.Lease{other(1, fresh, load{runs: 5000})}, split{share: 100, want: 50}},
		{"nor one with little memory", 50, load{}, []runstate.Lease{other(1, fresh, load{memory: 0.71})}, split{share: 100, want: 50}},
		{"nor one that leaves", 50, load{}, []runstate.Lease{other(1, fresh, load{draining: true})}, split{share: 100, want: 50, soon: true}},
		{"one that leaves, and no room", 50, load{runs: 5000}, []runstate.Lease{other(1, fresh, load{draining: true})}, split{share: 100}},
		{"one that left and is dead", 50, load{}, []runstate.Lease{other(1, 0, load{draining: true})}, split{share: 100, want: 50}},
		{"exactly at the ceiling still counts", 50, load{memory: 0.70}, []runstate.Lease{other(1, fresh, load{memory: 0.70})}, split{share: 50}},
		{"a lease about to end", 50, load{}, []runstate.Lease{other(1, fresh, load{}), other(2, 2*time.Second, load{}), other(3, time.Second, load{})},
			split{share: 25, next: now.Add(time.Second)}},
		{"room for some runs", 10, load{runs: 4000}, nil, split{share: 100, want: 2}},
		{"room for less than a shard", 10, load{runs: 4990}, nil, split{share: 100, want: 1}},
		{"no room", 10, load{runs: 5000}, nil, split{share: 100}},
		{"nobody has room", 10, load{runs: 5000}, []runstate.Lease{other(1, fresh, load{runs: 5000})}, split{share: 100}},
		{"it leaves", 10, load{draining: true}, []runstate.Lease{other(1, fresh, load{})}, split{share: 100}},
	} {
		if got := (Config{}).withDefaults().split(idA, 100, tc.held, tc.own, tc.leases, now); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestNewRefusesAFault(t *testing.T) {
	rt := core.NewRuntime()
	for name, build := range map[string]func(){
		"no id":              func() { New(rt, nil, core.CopyID{}, Config{}, nil) },
		"stop after the end": func() { New(rt, nil, idA, Config{StopAfter: 11 * time.Second}, nil) },
		"slow renewal":       func() { New(rt, nil, idA, Config{Renew: 7 * time.Second}, nil) },
		"below zero":         func() { New(rt, nil, idA, Config{PlanRuns: -1}, nil) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: New accepted it", name)
				}
			}()
			build()
		}()
	}
}

// The simulator runs one task at a time, so it cannot show a missing lock. This test runs two
// copies on the real runtime, for the race detector. It asserts only what no slow machine
// changes.
func TestTwoCopiesOnTheRealRuntime(t *testing.T) {
	rt := core.NewRuntime()
	db := mem.New(rt, 8)
	cfg := Config{Renew: 5 * time.Millisecond, StopAfter: 2 * time.Second, Lease: 4 * time.Second}
	keepers, owners := make([]*Keeper, 2), make([]*quiet, 2)
	for i := range keepers {
		owners[i] = &quiet{shards: map[core.RunShard]core.Epoch{}}
		keepers[i] = New(rt, db.Connect(rt), core.CopyID{byte(i + 1)}, cfg, owners[i])
	}
	keepers[0].Start()
	until := time.Now().Add(20 * time.Second)
	wait := func(what string, done func() bool) {
		t.Helper()
		for !done() {
			if time.Now().After(until) {
				t.Fatalf("%s did not happen", what)
			}
			for _, k := range keepers {
				k.Valid()
				k.Fence(0)
				k.Snapshot()
			}
			time.Sleep(time.Millisecond)
		}
	}
	wait("the first copy taking all shards", func() bool { return owners[0].holds() == 8 })
	keepers[1].Start()
	wait("the second copy getting its part", func() bool { return owners[1].holds() == 4 })
	if err := keepers[0].Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	wait("the second copy getting the rest", func() bool { return owners[1].holds() == 8 })
	if err := keepers[1].Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, row := range db.Shards() {
		if !row.Holder.IsZero() {
			t.Errorf("shard %d was not released: %+v", row.Shard, row)
		}
	}
}

// quiet is an owner without runs that only counts its shards.
type quiet struct {
	mu     sync.Mutex
	shards map[core.RunShard]core.Epoch
}

func (q *quiet) Adopt(g runstate.ShardGrant, _ *runstate.Lease) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.shards[g.Shard] = g.Epoch
}

func (q *quiet) Lose(s core.RunShard) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.shards, s)
}

func (q *quiet) Suspend(string) {}
func (q *quiet) Resume()        {}

func (q *quiet) Load() (int, float64, bool) { return 0, 0, false }

func (q *quiet) holds() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.shards)
}
