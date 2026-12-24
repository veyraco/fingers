package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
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
						if status := m.e.Wake(r.org, j.rc.Run, WakeSignal); status != WakeAccepted {
							t.Errorf("the wake for the stop got the answer %d", status)
						}
						if status := m.e.Wake(r.org, j.rc.Run, WakePlaced); status != WakeNotHolder {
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
						if status := m.e.Wake(r.org, late.rc.Run, why); status != WakeNotHolder {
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
				said = m.e.Approve(r.org, j.rc.Run, d)
				lose()
				return
			}
			lose()
			r.w.Runtime("test").Point("test/yes")
			said = m.e.Approve(r.org, j.rc.Run, d)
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
