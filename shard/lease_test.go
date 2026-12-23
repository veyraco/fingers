package shard

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/sim/kernel"
)

// The lease safety scenario. Three copies share four shards over a slow line, with clocks up
// to ten percent fast or slow. In the first minute messages are sometimes very late, two of
// the copies each meet a fault, and the store may change its primary. After that there is
// peace, and the shards must find living holders again.
const (
	leaseTroubleEnds = 60 * time.Second  // no new fault of the line after this
	leaseSettled     = 145 * time.Second // from here on every shard has a holder that acts
	leaseUntil       = 150 * time.Second
	leaseShards      = 4
)

// leasePoints are the points of the store at which a copy can be hit: just before a step,
// and after it, when the copy does not know yet that it was carried out.
var leasePoints = []string{
	"runstate/RenewLease", "runstate/RenewLease" + answerPoint,
	"runstate/RenewLease", "runstate/RenewLease" + answerPoint, // twice as likely
	"runstate/ShardsOf", "runstate/ShardsOf" + answerPoint,
	"runstate/Leases", "runstate/Leases" + answerPoint,
	"runstate/ClaimShards", "runstate/ClaimShards" + answerPoint,
	"runstate/ReleaseShard", "runstate/ReleaseShard" + answerPoint,
}

const answerPoint = "/answer"

// reached counts what happened in all runs of the scenario together. A scenario in which no
// shard is ever lost would prove nothing about losing one.
type reached struct {
	suspended atomic.Int64 // copies that had to stop
	lost      atomic.Int64 // shards that were gone after a lapse
	takeovers atomic.Int64
	found     atomic.Int64 // shards of a claim whose answer was lost
	drained   atomic.Int64 // hand-overs that ended well
	failed    atomic.Int64 // hand-overs that ran out of time
}

func (n *reached) add(m *member) {
	s := m.k.Snapshot()
	n.suspended.Add(int64(s.Suspensions))
	n.lost.Add(int64(s.ShardsLost))
	n.takeovers.Add(int64(s.TakeoverCount))
	for _, ev := range m.owner.all("adopt") {
		if !slices.Contains(m.line.told, ev.grant) {
			n.found.Add(1)
		}
	}
	switch over, err := m.k.over(); {
	case over && err == nil:
		n.drained.Add(1)
	case over:
		n.failed.Add(1)
	}
}

func (n *reached) String() string {
	return fmt.Sprintf("%d suspensions, %d shards lost, %d takeovers, %d shards found, %d hand-overs, %d out of time",
		n.suspended.Load(), n.lost.Load(), n.takeovers.Load(), n.found.Load(), n.drained.Load(), n.failed.Load())
}

// leaseSafety builds the scenario. cfg and plant let a test break the keeper on purpose.
func leaseSafety(name string, cfg Config, plant func(*line), count *reached) kernel.Scenario {
	return kernel.Scenario{Name: name, Until: leaseUntil, Build: func(w *kernel.World) {
		plan := w.Rand()
		between := func(low, high time.Duration) time.Duration {
			return low + time.Duration(plan.Int64N(int64(high-low)+1))
		}
		names := []string{"copy-a", "copy-b", "copy-c"}
		for _, name := range append([]string{"store"}, names...) {
			w.Skew(name, plan.IntN(200_001)-100_000)
		}
		r := newRig(w, leaseShards)
		down := make([]time.Duration, len(names)) // the line of the copy is broken until then
		loses := make([]bool, len(names))         // whether it loses answers or requests
		for i, name := range names {
			m := r.add(name, core.CopyID{byte(i + 1)}, cfg)
			m.line.travel = func() time.Duration {
				if w.Now() < leaseTroubleEnds && plan.IntN(100) == 0 {
					return between(0, 12*time.Second)
				}
				return between(time.Millisecond, 50*time.Millisecond)
			}
			m.line.fail = func(string, int) breakage {
				switch {
				case w.Now() >= down[i]:
					return works
				case loses[i]:
					return answerLost
				}
				return requestLost
			}
			if plant != nil {
				plant(m.line)
			}
			m.owner.change = func() time.Duration { return between(0, 2*time.Second) }
			delay := between(0, time.Duration(i)*10*time.Second)
			m.rt.Go("main", func() {
				m.rt.Sleep(delay)
				m.k.Start()
			})
		}

		for i, m := range r.copies[:2] {
			at := between(5*time.Second, 45*time.Second)
			point, nth := leasePoints[plan.IntN(len(leasePoints))], 1+plan.IntN(3)
			if point == leasePoints[0] || point == leasePoints[1] {
				nth = 1 + plan.IntN(14) // a copy renews all the time; the other steps are rare
			}
			switch plan.IntN(7) {
			case 0:
				w.OnPoint(m.name, point, kernel.FreezeHere(between(time.Second, 30*time.Second)).OnlyNth(nth))
			case 1:
				w.OnPoint(m.name, point, kernel.KillHere().OnlyNth(nth))
			case 2:
				w.OnPoint(m.name, point, kernel.Delay(between(0, 15*time.Second)).OnlyNth(nth))
			case 3:
				r.at(at, func() { w.Freeze(m.name, between(time.Second, 30*time.Second)) })
			case 4:
				r.at(at, func() { w.Kill(m.name) })
			case 5:
				r.at(at, func() {
					down[i], loses[i] = at+between(time.Second, 25*time.Second), plan.IntN(2) == 0
				})
			case 6:
				r.at(at, func() {
					if !w.Killed(m.name) {
						m.drain(context.Background(), new(ending))
					}
				})
			}
		}
		if plan.IntN(3) == 0 {
			at, outage := between(5*time.Second, 40*time.Second), between(0, 15*time.Second)
			r.at(at, func() {
				for i := range down {
					down[i] = max(down[i], at+outage)
				}
			})
			r.at(at+outage, r.db.ChangePrimary)
		}

		r.guard()
		counted := false
		w.Check("peace returns", func() error {
			if w.Now() < leaseSettled {
				return nil
			}
			if !counted {
				counted = true
				for _, m := range r.copies {
					count.add(m)
				}
			}
			return r.settled()
		})
	}}
}

// settled reports whether every shard has a holder that acts, and no copy more than its part.
func (r *rig) settled() error {
	living, holds := 0, map[string]int{}
	for _, m := range r.copies {
		if !r.w.Killed(m.name) && !m.k.isClosed() {
			living++
		}
		for s := range core.RunShard(leaseShards) {
			if _, ok := r.acts(m, s); ok {
				holds[m.name]++
			}
		}
	}
	sum := 0
	for _, m := range r.copies {
		n := holds[m.name]
		if sum += n; n > (leaseShards+living-1)/living {
			return fmt.Errorf("%s holds %d of %d shards, with %d living copies", m.name, n, leaseShards, living)
		}
	}
	if sum != leaseShards {
		return fmt.Errorf("only %d of %d shards have a holder that acts", sum, leaseShards)
	}
	return nil
}

func TestLeaseSafetyOver2000Seeds(t *testing.T) {
	seeds := 2000
	if raceEnabled {
		seeds = 200 // the schedules are the same ones; the detector looks at the memory
	}
	var n reached
	r := kernel.Explore(leaseSafety("lease-safety", Config{}, nil, &n), kernel.Seeds(1, seeds), 0)
	t.Logf("%s: %s", r, &n)
	if !r.OK() {
		t.Fatalf("%s\n%v", r, r.Failures[0])
	}
	if r.Seeds != seeds {
		t.Fatalf("%s: want %d seeds", r, seeds)
	}
	least := min(n.suspended.Load(), n.lost.Load(), n.takeovers.Load(), n.found.Load(), n.drained.Load())
	if least < int64(seeds/50) {
		t.Errorf("the scenario reaches too little: %s", &n)
	}
}

// A test that cannot fail proves nothing. Each planted bug must be found.
func TestLeaseSafetyFindsPlantedBugs(t *testing.T) {
	if raceEnabled {
		t.Skip("nothing here depends on the race detector")
	}
	for _, tc := range []struct {
		name  string
		cfg   Config
		plant func(*line)
	}{
		{
			// A copy that trusts a renewal for almost the whole lease has no room for the drift
			// of the clocks.
			name: "stops too late",
			cfg:  Config{StopAfter: defaultLease - 100*time.Millisecond},
		},
		{
			// A copy that does not notice that its lease was over goes on with shards that
			// another copy has taken.
			name: "does not see the lapse",
			plant: func(l *line) {
				l.alter = func(a renewal, last time.Time) renewal {
					if !last.IsZero() && !a.now.Before(last) {
						a.now = last.Add(-time.Millisecond)
					}
					return a
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := kernel.Explore(leaseSafety("planted", tc.cfg, tc.plant, new(reached)), kernel.Seeds(1, 500), 0)
			if r.OK() {
				t.Fatalf("%s: the planted bug was not found", r)
			}
			found := false
			for _, f := range r.Failures {
				found = found || f.Name == "one holder"
			}
			if !found {
				t.Fatalf("%s: found something else:\n%v", r, r.Failures[0])
			}
		})
	}
}
