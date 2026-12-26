package lifecycle

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

// deadly is a journal whose reading kills the copy that reads it, as often as kills says; below zero it always does.
type deadly struct {
	journal.Store
	r            *rig
	kills, reads int
}

// Read implements journal.Store.
func (d *deadly) Read(ctx context.Context, ref journal.Ref, from journal.Pos, yield func(journal.Entry) error) error {
	d.reads++
	if d.kills != 0 {
		d.kills--
		m := d.r.copies[len(d.r.copies)-1] // the only copy that lives
		d.r.w.Kill(m.name)
		m.rt.Sleep(time.Second) // a dead copy gets no further than this
	}
	return d.Store.Read(ctx, ref, from, yield)
}

// relieves adds a new copy whenever the newest one is dead.
func (r *rig) relieves() {
	rt := r.w.Runtime("test")
	rt.Go("relief", func() {
		for n := byte(1); ; {
			rt.Sleep(time.Second)
			if r.w.Killed(r.copies[len(r.copies)-1].name) {
				r.add(fmt.Sprintf("r%d", n), 10+n)
				n++
			}
		}
	})
}

// A reading of the journal of a parked run is counted, and the count is taken back once the reading is survived: a hundred
// readings that are survived raise nothing, and they set no number to zero either, because they are no progress.
func TestASurvivedReadingIsNoTry(t *testing.T) {
	play(t, 3, 30*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		d := &deadly{Store: r.kept, r: r}
		r.written = d
		r.add("a", 1)
		j := r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says("setprice>a")))
		done := false
		r.when(j.is(core.RunParked), time.Minute, func() {
			rt := r.w.Runtime("test")
			r.relieves()
			d.kills, d.reads = 3, 0
			j.send(journal.SignalSteer, 1, "a")
			rt.Sleep(5 * time.Minute)
			if n := j.row().Tries; n != 3 || d.reads != 4 {
				t.Errorf("after three readings that killed and one that did not, the run has %d tries after %d readings", n, d.reads)
			}
			for id := byte(2); id < 102; id++ {
				j.send(journal.SignalSteer, id, "a")
				rt.Sleep(2 * time.Second)
			}
			done = true
		})
		return func() {
			if row := j.row(); !done || row.State != core.RunParked || row.Tries != 3 || d.reads < 104 {
				t.Errorf("the run is %s with %d tries after %d readings; want parked with 3 after at least 104", row.State, row.Tries, d.reads)
			}
		}
	})
}

// A journal that kills every copy that reads it is read five times by the visits of its parked run, and never again: not
// for another signal, not for a stop, not by the sweeper. It goes unread when the history days are over, and not before.
func TestAJournalThatKillsIsNotReadForEver(t *testing.T) {
	play(t, 3, 30*time.Hour, []fake.Tool{asks()}, func(r *rig) func() {
		d := &deadly{Store: r.kept, r: r}
		r.written, r.journal = d, d
		r.history = func(context.Context, core.OrgID) (int, error) { return 1, nil }
		r.add("a", 1)
		j := r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says("setprice>a")))
		done := false
		r.when(j.is(core.RunParked), time.Minute, func() {
			ctx, rt := context.Background(), r.w.Runtime("test")
			why := j.row().ParkReason
			r.relieves()
			d.kills, d.reads = -1, 0
			j.send(journal.SignalSteer, 1, "a")
			rt.Sleep(5 * time.Minute)
			j.send(journal.SignalSteer, 2, "b")
			rt.Sleep(time.Minute)
			if row := j.row(); d.reads != int(runstate.MaxTries) || row.State != core.RunParked || row.ParkReason != why || row.Tries != runstate.MaxTries {
				t.Errorf("the run is %s (%s) with %d tries after %d readings", row.State, row.ParkReason, row.Tries, d.reads)
			}
			j.send(journal.SignalStop, 3, "")
			rt.Sleep(time.Minute)
			j.ended(core.OutcomeStopped, core.OrderNotFinished, "open answer park")
			m := r.copies[len(r.copies)-1]
			r.sweeps = time.Hour
			for range 3 {
				if may := must(m.life.Ready(ctx, j.ref)); may {
					t.Error("the journal may go before the history days are over")
				}
			}
			if s := m.life.Stats(); s.NotRead != 1 || !j.listed() {
				t.Errorf("%d journals are counted as not read, and it is listed: %v", s.NotRead, j.listed())
			}
			rt.Sleep(25 * time.Hour)
			sweeper := journal.Sweeper{Store: r.kept, Clock: m.rt, Keep: time.Nanosecond, Ready: m.life.Ready}
			if n := must(sweeper.Sweep(ctx)); n != 1 || len(j.stored()) != 0 {
				t.Errorf("after the history days the sweeper dropped %d journals, %d entries are left", n, len(j.stored()))
			}
			done = true
		})
		return func() {
			if !done || d.reads != int(runstate.MaxTries) || j.record() != "" {
				t.Errorf("finished: %v; %d readings, the record is %q", done, d.reads, j.record())
			}
		}
	})
}
