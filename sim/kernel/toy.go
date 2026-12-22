package kernel

import (
	"errors"
	"math/rand/v2"
	"time"

	"github.com/veyraco/fingers/core"
)

// The numbers of the toy lease. They have the shape of the engine's lease (a length, a
// renewal interval, and a time after which a holder stops), but they are the toy's own.
const (
	toyLength = 10 * time.Second // how long the store keeps a lease after a renewal
	toyRenew  = 3 * time.Second  // how long a copy waits between renewals
	toyStop   = 7 * time.Second  // how long a copy trusts a renewal, from the moment it started
	toyUntil  = 60 * time.Second // the length of one run
)

// Names of the two toy scenarios.
const (
	ToyLeaseName       = "toy-lease"
	ToyLeasePlantedBug = "toy-lease-planted-bug"
)

// ToyLease returns the reference scenario of the kernel: two copies renew one lease at a
// store over a slow network, with their clocks up to ten percent fast or slow, while one
// of them is frozen, killed or delayed at a point chosen from the seed. The invariant is
// lease safety: never do both copies hold the lease by their own clocks.
//
// A copy must count its lease from the moment its renewal started. With planted set, the
// copies count from the moment the answer arrived instead; that is the bug the kernel
// must find. It shows when a copy is frozen for long between the answer and its use.
func ToyLease(planted bool) Scenario {
	name := ToyLeaseName
	if planted {
		name = ToyLeasePlantedBug
	}
	return Scenario{Name: name, Until: toyUntil, Build: func(w *World) { buildToyLease(w, planted) }}
}

// toyStore is the lease store. It has a clock of its own and is used by one task at a
// time, between two scheduling points.
type toyStore struct {
	rt      core.Runtime
	holder  string
	expires time.Duration // on the store's clock
}

// renew gives the lease to who, or extends it, and reports whether who holds it now.
func (s *toyStore) renew(who string) bool {
	now := s.rt.Steady()
	if s.holder != who && now < s.expires {
		return false
	}
	s.holder = who
	s.expires = now + toyLength
	return true
}

// toyCopy is one copy that wants the lease.
type toyCopy struct {
	name       string
	rt         core.Runtime
	store      *toyStore
	plan       *rand.Rand
	planted    bool
	validUntil time.Duration // on the copy's clock; the copy holds the lease before it
}

// holds reports whether the copy holds the lease by its own clock.
func (c *toyCopy) holds() bool { return c.rt.Steady() < c.validUntil }

// network returns how long one message travels: 1 to 50 ms.
func (c *toyCopy) network() time.Duration {
	return time.Duration(1+c.plan.IntN(50)) * time.Millisecond
}

// loop renews the lease for ever.
func (c *toyCopy) loop() {
	for {
		started := c.rt.Steady()
		c.rt.Point("renew.send")
		c.rt.Sleep(c.network())
		granted := c.store.renew(c.name)
		c.rt.Sleep(c.network())
		c.rt.Point("renew.answer")
		if granted {
			from := started
			if c.planted {
				from = c.rt.Steady() // the planted bug: the time the answer needed is not counted
			}
			c.validUntil = from + toyStop
		}
		c.rt.Sleep(toyRenew)
	}
}

// buildToyLease sets up the two copies, the store, one fault from the seed and the
// invariant.
func buildToyLease(w *World, planted bool) {
	plan := w.Rand()
	store := &toyStore{rt: w.Runtime("store")}
	names := []string{"copy-a", "copy-b"}
	copies := make([]*toyCopy, len(names))
	for i, name := range names {
		w.Skew(name, plan.IntN(200_001)-100_000)
		c := &toyCopy{name: name, rt: w.Runtime(name), store: store, plan: plan, planted: planted}
		copies[i] = c
		c.rt.Go("lease", c.loop)
	}

	victim := names[plan.IntN(len(names))]
	nth := 1 + plan.IntN(15)
	switch plan.IntN(3) {
	case 0:
		w.OnPoint(victim, "renew.answer", FreezeHere(time.Duration(1+plan.IntN(15))*time.Second).OnlyNth(nth))
	case 1:
		w.OnPoint(victim, "renew.send", KillHere().OnlyNth(nth))
	case 2:
		w.OnPoint(victim, "renew.answer", Delay(time.Duration(plan.IntN(6000))*time.Millisecond).OnlyNth(nth))
	}

	w.Check("one holder", func() error {
		holders := 0
		for _, c := range copies {
			if !w.Killed(c.name) && c.holds() {
				holders++
			}
		}
		if holders > 1 {
			return errors.New("both copies hold the lease by their own clocks")
		}
		return nil
	})
}
