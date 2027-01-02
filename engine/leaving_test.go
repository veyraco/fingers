package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// whenLeaving runs fn when a copy has begun to give the shard of a run away and the run is still there.
func (r *rig) whenLeaving(m *member, j *job, fn func(rt core.Runtime)) {
	rt, id := r.w.Runtime("test"), core.ShardOf(j.rc.Run, shards)
	rt.Go("leaving", func() {
		for {
			if s := m.e.shard(id); s != nil && m.e.leaves(s) {
				fn(rt)
				return
			}
			rt.Sleep(20 * time.Millisecond)
		}
	})
}

// A stop is heard while the copy gives the shard away, by the wake and by the sweep (GT6, FG54). The copy that has the run ends it:
// the next holder finds a run that is over.
func TestAStopIsHeardWhileTheShardLeaves(t *testing.T) {
	for name, wakes := range map[string]bool{"a wake": true, "a sweep": false} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 2*time.Minute, []fake.Tool{sets(3 * time.Second)}, func(r *rig) func() {
				m := r.add("a", 1, Hooks{})
				var next *member
				j := r.place(nil)
				check(r.script.Add(r.says("set>a", "set>b", "set>c", "set>d", "set>e", "set>f", "set>g", "set>h")))
				r.when("call set", 500*time.Millisecond, m.drain)
				r.whenLeaving(m, j, func(rt core.Runtime) {
					next = r.add("b", 2, Hooks{})
					j.send(journal.SignalStop, 1, "")
					before := r.count("call")
					if wakes {
						if status := m.e.Wake(r.org, j.rc.Run, core.ShardOf(j.rc.Run, shards), WakeSignal); status != WakeAccepted {
							t.Errorf("the wake for the stop got the answer %d", status)
						}
						if status := m.e.Wake(r.org, j.rc.Run, core.ShardOf(j.rc.Run, shards), WakePlaced); status != WakeNotHolder {
							t.Errorf("the wake for a place got the answer %d", status)
						}
						rt.Sleep(50 * time.Millisecond)
						for _, a := range m.e.actors() {
							if !a.halt.stopped() {
								t.Error("the run did not hear the stop at once")
							}
						}
					}
					rt.Sleep(4 * time.Second) // a sweep, the 2 s of a call, and room
					if s := j.row().State; s != core.RunEnded {
						t.Errorf("4 s after the stop the run is %s", s)
					}
					if n := r.count("call") - before; n > 1 {
						t.Errorf("%d calls began after the stop", n)
					}
				})
				return func() {
					j.ended(core.OutcomeStopped)
					if got := j.kinds(); got != "open answer results steer close" || j.row().LastEpoch != 1 {
						t.Errorf("the journal is %s, and its last epoch %d", got, j.row().LastEpoch)
					}
					if next == nil {
						t.Fatal("the shard never left")
					}
					if a, b := m.e.Stats().StopsApplied, next.e.Stats().StopsApplied; a != 1 || b != 0 {
						t.Errorf("the first copy applied %d stops and the next one %d", a, b)
					}
				}
			})
		})
	}
}

// A message that comes while the shard is given away is written by the copy that has the run, at the end of the turn. The next
// holder reads it from the journal, and the model reads it once (S-072).
func TestAMessageWhileTheShardLeaves(t *testing.T) {
	const text = "Take the blue ones."
	for name, c := range map[string]struct {
		begins, kinds string
		answers       func(r *rig) []fake.Answer
	}{
		"during a call": {"call set", "open answer results steer open answer close", func(r *rig) []fake.Answer {
			return []fake.Answer{r.says("set>a", "set>b", "set>c")}
		}},
		"during the last answer": {"journal results", "open answer results answer steer open answer close", func(r *rig) []fake.Answer {
			last := r.says("One moment.")
			last.Wait = 8 * time.Second
			return []fake.Answer{r.says("set>a"), last}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 3*time.Minute, []fake.Tool{sets(3 * time.Second)}, func(r *rig) func() {
				m := r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(c.answers(r)...))
				check(r.script.Add(r.says(allDone)))
				r.when(c.begins, 500*time.Millisecond, m.drain)
				r.whenLeaving(m, j, func(core.Runtime) {
					r.add("b", 2, Hooks{})
					j.send(journal.SignalSteer, 1, text)
					j.wake(WakeSignal)
				})
				return func() {
					j.ended(core.OutcomeFinished)
					j.grows()
					if got := j.kinds(); got != c.kinds {
						t.Errorf("the journal is %s, want %s", got, c.kinds)
					}
					sent := j.sent()
					if kept, read := strings.Count(j.texts(), text), strings.Count(sent[len(sent)-1], text); kept != 1 || read != 1 {
						t.Errorf("the message stands %d times in the journal and %d times in the last request", kept, read)
					}
					if row := j.row(); row.SignalApplied != 1 || row.LastEpoch != 2 {
						t.Errorf("%d signals were applied, and the last epoch is %d", row.SignalApplied, row.LastEpoch)
					}
				}
			})
		})
	}
}

// A copy that gives a shard away starts no run of it, whatever a wake or a sweep finds: the next holder does (FG29). A copy that
// ends starts nothing at all; one that only gives some shards to another copy goes on starting the runs of the others.
func TestNoRunStartsWhileTheShardLeaves(t *testing.T) {
	for name, one := range map[string]bool{"the copy ends": false, "only the shard goes": true} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 3*time.Minute, []fake.Tool{sets(3 * time.Second)}, func(r *rig) func() {
				m := r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.AddFor(j.rc.Run, r.says("set>a", "set>b", "set>c", "set>d"), r.says(allDone)))
				var late *job
				r.when("call set", 500*time.Millisecond, func() {
					if !one {
						m.drain()
						return
					}
					m.rt.Go("lose", func() {
						m.e.Lose(j.row().RunShard)
						m.drain() // the store gives the shard to the next copy only now
					})
				})
				r.whenLeaving(m, j, func(core.Runtime) {
					r.add("b", 2, Hooks{})
					for late == nil || late.row().RunShard != j.row().RunShard {
						late = r.place(nil)
						check(r.script.AddFor(late.rc.Run, r.says(allDone)))
					}
					late.send(journal.SignalSteer, 1, "Take the blue ones.")
					for _, why := range []WakeReason{WakePlaced, WakeResume, WakeSignal} {
						if status := m.e.Wake(r.org, late.rc.Run, core.ShardOf(late.rc.Run, shards), why); status != WakeNotHolder {
							t.Errorf("a wake for the reason %d got the answer %d", why, status)
						}
					}
				})
				return func() {
					j.ended(core.OutcomeFinished)
					if late == nil {
						t.Fatal("the shard never left")
					}
					late.ended(core.OutcomeFinished)
					if first := late.entries()[0].Pos.Epoch; first != 2 {
						t.Errorf("the late run began under epoch %d", first)
					}
				}
			})
		})
	}
}

// A yes to a run that keeps its place is used or refused, also at the moment in which the shard begins to leave. When Approve says
// that it was used, the call runs here; otherwise the next holder gets the yes from the life cycle (S-101).
func TestAYesAtTheMomentTheShardLeaves(t *testing.T) {
	used, refused := 0, 0
	play(t, 40, 5*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("setprice>a")))
		said := false
		first := r.w.Rand().IntN(2) == 0
		r.when("journal answer", 10*time.Second, func() {
			d := digest("setprice", "a")
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: d})
			lose := func() { m.rt.Go("lose", func() { m.e.Lose(j.row().RunShard) }) }
			if first {
				said = m.e.Approve(r.org, j.rc.Run, port.Yes{Digest: d})
				lose()
				return
			}
			lose()
			r.w.Runtime("test").Point("test/yes")
			said = m.e.Approve(r.org, j.rc.Run, port.Yes{Digest: d})
		})
		return func() {
			if made := r.changes()["a"] == 1; made != said {
				t.Errorf("the yes was used: %v, and the change was made: %v", said, made)
			}
			if said {
				used++
			} else {
				refused++
			}
			if n := r.count("model"); n != 1 {
				t.Errorf("%d model steps, want one: the next turn is for the next holder", n)
			}
		}
	})
	if used == 0 || refused == 0 {
		t.Errorf("%d yeses were used and %d refused, want some of both", used, refused)
	}
}

// handing is a hand-over that the test makes in place of the keeper.
type handing struct {
	m     *member
	shard core.RunShard
	gone  *bool // what Lose returned; nil while it runs
}

// lose gives the shard of a run away as the keeper does, in a task of its own.
func (m *member) lose(j *job) *handing {
	h := &handing{m: m, shard: core.ShardOf(j.rc.Run, shards)}
	m.rt.Go("lose", func() {
		gone := m.e.Lose(h.shard)
		h.gone = &gone
	})
	return h
}

// keep takes the hand-over back.
func (h *handing) keep() bool { return h.m.e.Keep(h.shard) }

// kept fails the test when the shard was not kept, or when the engine lost it.
func (h *handing) kept(t *testing.T) {
	t.Helper()
	if s := h.m.e.shard(h.shard); h.gone == nil || *h.gone || s == nil || h.m.e.leaves(s) {
		t.Error("the shard was not kept")
	}
}

// long returns a changing tool whose call takes that long.
func long(name string, takes time.Duration) fake.Tool {
	t := tool(name, core.EffectRepeatableWithKey, takes)
	t.Limit.Timeout = 2 * takes
	return t
}

// beside places an order whose run is in the shard of j.
func (r *rig) beside(j *job, change func(o *runstate.OrderRow), answers ...fake.Answer) *job {
	for {
		n := r.place(change)
		if core.ShardOf(n.rc.Run, shards) == core.ShardOf(j.rc.Run, shards) {
			check(r.script.AddFor(n.rc.Run, answers...))
			return n
		}
		check(r.script.AddFor(n.rc.Run, r.says(allDone)))
	}
}

// A shard that the copy keeps goes on as if it had never been given away (S-072, FG29): the run whose call held it up begins its next turn
// under the same epoch, and what waited in the meantime is served at once, here the stop of a parked run and an order that only had
// its place.
func TestAShardThatIsKeptGoesOn(t *testing.T) {
	play(t, 10, 3*time.Minute, []fake.Tool{long("set", 40*time.Second), asks()}, func(r *rig) func() {
		r.config.HoldLongest = time.Second
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.AddFor(j.rc.Run, r.says("set>a"), r.says("set>b"), r.says(allDone)))
		parked := r.beside(j, nil, r.says("setprice>x"))
		var late *job
		var h *handing
		r.when("call set", 10*time.Second, func() {
			parked.parked(core.ParkApproval)
			h = m.lose(j)
			rt := r.w.Runtime("test")
			rt.Sleep(time.Second)
			parked.send(journal.SignalStop, 1, "")
			late = r.beside(j, nil, r.says(allDone))
			rt.Sleep(9 * time.Second)
			if p, l := parked.row().State, late.row().State; p != core.RunParked || l != core.RunPlaced {
				t.Errorf("while the shard leaves the parked run is %s and the new one %s", p, l)
			}
			if !h.keep() {
				t.Error("the shard could not be kept while a call ran")
			}
			rt.Sleep(2 * time.Second)
			parked.ended(core.OutcomeStopped)
			late.ended(core.OutcomeFinished)
			if s := j.row().State; s != core.RunRunning {
				t.Errorf("the run whose call goes on is %s", s)
			}
		})
		return func() {
			h.kept(t)
			j.ended(core.OutcomeFinished)
			j.grows()
			for _, one := range []*job{j, parked, late} {
				if epoch := one.row().LastEpoch; epoch != 1 {
					t.Errorf("a run ended under epoch %d, want 1", epoch)
				}
			}
			if c := r.changes(); c["a"] != 1 || c["b"] != 1 || c["x"] != 0 {
				t.Errorf("the changes are %v", c)
			}
		}
	})
}

// A run that waits for a yes gives its place up when the shard begins to leave. When the shard is kept it takes the place again: a
// yes is used, and the time that it had used before goes on counting (FG45, S-101).
func TestARunThatLeftItsPlaceGoesOn(t *testing.T) {
	for name, yes := range map[string]bool{"a yes": true, "nobody answers": false} {
		t.Run(name, func(t *testing.T) {
			play(t, 10, 4*time.Minute, []fake.Tool{long("set", 80*time.Second), asks()}, func(r *rig) func() {
				r.config.HoldPart = 1 // it waits for a yes until its time is over
				m := r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.AddFor(j.rc.Run, r.says("set>a"), r.says(allDone)))
				waits := r.beside(j, func(o *runstate.OrderRow) { o.LongestRunSeconds = 100 }, r.says("setprice>x"), r.says(allDone))
				var h *handing
				r.when("call set", 20*time.Second, func() {
					h = m.lose(j)
					rt, d := r.w.Runtime("test"), digest("setprice", "x")
					rt.Sleep(30 * time.Second)
					if m.e.Approve(r.org, waits.rc.Run, port.Yes{Digest: d}) {
						t.Error("a yes was taken while the shard leaves")
					}
					if !h.keep() {
						t.Error("the shard could not be kept while a call ran")
					}
					rt.Sleep(2 * time.Second)
					if yes {
						r.host.Tools.Approve(waits.rc, port.ToolPlan{Digest: d})
						if !m.e.Approve(r.org, waits.rc.Run, port.Yes{Digest: d}) {
							t.Error("the run does not wait for its yes again")
						}
						return
					}
					rt.Sleep(40 * time.Second) // 92 s after its place
					if s := waits.row().State; s != core.RunRunning {
						t.Errorf("before its time is over the run is %s", s)
					}
					rt.Sleep(15 * time.Second)
					waits.parked(core.ParkApproval)
				})
				return func() {
					h.kept(t)
					j.ended(core.OutcomeFinished)
					if yes {
						waits.ended(core.OutcomeFinished)
						waits.grows()
					}
					if made := r.changes()["x"] == 1; made != yes {
						t.Errorf("a yes was given: %t, and the change was made: %t", yes, made)
					}
				}
			})
		})
	}
}

// Recovery passes over the runs that are left when the shard leaves, and says nothing about it. When the shard is kept it is asked
// again, so no run waits for the next holder that never comes: also when the shard is kept while it is still in the middle of a run.
func TestRecoveryOfAShardThatIsKeptIsBegunAgain(t *testing.T) {
	t.Run("it was over", func(t *testing.T) { recoversAgain(t, 0) })
	t.Run("it still works", func(t *testing.T) { recoversAgain(t, 5500*time.Millisecond) })
}

// recoversAgain keeps a shard 5 s after it began to leave. Its recovery ends that long after it saw the shard leaving.
func recoversAgain(t *testing.T, works time.Duration) {
	play(t, 5, 2*time.Minute, []fake.Tool{long("set", 30*time.Second)}, func(r *rig) func() {
		again := &interrupted{works: works}
		m := r.add("a", 1, Hooks{Recovery: again})
		j := r.place(nil)
		check(r.script.Add(r.says("set>a"), r.says(allDone)))
		again.shard = core.ShardOf(j.rc.Run, shards)
		var h *handing
		r.when("call set", time.Second, func() {
			h = m.lose(j)
			rt := r.w.Runtime("test")
			rt.Sleep(5 * time.Second)
			if again.calls != 1 {
				t.Errorf("recovery was asked %d times before the shard was kept", again.calls)
			}
			if !h.keep() {
				t.Error("the shard could not be kept while a call ran")
			}
			rt.Sleep(time.Second)
			if again.calls != 2 {
				t.Errorf("recovery was asked %d times, want once more", again.calls)
			}
		})
		return func() {
			h.kept(t)
			j.ended(core.OutcomeFinished)
			if s := m.e.shard(h.shard); s.adopting {
				t.Error("the recovery of the shard is not over")
			}
		}
	})
}

// interrupted is a recovery that has work in one shard until that shard leaves.
type interrupted struct {
	recovering
	shard core.RunShard
	works time.Duration // how long it is in the middle of a run when the shard begins to leave
	calls int
}

func (i *interrupted) Adopt(ctx context.Context, e *Engine, g runstate.ShardGrant, previous *runstate.Lease) error {
	if g.Shard != i.shard {
		return i.recovering.Adopt(ctx, e, g, previous)
	}
	i.calls++
	if _, err := e.LeftOver(ctx, g.Shard); err != nil || i.calls > 1 {
		return err
	}
	for !e.Leaving(g.Shard) {
		e.d.RT.Sleep(100 * time.Millisecond)
	}
	e.d.RT.Sleep(i.works)
	return nil
}

// When the last turn ends at about the moment at which the copy takes the shard back, exactly one of the two happens (FG29): Keep
// says true, Lose false and the run goes on, or Keep says false, Lose true and the next holder has the rest.
func TestTheLastTurnEndsWhenTheShardIsKept(t *testing.T) {
	kept, gone := 0, 0
	play(t, 200, 30*time.Second, []fake.Tool{sets(3 * time.Second)}, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("set>a"), r.says(allDone)))
		var h *handing
		keeps := false
		moment := time.Duration(r.w.Rand().IntN(200)-60) * time.Millisecond
		r.when("call set", 0, func() {
			h = m.lose(j)
			rt := r.w.Runtime("test")
			rt.Sleep(2980*time.Millisecond + moment) // the call was seen up to 20 ms late
			keeps = h.keep()
		})
		return func() {
			if h.gone == nil || *h.gone == keeps {
				t.Fatalf("Keep said %t, and Lose has returned the same or not at all", keeps)
			}
			if here := m.e.shard(h.shard) != nil; here != keeps {
				t.Errorf("Keep said %t, and the engine has the shard: %t", keeps, here)
			}
			if !keeps {
				gone++
				if n := r.count("model"); n != 1 {
					t.Errorf("%d model steps, want one: the next turn is for the next holder", n)
				}
				return
			}
			kept++
			j.ended(core.OutcomeFinished)
			if epoch := j.row().LastEpoch; epoch != 1 {
				t.Errorf("the run ended under epoch %d, want 1", epoch)
			}
		}
	})
	if kept < 20 || gone < 20 {
		t.Errorf("the shard was kept %d times and released %d times, want some of both", kept, gone)
	}
}

// A yes that is taken at the moment the shard leaves is used here, also for a run whose conversation the sweep took to save memory:
// it is read again before the call runs (FG55). The shard is kept, so the next request shows whether everything was there.
func TestAYesAsTheShardLeavesForARunWithoutItsConversation(t *testing.T) {
	price := asks()
	price.Takes = 3 * time.Second
	play(t, 40, 2*time.Minute, []fake.Tool{looks(0), price}, func(r *rig) func() {
		used := 0.1
		r.config.Memory = func() float64 { return used }
		r.config.IdleRelease = time.Second
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("look>a"), r.says("setprice>a"), r.says(allDone)))
		r.when("row setprice", time.Second, func() { used = 0.9 })
		var h *handing
		r.when("row setprice", 10*time.Second, func() {
			if m.e.actors()[0].pieces != nil {
				t.Error("the sweep did not take the conversation")
			}
			d := digest("setprice", "a")
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: d})
			if !m.e.Approve(r.org, j.rc.Run, port.Yes{Digest: d}) {
				t.Error("the yes was not taken")
			}
			h = m.lose(j)
			r.w.Runtime("test").Sleep(time.Second)
			if !h.keep() {
				t.Error("the shard could not be kept while the call ran")
			}
		})
		return func() {
			h.kept(t)
			j.ended(core.OutcomeFinished)
			j.grows()
			if n := len(j.sent()); n != 3 || r.changes()["a"] != 1 {
				t.Errorf("%d requests, want 3, and the changes are %v", n, r.changes())
			}
		}
	})
}
