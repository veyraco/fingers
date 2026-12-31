package recovery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/runstate"
)

// given is what recovery gave the life cycle: how the run ends here, and the job handle of its context.
type given struct {
	parks  bool
	handle []byte
}

type handles struct {
	engine.Lifecycle
	seen *[]given
}

func (h handles) Park(ctx context.Context, r engine.Run, why core.ParkReason, due time.Time, note string) error {
	*h.seen = append(*h.seen, given{true, bytes.Clone(r.Context().Handle)})
	return h.Lifecycle.Park(ctx, r, why, due, note)
}

func (h handles) Fail(ctx context.Context, r engine.Run, c engine.Cause) (engine.Verdict, error) {
	*h.seen = append(*h.seen, given{false, bytes.Clone(r.Context().Handle)})
	return h.Lifecycle.Fail(ctx, r, c)
}

// carried reports whether every run that recovery gave the life cycle had the job handle, and whether it parked or failed one.
func carried(seen []given, parks bool, handle []byte) error {
	found := false
	for _, g := range seen {
		if !bytes.Equal(g.handle, handle) {
			return fmt.Errorf("the life cycle got the job handle %q, want %q", g.handle, handle)
		}
		found = found || g.parks == parks
	}
	if !found {
		return errors.New("recovery did not give the life cycle the run")
	}
	return nil
}

// sealed is a run store that never opens the job handle of one organization, as one whose key is destroyed does.
type sealed struct {
	runstate.Store
	org core.OrgID
}

// Run implements runstate.Store.
func (s sealed) Run(ctx context.Context, org core.OrgID, run core.RunID) (runstate.RunRow, error) {
	if org == s.org {
		return runstate.RunRow{}, errAway
	}
	return s.Store.Run(ctx, org, run)
}

// Recovery finds the runs of a shard in a list, and a list carries no job handle. Whatever it gives the life cycle has the
// handle all the same, because it reads the one run.
func TestRecoveryReadsTheJobHandle(t *testing.T) {
	t.Run("a run that is parked without its journal being read", func(t *testing.T) {
		play(t, 1, 20*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
			var seen []given
			r.life = func(m *member) engine.Lifecycle { return handles{m.life, &seen} }
			var guilty *job
			r.kills(&guilty, "read")
			r.add("a", 1)
			guilty = r.place(core.PriorityBackground, slow(r.answer("look>1"), time.Hour))
			r.at(3*time.Second, func() {
				r.w.Kill("a")
				r.relieves()
			})
			return func() error { return errors.Join(carried(seen, true, guilty.rc.Handle), r.sound()) }
		})
	})
	t.Run("a run whose journal is lost", func(t *testing.T) {
		play(t, 1, 8*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() error {
			var seen []given
			r.life = func(m *member) engine.Lifecycle { return handles{m.life, &seen} }
			r.add("a", 1)
			j := r.place(core.PriorityOrdered, r.answer("set>item:blue"), slow(r.answer(allDone), 10*time.Second))
			j.again = []fake.Answer{r.answer(allDone)}
			j.repeats()
			r.when(func() bool { return len(r.asked) == 2 }, 2*time.Second, func() {
				r.w.Kill("a")
				j.lose(func(int) bool { return true })
				r.add("b", 2)
			})
			return func() error { return errors.Join(carried(seen, false, j.rc.Handle), r.sound()) }
		})
	})
	t.Run("a run whose journal does not answer", func(t *testing.T) {
		play(t, 1, 2*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
			var seen []given
			r.life = func(m *member) engine.Lifecycle { return handles{m.life, &seen} }
			r.config = Config{JournalFor: 15 * time.Second}
			r.add("a", 1)
			j := r.place(core.PriorityOrdered, slow(r.answer("look>1"), time.Hour))
			r.mute = func(run core.RunID) bool { return run == j.run() }
			r.at(3*time.Second, func() {
				r.w.Kill("a")
				r.add("b", 2)
			})
			return func() error {
				return errors.Join(j.parked(core.ParkJournalUnavailable), carried(seen, true, j.rc.Handle), r.sound())
			}
		})
	})
	// One worker looks after the runs of all shards and organizations of a copy, so a read of a handle that does not end
	// would hold up every other run.
	t.Run("a run whose journal does not answer and whose handle does not open", func(t *testing.T) {
		play(t, 1, 2*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
			var seen []given
			r.life = func(m *member) engine.Lifecycle { return handles{m.life, &seen} }
			r.config = Config{AtOnce: 1, JournalFor: 15 * time.Second}
			broken := r.org
			r.recStates = func(_ core.Runtime, s runstate.Store) runstate.Store { return sealed{s, broken} }
			r.add("a", 1)
			j := r.place(core.PriorityOrdered, slow(r.answer("look>1"), time.Hour))
			r.org = core.OrgID{2}
			other := r.place(core.PriorityBackground, slow(r.answer(allDone), 10*time.Second))
			r.org = broken
			r.mute = func(run core.RunID) bool { return run == j.run() }
			r.at(3*time.Second, func() {
				r.w.Kill("a")
				r.add("b", 2)
			})
			return func() error {
				return errors.Join(
					j.parked(core.ParkJournalUnavailable),
					other.ended(core.OutcomeFinished, core.OrderDone),
					carried(seen, true, nil),
					r.sound(),
				)
			}
		})
	})
}

// The owners of the tools are not asked without the job handle. A run that needs their answer and whose handle does not
// open parks for it, and is not taken up again and again.
func TestARunThatNeedsItsHandleParks(t *testing.T) {
	play(t, 1, 2*time.Minute, []fake.Tool{sets(10 * time.Second)}, func(r *rig) func() error {
		r.add("a", 1)
		var b *member
		j := r.place(core.PriorityOrdered, r.answer("set>item:blue"))
		r.when(func() bool { return len(j.changes()) == 1 }, time.Second, func() {
			r.w.Kill("a")
			j.lose(func(int) bool { return true })
			check(r.db.SetHandleFault(r.org, j.run(), runstate.ErrHandle))
			b = r.add("b", 2)
		})
		return func() error {
			if s := b.rec.Stats(); s.NoHandle != 1 || s.LeftOver != 0 {
				return fmt.Errorf("%d parks for a handle, %d runs left over", s.NoHandle, s.LeftOver)
			}
			return errors.Join(j.parked(core.ParkHandleUnavailable), r.sound())
		}
	})
}

// Two runs are taken up alone. A park of the first one for its handle ends its turn, although the store does not give its
// row any more: the next one is taken up at once. With another failure to read the row it waits for aloneFor.
func TestAParkForTheHandleEndsTheTurn(t *testing.T) {
	for name, c := range map[string]struct {
		fault error
		parks bool
	}{
		"a handle that does not open":  {runstate.ErrHandle, true},
		"a handle that never opens":    {runstate.ErrHandleLost, true},
		"a store that does not answer": {errAway, false},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 40*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
				r.add("a", 1)
				step := func() fake.Answer { return slow(r.answer("look>1"), 45*time.Second) }
				first := r.place(core.PriorityPersonWaiting, step())
				next := r.place(core.PriorityBackground, step())
				r.at(3*time.Second, func() {
					r.w.Kill("a")
					r.relieves()
				})
				tried := func(n int16) func() bool {
					return func() bool { return first.row().Tries >= n && next.row().Tries >= n }
				}
				kill := func() { r.w.Kill(r.copies[len(r.copies)-1].name) }
				var died, parked, asked time.Duration
				// The second and the third copy die with both runs in hand, so the fourth takes each of them up alone.
				r.when(tried(1), 2*time.Second, kill)
				r.when(tried(2), 2*time.Second, func() {
					rt := r.w.Runtime("test")
					died = rt.Steady()
					r.onAsk = func(_ string, run core.RunID) {
						if run == next.run() && asked == 0 {
							asked = rt.Steady()
							if !c.parks {
								check(r.db.SetHandleFault(first.rc.Org, first.run(), nil))
							}
						}
					}
					check(r.db.SetHandleFault(first.rc.Org, first.run(), c.fault))
					if c.parks {
						r.when(first.is(core.RunParked), 0, func() { parked = rt.Steady() })
					}
					kill()
				})
				return func() error {
					switch {
					case asked == 0:
						return errors.New("the next run was never taken up")
					case !c.parks:
						if asked-died < aloneFor {
							return fmt.Errorf("the next run was taken up after %s, want the wait of %s", asked-died, aloneFor)
						}
						return r.sound()
					// The park is seen by polling every 100 ms, hence the second of slack below it.
					case parked == 0 || asked < parked-time.Second || asked-parked > 10*time.Second || asked-died >= aloneFor:
						return fmt.Errorf("the first run parked %s after the death, and the next one was taken up %s after it, "+
							"want not before that park and soon after it", parked-died, asked-died)
					}
					return errors.Join(first.parked(core.ParkHandleUnavailable), next.ended(core.OutcomeFinished, core.OrderDone), r.sound())
				}
			})
		})
	}
}
