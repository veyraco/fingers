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
	want := map[string]int{"RenewLease": 21, "ClaimShards": 4, "ShardsOf": 1}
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
	taken := r.db.Now()
	r.want(t, 20*time.Second, a, 0, 1, 2)
	r.run(t, 30*time.Second)
	got := a.owner.all("adopt")
	if len(got) != 3 {
		t.Fatalf("%d shards were adopted, want 3", len(got))
	}
	for _, ev := range got {
		if want := (runstate.ShardGrant{Shard: ev.shard, Epoch: 1, TakenAt: taken}); ev.grant != want || ev.previous != nil {
			t.Errorf("shard %d came with %+v and %+v, want the grant of the claim, %+v", ev.shard, ev.grant, ev.previous, want)
		}
	}
	if lost := a.owner.all("lose"); len(lost) != 0 {
		t.Errorf("shards were lost: %v", lost)
	}
}

// A claim takes the shards of a dead copy, and its answer is lost. What the copy finds later is
// the same takeover: with the lease of the dead copy, and in the report. A copy that leaves only
// checks and does not claim, so nothing but the found takeover makes it read the leases.
func TestAFoundTakeoverIsATakeover(t *testing.T) {
	const dies = 20 * time.Second
	for name, leaves := range map[string]bool{"the copy goes on": false, "the copy leaves": true} {
		t.Run(name, func(t *testing.T) {
			r := newRig(kernel.New(19), 4)
			a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
			lost := false
			a.line.fail = func(method string, _ int) breakage {
				if method == "ClaimShards" && r.w.Now() > dies && !lost {
					lost = true
					return answerLost
				}
				return works
			}
			a.k.Start()
			b.k.Start()
			began := r.db.Now()
			r.at(dies, func() { r.w.Kill("b") })
			// The last renewal of b went out at 18 s, so the claim falls on 28 s.
			var done ending
			if leaves {
				r.at(28500*time.Millisecond, func() { a.drain(context.Background(), &done) })
			}
			r.run(t, 60*time.Second)

			took := a.owner.after(dies, "adopt")
			if !lost || len(took) != 2 {
				t.Fatalf("a claim was lost: %t; a adopted %+v, want the 2 shards of b", lost, took)
			}
			last := began.Add(18 * time.Second)
			for _, ev := range took {
				if slices.Contains(a.line.told, ev.grant) || !ev.grant.Takeover() || ev.grant.Previous != idB {
					t.Errorf("shard %d came with %+v, want a found takeover from b", ev.shard, ev.grant)
				}
				if p := ev.previous; p == nil || p.Copy != idB || !p.RenewedAt.Equal(last) || p.Address != "b" {
					t.Errorf("shard %d came with the lease %+v, want b's, renewed at %s", ev.shard, p, last)
				}
			}
			s := a.k.Snapshot()
			if s.TakeoverCount != 1 || len(s.Takeovers) != 1 {
				t.Fatalf("snapshot %+v, want one takeover", s)
			}
			if e := s.Takeovers[0]; e.From != idB || e.Shards != 2 || !e.LastRenewal.Equal(last) || !e.TakenAt.Equal(took[0].grant.TakenAt) {
				t.Errorf("takeover %+v", e)
			}
			if leaves && (!done.returned || done.err != nil) {
				t.Errorf("Drain: %+v", done)
			}
		})
	}
}

// A check that cannot read the leases does not hand a takeover on without the lease.
func TestAFoundTakeoverWaitsForTheLeases(t *testing.T) {
	r := newRig(kernel.New(20), 1)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	lost := false
	a.line.fail = func(method string, _ int) breakage {
		now := r.w.Now()
		switch {
		case method == "ClaimShards" && now > 10*time.Second && !lost:
			lost = true
			return answerLost
		case method == "Leases" && lost && now < 20*time.Second:
			return requestLost
		}
		return works
	}
	b.k.Start()
	r.at(time.Second, a.k.Start)
	r.at(5*time.Second, func() { r.w.Kill("b") })
	r.run(t, 40*time.Second)

	took := a.owner.all("adopt")
	if !lost || len(took) != 1 {
		t.Fatalf("a claim was lost: %t; a adopted %+v, want one shard", lost, took)
	}
	if p := took[0].previous; took[0].at < 20*time.Second || p == nil || p.Address != "b" {
		t.Errorf("the shard was adopted at %s with the lease %+v, want b's", took[0].at, p)
	}
}

// The dead copy was only frozen. It renews before the check reads the leases, and that renewal
// is no sign of life from before the takeover.
func TestLeaseBeforeATakeover(t *testing.T) {
	taken := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	g := runstate.ShardGrant{Epoch: 2, Previous: idB, PreviousEpoch: 1, TakenAt: taken}
	c := Config{}.withDefaults()
	for _, tc := range []struct {
		name    string
		renewed time.Time
		want    time.Time
	}{
		{"it stayed dead", taken.Add(-12 * time.Second), taken.Add(-12 * time.Second)},
		{"its lease ended when the shard was taken", taken.Add(-defaultLease), taken.Add(-defaultLease)},
		{"it came back", taken.Add(2 * time.Second), taken.Add(-defaultLease)},
	} {
		leases := []runstate.Lease{{Copy: idA, Until: taken.Add(time.Hour)},
			{Copy: idB, Address: "b", RenewedAt: tc.renewed, Until: tc.renewed.Add(defaultLease)}}
		got := c.leaseBefore(leases, g)
		if got.Copy != idB || got.Address != "b" || !got.RenewedAt.Equal(tc.want) || !got.Until.Equal(tc.want.Add(defaultLease)) {
			t.Errorf("%s: %+v, want the last renewal at %s", tc.name, got, tc.want)
		}
	}
	if got := c.leaseBefore(nil, g); *got != (runstate.Lease{Copy: idB}) {
		t.Errorf("a copy without a lease gave %+v", got)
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

// The answer of a check is under way for a while. What the copy gave away in the meantime is not
// its own again.
func TestACheckDoesNotTakeBackWhatWasGivenAway(t *testing.T) {
	r := newRig(kernel.New(15), 4)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	// The answer to the first claim is lost, so the copy checks its shards in every round until
	// 10 s: at 0 s, at 0.5 s because it has less than its part, at 3 s and at 6 s. The store
	// answers the last one at once, and the answer takes 2 s.
	a.line.fail = func(method string, n int) breakage {
		if method == "ClaimShards" && n == 1 {
			return answerLost
		}
		return works
	}
	r.w.OnPoint("a", "runstate/ShardsOf"+answerPoint, kernel.Delay(2*time.Second).OnlyNth(4))
	// The shards 2 and 3 leave from 3 s on, and their actors end at 7.2 s.
	a.owner.change = func() time.Duration { return 6 * time.Second }
	a.k.Start()
	r.at(time.Second, b.k.Start)
	r.want(t, 20*time.Second, a, 0, 1)
	r.want(t, 20*time.Second, b, 2, 3)
	checks := map[time.Duration]int{}
	for _, at := range []time.Duration{6*time.Second - time.Millisecond, 6*time.Second + time.Millisecond} {
		r.at(at, func() { checks[at] = a.line.calls["ShardsOf"] })
	}
	r.run(t, 30*time.Second)

	gave := a.owner.all("lose")
	if len(gave) != 2 || gave[0].at != 3*time.Second {
		t.Errorf("a gave away %v, want two shards from 3 s on", gave)
	}
	// The check asked while the shards were here, and its answer came when they were gone.
	if checks[6*time.Second-time.Millisecond] != 3 || checks[6*time.Second+time.Millisecond] != 4 {
		t.Errorf("the checks were %v, so the one at 6 s was not the slow one", checks)
	}
	took := b.owner.all("adopt")
	if len(took) != 2 || took[0].at < 6*time.Second || took[1].at > 8*time.Second {
		t.Errorf("b adopted %+v, want two shards between 6 s and 8 s", took)
	}
	if n := len(a.owner.all("adopt")); n != 4 {
		t.Errorf("a adopted %d shards, want 4", n)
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
		if g := ev.grant; ev.previous != nil || g.Takeover() || g.Previous != idA || g.PreviousEpoch != 1 || g.Epoch != 2 {
			t.Errorf("shard %d came with %+v and %+v, want one that a gave away under epoch 1", ev.shard, g, ev.previous)
		}
		// b renewed at 22 s and saw that a leaves. The shards are released before Drain returns.
		if last := at + done.took + handOverPause; ev.at > last {
			t.Errorf("shard %d was taken at %s, want at most %s after its release, so by %s", ev.shard, ev.at, handOverPause, last)
		}
	}
	if n := b.k.Snapshot().TakeoverCount; n != 0 {
		t.Errorf("a planned hand-over was counted as %d takeovers", n)
	}
	r.again(t, a)
}

// soon checks that every shard which another copy gave away was adopted within a second after
// its release. began is the store's time at the start.
func soon(t *testing.T, began time.Time, took []event, shards int) {
	t.Helper()
	if len(took) != shards {
		t.Errorf("%d shards were adopted, want %d: %+v", len(took), shards, took)
	}
	for _, ev := range took {
		released := ev.grant.ReleasedAt.Sub(began)
		if ev.grant.ReleasedAt.IsZero() || ev.previous != nil || ev.at-released > time.Second {
			t.Errorf("shard %d was released at %s and adopted at %s with %+v", ev.shard, released, ev.at, ev.previous)
		}
	}
}

// The runs of a shard stand still from its release to its next adoption. The other copy renews
// half a period after the one that leaves, or soon after it, or just before its next renewal.
func TestAShardOfACopyThatLeavesIsAdoptedWithinASecond(t *testing.T) {
	const at = 20 * time.Second
	for _, later := range []time.Duration{100 * time.Millisecond, defaultRenew / 2, defaultRenew - 100*time.Millisecond} {
		t.Run(later.String(), func(t *testing.T) {
			r := newRig(kernel.New(21), 6)
			a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
			began := r.db.Now()
			a.k.Start()
			r.at(later, b.k.Start)
			var done ending
			r.at(at, func() { a.drain(context.Background(), &done) })
			r.run(t, 40*time.Second)

			soon(t, began, b.owner.after(at, "adopt"), 3)
			// a has told b first. Until then its runs went on.
			gave := a.owner.after(at, "lose")
			if len(gave) != 3 || gave[0].at != at+defaultRenew+handOverPause {
				t.Errorf("a gave away %+v, want three shards from %s on", gave, at+defaultRenew+handOverPause)
			}
			if !done.returned || done.err != nil {
				t.Errorf("Drain: %+v", done)
			}
		})
	}
}

// The renewal of 18 s says nothing about leaving. It is confirmed after Drain began, and the one
// that says it later still.
func TestOnlyARenewalThatSaysLeavingStartsTheWait(t *testing.T) {
	const at, told = 19 * time.Second, 21500 * time.Millisecond
	r := newRig(kernel.New(22), 2)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	r.w.OnPoint("a", "runstate/RenewLease"+answerPoint, kernel.Delay(2500*time.Millisecond).OnlyNth(7)) // 18 s
	r.w.OnPoint("a", "runstate/RenewLease"+answerPoint, kernel.Delay(told-at).OnlyNth(8))
	a.k.Start()
	b.k.Start()
	var done ending
	r.at(at, func() { a.drain(context.Background(), &done) })
	r.run(t, 40*time.Second)

	gave := a.owner.after(at, "lose")
	if want := told + defaultRenew + handOverPause; len(gave) != 1 || gave[0].at != want {
		t.Errorf("a gave away %+v, want its shard at %s", gave, want)
	}
	if !done.returned || done.err != nil {
		t.Errorf("Drain: %+v", done)
	}
}

// Nobody can take the shards, so there is nobody to tell: the other copy is dead, is full or
// leaves too. When the copy cannot find that out, it waits.
func TestACopyThatNobodyCanRelieveDoesNotWait(t *testing.T) {
	const at = 20 * time.Second
	for _, tc := range []struct {
		name  string
		other func(b *member)
		fails bool
		waits bool
	}{
		{"no other copy", nil, false, false},
		{"a dead one", func(b *member) { b.k.Start(); b.rt.After(5*time.Second, func() { b.line.fail = broken }) }, false, false},
		{"a full one", func(b *member) { b.owner.runs = defaultPlanRuns; b.k.Start() }, false, false},
		{"one that leaves", func(b *member) { b.owner.draining = true; b.k.Start() }, false, false},
		{"one with room", func(b *member) { b.k.Start() }, false, true},
		{"no other copy, and no answer", nil, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(kernel.New(23), 2)
			a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
			a.k.Start()
			if tc.other != nil {
				tc.other(b)
			}
			var done ending
			r.at(at, func() {
				if tc.fails {
					a.line.fail = func(method string, _ int) breakage {
						if method == "Leases" {
							return answerLost
						}
						return works
					}
				}
				a.drain(context.Background(), &done)
			})
			r.run(t, 60*time.Second)

			gave := a.owner.after(at-time.Millisecond, "lose")
			want := at
			if tc.waits {
				want += defaultRenew + handOverPause
			}
			if len(gave) == 0 || gave[0].at != want {
				t.Errorf("a gave away %+v, want its shards from %s on", gave, want)
			}
			if !done.returned || done.err != nil {
				t.Errorf("Drain: %+v", done)
			}
		})
	}
}

// broken is a line that carries nothing.
func broken(string, int) breakage { return requestLost }

func TestACallerThatGivesUpBeforeTheWaitIsOverHandsNothingOver(t *testing.T) {
	const at, gaveUp = 20 * time.Second, 22 * time.Second
	r := newRig(kernel.New(24), 2)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	a.k.Start()
	b.k.Start()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var done ending
	released := 0
	r.at(at, func() {
		released = a.line.calls["ReleaseShard"]
		a.drain(ctx, &done)
	})
	r.at(gaveUp-time.Millisecond, func() {
		if n := len(r.shardsOf(a)); n != 1 {
			t.Errorf("during the wait a acts for %d shards, want 1", n)
		}
	})
	r.at(gaveUp, cancel)
	r.run(t, 45*time.Second)

	if !errors.Is(done.err, ErrNotHandedOver) || !errors.Is(done.err, context.Canceled) || done.took > gaveUp-at+2*drainPause {
		t.Errorf("Drain: %+v, want %v and %v when the caller gave up", done, ErrNotHandedOver, context.Canceled)
	}
	if gave, more := len(a.owner.after(at, "lose")), a.line.calls["ReleaseShard"]-released; gave != 0 || more != 0 {
		t.Errorf("%d shards were given away and %d released", gave, more)
	}
	// The lease runs out, and b takes the shard as after a crash.
	took := b.owner.after(at, "adopt")
	if len(took) != 1 || !took[0].grant.Takeover() || took[0].previous == nil {
		t.Errorf("b adopted %+v, want a takeover", took)
	}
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

// The answer to the claim of 0 s is lost, and the copy leaves before it looks again at 0.5 s.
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
	const at = 400 * time.Millisecond
	r.at(at, func() { a.drain(context.Background(), &done) })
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
	if !done.returned || done.err != nil || done.took < defaultLease-at || done.took > defaultLease-at+defaultRenew+2*drainPause {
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

// A copy that gives a shard away to even out the load does not say so in its lease. The copy that
// waits for its part looks often until it has it.
func TestAShardForACopyThatJoinsIsAdoptedWithinASecond(t *testing.T) {
	for _, later := range []time.Duration{100 * time.Millisecond, defaultRenew / 2, defaultRenew - 100*time.Millisecond} {
		t.Run(later.String(), func(t *testing.T) {
			r := newRig(kernel.New(25), 5)
			a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
			began := r.db.Now()
			a.k.Start()
			r.at(9*time.Second+later, b.k.Start)
			looks := map[time.Duration]int{}
			for _, at := range []time.Duration{17 * time.Second, 23 * time.Second} {
				r.at(at, func() { looks[at] = b.line.calls["Leases"] })
			}
			r.run(t, 30*time.Second)

			soon(t, began, b.owner.all("adopt"), 2)
			// b has 2 of 5 shards and gets no third one, so it looks no more than it renews.
			if n := looks[23*time.Second] - looks[17*time.Second]; n != 2 {
				t.Errorf("b looked %d times in the 6 s after it had its part, want 2", n)
			}
		})
	}
}

// The other copy has a reason to keep its shards: a change that does not end. The copy that waits
// for them looks often for one lease length, and writes nothing.
func TestTheLooksForAPartEnd(t *testing.T) {
	const joins = 10 * time.Second
	r := newRig(kernel.New(26), 5)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	a.owner.change = func() time.Duration { return time.Hour }
	a.k.Start()
	r.at(joins, b.k.Start)
	looks := map[time.Duration]int{}
	for _, at := range []time.Duration{joins + 9*time.Second, joins + 11*time.Second, joins + 41*time.Second} {
		r.at(at, func() { looks[at] = b.line.calls["Leases"] })
	}
	writes := int64(0)
	r.at(joins-time.Millisecond, func() { writes = r.db.Writes().Copy })
	r.run(t, joins+41*time.Second+time.Millisecond)

	if n := looks[joins+9*time.Second]; n < 18 {
		t.Errorf("b looked %d times in 9 s, want every half second", n)
	}
	if n := looks[joins+41*time.Second] - looks[joins+11*time.Second]; n != 10 {
		t.Errorf("b looked %d times in the last 30 s, want once after each of its 10 renewals", n)
	}
	// From 10 s to 51 s both copies renew 14 times, and nothing else is written.
	if n := r.db.Writes().Copy - writes; n != 28 {
		t.Errorf("the copies wrote %d times, want 28", n)
	}
	if n := len(b.owner.all("adopt")); n != 0 {
		t.Errorf("b adopted %d shards that nobody gave away", n)
	}
}

// A shard that is given away only to even out the load stays when its changes have not ended after 60 s. It was never given up:
// no release, the same epoch, and no change is broken off. The copy tries the others meanwhile, and this one again after ten
// minutes. Here all shards are busy for 700 s, so nothing moves until the second try.
func TestAShardThatIsBusyForLongIsKept(t *testing.T) {
	const joins, free, until = 10 * time.Second, 700 * time.Second, 760 * time.Second
	r := newRig(kernel.New(27), 5)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	a.owner.busy = func(core.RunShard) time.Duration { return free - r.w.Now() }
	a.k.Start()
	r.at(joins, b.k.Start)
	r.want(t, free-time.Second, a, 0, 1, 2, 3, 4)
	r.want(t, until-time.Second, a, 0, 1, 2)
	r.want(t, until-time.Second, b, 3, 4)
	r.run(t, until)

	given := a.owner.all("lose")
	chosen := make([]core.RunShard, len(given))
	for i, ev := range given {
		chosen[i] = ev.shard
	}
	for _, two := range [][2]int{{0, 2}, {2, 4}, {5, 7}} { // two that are given away together have no order
		slices.Sort(chosen[min(two[0], len(chosen)):min(two[1], len(chosen))])
	}
	if want := []core.RunShard{3, 4, 1, 2, 0, 3, 4}; !slices.Equal(chosen, want) {
		t.Fatalf("the shards were given away in the order %v, want %v", chosen, want)
	}
	if n := len(a.owner.all("keep")); n != 5 {
		t.Fatalf("%d shards were kept, want each of the 5 once", n)
	}
	kept, seen := map[core.RunShard]time.Duration{}, map[core.RunShard]bool{}
	for _, ev := range a.owner.all("keep") {
		kept[ev.shard] = ev.at
	}
	for _, ev := range given {
		took := kept[ev.shard] - ev.at
		if again := -took; seen[ev.shard] && (again < keptFor || again > keptFor+defaultRenew) {
			t.Errorf("shard %d was chosen again after %s, want 10m0s", ev.shard, again)
		}
		if !seen[ev.shard] && (took < evenOutLimit || took > evenOutLimit+drainPause) {
			t.Errorf("shard %d was kept after %s, want 1m0s", ev.shard, took)
		}
		seen[ev.shard] = true
	}
	if n := len(a.owner.all("adopt")); n != 5 || a.owner.cut != 0 {
		t.Errorf("a adopted %d shards, want 5, and %d changes were broken off", n, a.owner.cut)
	}
	if n := a.line.calls["ReleaseShard"]; n != 2 {
		t.Errorf("%d releases, want 2", n)
	}
	for _, ev := range b.owner.all("adopt") {
		if ev.grant.Epoch != 2 || ev.previous != nil {
			t.Errorf("shard %d came to b under epoch %d after %+v, want a planned hand-over and epoch 2", ev.shard, ev.grant.Epoch, ev.previous)
		}
	}
}

// A copy that ends takes nothing back, also not a shard that it was giving away to even out the load before.
func TestACopyThatEndsKeepsNoShard(t *testing.T) {
	const joins, drains, free = 10 * time.Second, 50 * time.Second, 90 * time.Second
	r := newRig(kernel.New(28), 5)
	a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
	a.owner.busy = func(core.RunShard) time.Duration { return free - r.w.Now() }
	a.k.Start()
	r.at(joins, b.k.Start)
	var done ending
	r.at(drains, func() {
		if n := len(a.owner.all("lose")); n != 2 {
			t.Errorf("a gives %d shards away before it ends, want 2", n)
		}
		a.drain(context.Background(), &done)
	})
	r.want(t, free+5*time.Second, b, 0, 1, 2, 3, 4)
	r.run(t, 120*time.Second)
	if n := len(a.owner.all("keep")); n != 0 || !done.returned || done.err != nil {
		t.Errorf("a kept %d shards while it ended, and Drain returned %t %v", n, done.returned, done.err)
	}
}

// When the last change ends at about the moment at which the hand-over is taken back, exactly one of the two happens: the other
// copy gets the shard under the next epoch, or this one keeps it under the old one.
func TestAShardIsReleasedOrKept(t *testing.T) {
	const moves = core.RunShard(1)
	released, kept := 0, 0
	for seed := uint64(1); seed <= 300; seed++ {
		w := kernel.New(seed)
		r := newRig(w, 2)
		a, b := r.add("a", idA, Config{}), r.add("b", idB, Config{})
		// The actor looks 700 ms after its change whether it has to stop, and Lose looks every 10 ms whether it has.
		late := time.Duration(w.Rand().IntN(41)-20)*time.Millisecond - 700*time.Millisecond
		a.owner.busy = func(s core.RunShard) time.Duration {
			given := a.owner.all("lose")
			switch {
			case s != moves:
				return 0
			case len(given) == 0:
				return time.Second
			}
			return given[0].at + evenOutLimit + late - w.Now()
		}
		a.k.Start()
		r.at(10*time.Second, b.k.Start)
		r.run(t, 90*time.Second)

		of := func(evs []event) int {
			return len(slices.DeleteFunc(evs, func(ev event) bool { return ev.shard != moves }))
		}
		keeps, moved, gives := of(a.owner.all("keep")), of(b.owner.all("adopt")), of(a.owner.all("lose"))
		row := r.db.Shards()[moves]
		if gives != 1 || keeps+moved != 1 || int(row.Epoch) != 1+moved || a.owner.cut != 0 {
			t.Fatalf("seed %d: given away %d times, kept %d times, adopted %d times by the other copy; the epoch is %d, and %d changes were broken off",
				seed, gives, keeps, moved, row.Epoch, a.owner.cut)
		}
		released, kept = released+moved, kept+keeps
	}
	if released < 30 || kept < 30 {
		t.Errorf("%d shards were released and %d kept, want some of both", released, kept)
	}
}

// Between Keep and the return of Lose the copy can learn that another one has the shard. That Lose does not see it any more, so
// the owner is told again.
func TestAShardThatIsLostWhileItIsKept(t *testing.T) {
	r := newRig(kernel.New(29), 1)
	a := r.add("a", idA, Config{})
	a.k.Start()
	r.at(5*time.Second+500*time.Millisecond, func() {
		a.k.post(func() {
			a.k.leaving[0] = 1
			a.k.stays(0, 1)
			if n := len(a.k.leaving); n != 0 || len(a.owner.all("lose")) != 0 {
				t.Errorf("a shard whose fence stands is lost, or one of %d is still leaving", n)
			}
			a.k.leaving[0] = 1
			a.k.mu.Lock()
			delete(a.k.held, 0)
			a.k.mu.Unlock()
			a.k.stays(0, 1)
		})
	})
	r.run(t, 5*time.Second+900*time.Millisecond)
	if n := len(a.owner.all("lose")); n != 1 {
		t.Errorf("the owner was told %d times that the shard is lost, want once", n)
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
		{"nothing held yet", 0, load{}, nil, split{share: 100, least: 100, want: 16}},
		{"nothing held yet, a small share", 0, load{}, slices.Repeat([]runstate.Lease{other(1, fresh, load{})}, 9), split{share: 10, least: 10, want: 10}},
		{"nothing held, but runs", 0, load{runs: 10}, nil, split{share: 100, least: 100, want: 16}},
		{"few shards without runs", 10, load{}, nil, split{share: 100, least: 100, want: 16}},
		{"more shards without runs", 30, load{}, nil, split{share: 100, least: 100, want: 30}},
		{"few runs reported yet", 30, load{runs: 3}, nil, split{share: 100, least: 100, want: 30}},
		{"its own lease does not count twice", 50, load{}, []runstate.Lease{other(0xa, fresh, load{})}, split{share: 100, least: 100, want: 50}},
		{"three copies", 20, load{}, []runstate.Lease{other(1, fresh, load{}), other(2, fresh, load{})}, split{share: 34, least: 33, want: 14}},
		{"more than its part", 50, load{}, []runstate.Lease{other(1, fresh, load{}), other(2, fresh, load{})}, split{share: 34, least: 33}},
		{"a dead copy does not count", 50, load{}, []runstate.Lease{other(1, 0, load{})}, split{share: 100, least: 100, want: 50}},
		{"nor does a full one", 50, load{}, []runstate.Lease{other(1, fresh, load{runs: 5000})}, split{share: 100, least: 100, want: 50}},
		{"nor one with little memory", 50, load{}, []runstate.Lease{other(1, fresh, load{memory: 0.71})}, split{share: 100, least: 100, want: 50}},
		{"nor one that leaves", 50, load{}, []runstate.Lease{other(1, fresh, load{draining: true})}, split{share: 100, least: 100, want: 50, soon: true}},
		{"one that leaves, and no room", 50, load{runs: 5000}, []runstate.Lease{other(1, fresh, load{draining: true})}, split{share: 100}},
		{"one that left and is dead", 50, load{}, []runstate.Lease{other(1, 0, load{draining: true})}, split{share: 100, least: 100, want: 50}},
		{"exactly at the ceiling still counts", 50, load{memory: 0.70}, []runstate.Lease{other(1, fresh, load{memory: 0.70})}, split{share: 50, least: 50}},
		{"a lease about to end", 50, load{}, []runstate.Lease{other(1, fresh, load{}), other(2, 2*time.Second, load{}), other(3, time.Second, load{})},
			split{share: 25, least: 25, next: now.Add(time.Second)}},
		{"room for some runs", 10, load{runs: 4000}, nil, split{share: 100, least: 100, want: 2}},
		{"room for less than a shard", 10, load{runs: 4990}, nil, split{share: 100, least: 100, want: 1}},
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

func (q *quiet) Lose(s core.RunShard) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.shards, s)
	return true
}

func (q *quiet) Keep(core.RunShard) bool { return false }

func (q *quiet) Suspend(string) {}
func (q *quiet) Resume()        {}

func (q *quiet) Load() (int, float64, bool) { return 0, 0, false }

func (q *quiet) holds() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.shards)
}
