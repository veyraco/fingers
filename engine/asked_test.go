package engine

import (
	"context"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/sim/kernel"
)

// The tests of this file are about an answer about the rights of a run that comes late (Access.StillAllowed, RC93): nothing
// starts in front of it, the copy keeps its lease, and a stop, a lost lease and the end of the program end the wait.

// whenAsked runs fn once, a while after a question about the rights stands open and the log has an entry that begins with after.
func (r *rig) whenAsked(after string, later time.Duration, fn func(rt core.Runtime)) {
	rt := r.w.Runtime("test")
	rt.Go("when asked", func() {
		for after != "" && r.count(after) == 0 || r.host.Access.Waiting() == 0 {
			rt.Sleep(20 * time.Millisecond)
		}
		rt.Sleep(later)
		fn(rt)
	})
}

// A run whose every question is answered late does its work, with each step behind its answer, and stays where it is.
func TestTheAnswerAboutTheRightsComesLate(t *testing.T) {
	play(t, 5, 5*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("look>a"), r.says(allDone)))
		r.host.Access.Late(20 * time.Second)
		return func() {
			j.ended(core.OutcomeFinished)
			if row := j.row(); row.LastEpoch != 1 || r.count("call look") != 1 {
				t.Errorf("the epoch is %d after %d calls", row.LastEpoch, r.count("call look"))
			}
		}
	})
}

// A stop is heard while the run waits for an answer: it ends within 5 seconds, and nothing begins any more, also when the
// host says yes afterwards.
func TestAStopEndsTheWaitForTheAnswer(t *testing.T) {
	for name, one := range map[string]struct {
		after string // the question that is open when this is in the log
		deaf  bool   // the host answers yes, although the context has ended
		late  time.Duration
		says  []string
	}{
		"before the first step": {late: time.Hour},
		"before the next step":  {after: "call look", late: time.Hour, says: []string{"look>a"}},
		"before a change":       {after: "call set", late: time.Hour, says: []string{"set>a", "set>b"}},
		"a yes after the stop":  {deaf: true, late: 3 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 3*time.Minute, []fake.Tool{looks(2 * time.Second), sets(2 * time.Second)}, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				if one.says != nil {
					check(r.script.Add(r.says(one.says...), r.says(allDone)))
				} else {
					check(r.script.Add(r.says(allDone)))
				}
				if one.deaf {
					r.host.Access.Deaf()
				}
				if one.after == "" {
					r.host.Access.Late(one.late)
				} else {
					r.when(one.after, 500*time.Millisecond, func() { r.host.Access.Late(one.late) })
				}
				stopped := false
				r.whenAsked(one.after, time.Second, func(rt core.Runtime) {
					calls, steps := r.count("call"), r.count("model")
					j.send(journal.SignalStop, 1, "")
					j.wake(WakeSignal)
					rt.Sleep(5 * time.Second)
					j.ended(core.OutcomeStopped)
					if more, later := r.count("call")-calls, r.count("model")-steps; more != 0 || later != 0 {
						t.Errorf("after the stop %d calls and %d model steps began", more, later)
					}
					stopped = true
				})
				return func() {
					if !stopped {
						t.Error("no question stood open")
					}
				}
			})
		})
	}
}

// A copy that loses its lease, or ends without a hand-over, while a run waits for an answer, gives the wait up at once. The
// next holder does the work.
func TestALostLeaseEndsTheWaitForTheAnswer(t *testing.T) {
	play(t, 5, 5*time.Minute, nil, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says(allDone)))
		r.host.Access.Late(time.Hour)
		lost := false
		r.whenAsked("", time.Second, func(rt core.Runtime) {
			r.host.Access.Late(0)
			m.rt.Go("close", func() {
				ended, end := context.WithCancel(context.Background())
				end()
				_ = m.k.Drain(ended) // the copy stops at once: no shard is given away
			})
			rt.Sleep(time.Second)
			if n := r.host.Access.Waiting(); n != 0 {
				t.Errorf("%d questions stand open 1 s after the lease was lost", n)
			}
			if n := r.count("model"); n != 0 {
				t.Errorf("%d model steps began without an answer", n)
			}
			r.add("b", 2, Hooks{})
			lost = true
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if row := j.row(); !lost || row.LastEpoch != 2 {
				t.Errorf("the lease was lost: %t, and the last epoch is %d", lost, row.LastEpoch)
			}
		}
	})
}

// A program that ends hands its shards over. A run that waits for an answer waits no longer then.
func TestShutdownEndsTheWaitForTheAnswer(t *testing.T) {
	play(t, 5, 5*time.Minute, nil, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says(allDone)))
		r.host.Access.Late(time.Hour)
		left := false
		r.whenAsked("", time.Second, func(core.Runtime) {
			r.host.Access.Late(0)
			r.add("b", 2, Hooks{})
			m.drain()
			r.whenLeaving(m, j, func(rt core.Runtime) {
				rt.Sleep(time.Second)
				if n := r.host.Access.Waiting(); n != 0 {
					t.Errorf("%d questions stand open 1 s after the shard began to leave", n)
				}
				left = true
			})
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if row := j.row(); !left || row.LastEpoch != 2 {
				t.Errorf("the shard left: %t, and the last epoch is %d", left, row.LastEpoch)
			}
		}
	})
}

// An emergency stop that comes while the question in front of a call is open parks the run, and the call does not begin.
func TestAnEmergencyStopDuringTheWait(t *testing.T) {
	play(t, 5, 2*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("set>a"), r.says(allDone)))
		r.host.Access.Late(5 * time.Second)
		// The call is asked about twice, for 5 s each time: the stop comes while the second question is open.
		r.when("journal answer", 7*time.Second, func() {
			if r.host.Access.Waiting() != 1 {
				t.Error("no question stood open")
			}
			r.host.Definitions.Stop(fake.AgentGardener, whyNot)
		})
		return func() {
			j.parked(core.ParkEmergencyStop)
			if n := r.count("call"); n != 0 {
				t.Errorf("%d calls began", n)
			}
		}
	})
}

// saving is a sandbox session that notes when the files of a turn are saved.
type saving struct {
	noSandbox
	r  *rig
	at *[]time.Duration
}

func (s saving) EndOfTurn(context.Context, Run) error {
	*s.at = append(*s.at, s.r.w.Now())
	return nil
}

// The save of the run's own files is no act for a person: it does not wait for the answer of a question that is open or
// about to be asked, so that nothing is lost.
func TestTheSaveOfTheFilesDoesNotWait(t *testing.T) {
	play(t, 5, 3*time.Minute, []fake.Tool{looks(2 * time.Second)}, func(r *rig) func() {
		var saves []time.Duration
		r.add("a", 1, Hooks{Sandbox: saving{r: r, at: &saves}})
		j := r.place(nil)
		check(r.script.Add(r.says("look>a"), r.says(allDone)))
		var from time.Duration
		r.when("call look", 500*time.Millisecond, func() {
			from = r.w.Now()
			r.host.Access.Late(10 * time.Second)
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if len(saves) == 0 || from == 0 || saves[0]-from >= 10*time.Second {
				t.Errorf("the question was late from %v on, and the files were saved at %v", from, saves)
			}
		}
	})
}

// An answer can come in a moment in which the lease of the copy cannot be proved and the shard is not lost: what waited for
// it starts only when the lease is proved again (FG29).
func TestALateAnswerWaitsForTheProofOfTheLease(t *testing.T) {
	play(t, 5, 5*time.Minute, nil, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says(allDone), r.says(allDone)))
		r.host.Access.Late(10 * time.Second)
		lapsed := false
		// The first question is the one at the start of the turn. The one that is open 11 s later stands in front of the model step,
		// behind the look at the lease there.
		r.whenAsked("", 11*time.Second, func(rt core.Runtime) {
			r.host.Access.Late(0)
			// Four renewals hang for longer than the copy trusts its last one, and it is the only copy: the shard stays with it.
			for n := range 4 {
				r.w.OnPoint("a", "runstate/RenewLease", kernel.Delay(8*time.Second).OnlyNth(n+1))
			}
			rt.Sleep(8500 * time.Millisecond)
			if _, holds := m.k.Fence(j.row().RunShard); !holds || m.k.Valid() || r.host.Access.Waiting() != 1 {
				t.Errorf("holds %t, proved %t, %d open questions", holds, m.k.Valid(), r.host.Access.Waiting())
			}
			rt.Sleep(time.Second) // the answer has come
			if n := r.count("model"); n != 0 || m.k.Valid() {
				t.Errorf("%d model steps began, and the lease is proved: %t", n, m.k.Valid())
			}
			lapsed = true
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if !lapsed {
				t.Error("the lease never lapsed")
			}
		}
	})
}

// A question that ends because the shard leaves notes it for the run, although the task of the run goes on until its other
// calls are over. When the shard is kept before that, the run goes on at once under the same epoch, and its time counts on.
func TestARunWhoseQuestionSawTheHandoverGoesOnWhenTheShardIsKept(t *testing.T) {
	look := looks(40 * time.Second)
	look.Limit.Timeout = 2 * look.Takes
	play(t, 5, 5*time.Minute, []fake.Tool{look}, func(r *rig) func() {
		r.sideBySide = true
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("look>a", "look>b"), r.says(allDone), r.says(allDone)))
		r.host.Access.Late(10 * time.Second)
		var h *handing
		went := false
		// The first call runs, and the question in front of the second one is open.
		r.whenAsked("call look", time.Second, func(rt core.Runtime) {
			from, first := r.w.Now(), m.e.actors()[0]
			began := first.began
			h = m.lose(j)
			rt.Sleep(2 * time.Second)
			if n := r.host.Access.Waiting(); n != 0 {
				t.Errorf("%d questions stand open 2 s after the shard began to leave", n)
			}
			if !h.keep() {
				t.Error("the shard could not be kept while a call ran")
			}
			for now := m.e.actors(); len(now) == 0 || now[0] == first; now = m.e.actors() {
				rt.Sleep(100 * time.Millisecond)
			}
			// The call had at most 39 s left, and the sweep comes every second.
			if took := r.w.Now() - from; took > 42*time.Second {
				t.Errorf("the run went on after %v", took)
			}
			if got := m.e.actors()[0].began; got != began {
				t.Errorf("the run counts its time from %v, not from %v", got, began)
			}
			went = true
		})
		return func() {
			h.kept(t)
			j.ended(core.OutcomeFinished)
			if epoch := j.row().LastEpoch; !went || epoch != 1 {
				t.Errorf("the run went on: %t, under epoch %d", went, epoch)
			}
		}
	})
}
