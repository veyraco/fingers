package recovery

import (
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/sim/kernel"
)

// steps are the points at which a copy can die, by the steps of docs/architecture/turn.md: check, build, send, read,
// answer, tools and results. The last one is the end of the run, with its proof.
var steps = [8][]string{
	{"engine/check"},
	{"engine/build"},
	{"engine/send", "model/Step"},
	{"engine/read", "model/Step/answer"},
	{
		"engine/answer", "tools/Plan", "toolcall/planned", "runstate/PlanChanges", "runstate/PlanChanges/answer", "toolcall/written",
		"engine/seal", "engine/journal", "engine/journaled",
	},
	{
		"engine/tools", "toolcall/start", "tools/Execute", "tools/Execute/answer", "toolcall/ended", "runstate/SettleChange",
		"runstate/SettleChange/answer",
	},
	{"engine/results", "engine/journal", "engine/journaled"},
	{"engine/done", "proof/Check", "lifecycle/state", "runstate/EndRun", "runstate/EndRun/answer"},
}

// visits is how often a run passes the points of a step, about.
var visits = [len(steps)]int{4, 4, 4, 4, 3, 5, 3, 1}

// takeovers are the points at which the copy can die that takes a run over.
var takeovers = []string{
	"recovery/state", "recovery/read", "recovery/journal", "recovery/plan", "recovery/close-key", "runstate/CrashInterval/answer",
	"runstate/BeginRun/answer", "tools/CloseKey/answer", "engine/journaled",
}

// cover counts what the seeds of a scenario led to, so that it cannot pass because nothing happened.
type cover struct {
	died       [len(steps)]atomic.Int64 // by step: the copy died there while it worked on the run
	moved      atomic.Int64             // another copy took the shard of the run
	finished   atomic.Int64
	parked     atomic.Int64 // nobody knew what became of a change
	settled    atomic.Int64 // the state write that the dead copy left out was made
	twice      atomic.Int64 // the copy that took the run over died too
	lateCall   atomic.Int64 // a call of the old holder came after its key was closed
	lateEntry  atomic.Int64 // an entry of the old holder does not count
	atEntry    atomic.Int64 // a stretch ended with the last entry
	atRenewal  atomic.Int64 // a stretch ended with the last renewal
	handedOver atomic.Int64 // a stretch ended with the release of the shard
}

func (c *cover) String() string {
	var died []int64
	for i := range c.died {
		died = append(died, c.died[i].Load())
	}
	return fmt.Sprintf("died by step %v, moved %d, finished %d, parked %d, settled %d, twice %d, late calls %d, late entries %d, "+
		"stretches ended at an entry %d, at a renewal %d, at a release %d", died, c.moved.Load(), c.finished.Load(), c.parked.Load(), c.settled.Load(),
		c.twice.Load(), c.lateCall.Load(), c.lateEntry.Load(), c.atEntry.Load(), c.atRenewal.Load(), c.handedOver.Load())
}

// work places the job of the scenarios: every kind of call, and changes in two turns.
func (r *rig) work() *job {
	return r.place(core.PriorityOrdered, r.answer("set>a", "look>1", "put>b"), r.answer("pay>c", "set>d"), r.answer("look>2", "look>3"))
}

func workshop() []fake.Tool {
	return []fake.Tool{sets(400 * time.Millisecond), looks(200 * time.Millisecond), puts(300 * time.Millisecond), pays(1500 * time.Millisecond)}
}

// silence makes the payment give no answer in a quarter of the seeds: it was made, or it was lost on its way.
func (r *rig) silence() {
	if how := fake.Silence(r.w.Rand().IntN(8)); how == fake.SilentChanged || how == fake.SilentUnchanged {
		r.host.Owner.Silence("pay", how)
	}
}

// done checks the job of the scenarios when the time is over. It has done everything once, or a person is asked about the
// payment, because nobody knows whether it was made (FG33).
func (c *cover) done(r *rig, j *job) error {
	if err := r.sound(); err != nil {
		return err
	}
	c.count(r, j)
	if len(j.runs) != 1 {
		return fmt.Errorf("the order had %d attempts", len(j.runs))
	}
	if j.parked(core.ParkChangeUnknown) == nil {
		c.parked.Add(1)
		for _, row := range j.changes() {
			if row.State == core.ChangeUnknown && row.Tool == "pay" {
				return nil
			}
		}
		return fmt.Errorf("a person is asked, and every change is known: %+v", j.changes())
	}
	if err := j.ended(core.OutcomeFinished, core.OrderDone); err != nil {
		return err
	}
	c.finished.Add(1)
	if made := r.made(); len(made) != 4 { // sound says that none of them was made twice
		return fmt.Errorf("the changes are %v", made)
	}
	return nil
}

func (c *cover) count(r *rig, j *job) {
	add := func(n *atomic.Int64, yes bool) {
		if yes {
			n.Add(1)
		}
	}
	settled := uint64(0)
	for _, m := range r.copies {
		settled += m.rec.Stats().Settled
	}
	row, entries := j.row(), must(j.entries(j.run()))
	add(&c.settled, settled > 0)
	add(&c.lateCall, r.late > 0)
	add(&c.lateEntry, len(j.stored(j.run())) > len(entries))
	list := r.db.Intervals(row.Org, row.ID)
	for i, iv := range list {
		if iv.Cause != core.IntervalCrash || !iv.EndedAt.After(iv.StartedAt) {
			continue
		}
		at := slices.IndexFunc(r.grants[row.RunShard], func(g taken) bool { return g.TakenAt.After(iv.EndedAt) && !g.TakenAt.After(list[i+1].StartedAt) })
		if at < 0 {
			continue
		}
		g := r.grants[row.RunShard][at]
		add(&c.handedOver, !g.Takeover())
		add(&c.atRenewal, g.Takeover() && g.previous != nil && iv.EndedAt.Equal(g.previous.RenewedAt))
		add(&c.atEntry, g.Takeover() && g.previous != nil && iv.EndedAt.After(g.previous.RenewedAt))
	}
}

// A copy dies at any point of any step of a turn, and in a third of the seeds the copy that takes over dies too. No change is
// made twice, and what cannot be repeated is known or a person is asked (FG30, FG33, FG59, GT9). The time in which nobody
// ran the job counts for nobody (FG42).
func TestKillAtEveryStep(t *testing.T) {
	const until = 70 * time.Second
	var c cover
	seeds := many(2000)
	explore(t, "recovery-kill", seeds, until, func(w *kernel.World) {
		plan := w.Rand()
		r := newRig(w, workshop()...)
		r.silence()
		var j *job
		begins := time.Duration(plan.IntN(3000)) * time.Millisecond // so the renewals of the lease fall anywhere in the run
		r.at(begins, func() { j = r.work() })
		step := plan.IntN(len(steps))
		points := steps[step]
		w.OnPoint("a", points[plan.IntN(len(points))], kernel.KillHere().OnlyNth(1+plan.IntN(visits[step])))
		if step == 5 { // there is no point in the middle of a call
			r.at(begins+time.Duration(plan.IntN(4000))*time.Millisecond, func() { w.Kill("a") })
		}
		if plan.IntN(3) == 0 {
			w.OnPoint("b", takeovers[plan.IntN(len(takeovers))], kernel.KillHere().OnlyNth(1+plan.IntN(3)))
		}
		w.Skew("a", plan.IntN(20_001)-10_000)
		w.Skew("b", plan.IntN(20_001)-10_000)
		r.add("a", 1)
		r.when(r.dead("a"), time.Duration(plan.IntN(3000))*time.Millisecond, func() { r.add("b", 2) })
		r.when(r.dead("b"), time.Duration(plan.IntN(3000))*time.Millisecond, func() { r.add("c", 3) })
		r.ends(until, func() error {
			if w.Killed("a") {
				c.died[step].Add(1)
			}
			if w.Killed("b") {
				c.twice.Add(1)
			}
			return c.done(r, j)
		})
	})
	t.Log(&c)
	least := min(c.settled.Load(), c.parked.Load(), c.twice.Load(), c.atEntry.Load(), c.atRenewal.Load())
	for i := range c.died {
		least = min(least, c.died[i].Load())
	}
	if !raceEnabled && least < int64(seeds/100) {
		t.Errorf("the seeds do not reach enough: %s", &c)
	}
}

// A copy stands still in front of the change row, behind it, in front of the call or behind it, and wakes up long after
// another copy took its shards. It changes nothing then, and nothing that it writes counts (FG29, FG30, GT10).
func TestFreezeAroundChange(t *testing.T) {
	const until = 70 * time.Second
	for name, points := range map[string][]string{
		"before the row": {"toolcall/planned", "runstate/PlanChanges"},
		"after the row":  {"runstate/PlanChanges/answer", "toolcall/written", "engine/journal"},
		"at the call":    {"toolcall/start", "tools/Execute"},
		"after the call": {"tools/Execute/answer", "toolcall/ended", "runstate/SettleChange"},
	} {
		t.Run(name, func(t *testing.T) {
			var c cover
			seeds := many(2000)
			explore(t, "recovery-freeze", seeds, until, func(w *kernel.World) {
				plan := w.Rand()
				r := newRig(w, workshop()...)
				r.silence()
				var j *job
				begins := time.Duration(plan.IntN(3000)) * time.Millisecond
				r.at(begins, func() { j = r.work() })
				held := time.Duration(12_000+plan.IntN(20_000)) * time.Millisecond
				w.OnPoint("a", points[plan.IntN(len(points))], kernel.FreezeHere(held).OnlyNth(1+plan.IntN(2)))
				w.Skew("a", plan.IntN(20_001)-10_000)
				r.add("a", 1)
				r.at(begins+time.Duration(5000+plan.IntN(3000))*time.Millisecond, func() { r.add("b", 2) })
				r.ends(until, func() error {
					if len(r.grants[j.row().RunShard]) > 1 {
						c.moved.Add(1)
					}
					return c.done(r, j)
				})
			})
			t.Log(&c)
			if raceEnabled {
				return
			}
			if min(c.moved.Load(), c.finished.Load()) < int64(seeds/4) {
				t.Errorf("the seeds do not reach enough: %s", &c)
			}
			late := map[string]*atomic.Int64{"after the row": &c.lateEntry, "at the call": &c.lateCall}[name]
			if late != nil && late.Load() < int64(seeds/100) {
				t.Errorf("the old holder never comes too late: %s", &c)
			}
		})
	}
}
