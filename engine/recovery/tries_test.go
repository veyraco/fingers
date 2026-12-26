package recovery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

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

// kills makes the run of j take down every copy but the first that reads its journal ("read"), or that asks its model
// ("ask"), and counts the copies that died of it.
func (r *rig) kills(j **job, where string) *int {
	deaths := new(int)
	die := func(by string, run core.RunID) {
		if *j != nil && by != "a" && run == (*j).run() && !r.w.Killed(by) {
			*deaths++
			r.w.Kill(by)
		}
	}
	if where == "read" {
		r.onRead = die
	} else {
		r.onAsk = die
	}
	return deaths
}

// noProgress is the number of runs that the copies parked for having been taken over too often.
func (r *rig) noProgress() (n uint64) {
	for _, m := range r.copies {
		n += m.rec.Stats().NoProgress
	}
	return n
}

// spent returns an error unless the run of j parked for its takeovers after that many copies died of it, with the number at
// the limit and the change that was on its way left as it was.
func (r *rig) spent(j *job, deaths, want int) error {
	if err := j.parked(core.ParkNoProgress); err != nil {
		return err
	}
	if tries := j.row().Tries; deaths != want || tries != runstate.MaxTries || r.noProgress() == 0 {
		return fmt.Errorf("%d copies died, the run has %d tries and %d parks are counted; want %d deaths and %d tries",
			deaths, tries, r.noProgress(), want, runstate.MaxTries)
	}
	return nil
}

// A run that kills every copy that takes it up parks after five takeovers, whether the copy dies while it reads the journal
// or only after it, before the run got further. The run beside it does not pay for it: it goes on and ends.
func TestRunThatKillsItsCopyParks(t *testing.T) {
	for name, where := range map[string]string{"while its journal is read": "read", "after its journal was read": "ask"} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 20*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
				var guilty *job
				deaths := r.kills(&guilty, where)
				r.add("a", 1)
				guilty = r.place(core.PriorityBackground, slow(r.answer("look>1"), time.Hour))
				beside := r.place(core.PriorityPersonWaiting, slow(r.answer("look>2"), 10*time.Second))
				r.at(3*time.Second, func() {
					r.w.Kill("a")
					r.relieves()
				})
				return func() error {
					return errors.Join(r.spent(guilty, *deaths, int(runstate.MaxTries)),
						beside.ended(core.OutcomeFinished, core.OrderDone), r.sound())
				}
			})
		})
	}
}

// The answer "go on" of a person gives the run three more counted tries: the engine takes it up once as every run that goes
// on, and three copies take it over, each alone. A second answer is refused, and so is a resume without an answer.
func TestGoOnAfterNoProgress(t *testing.T) {
	play(t, 3, 40*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
		var guilty *job
		deaths := r.kills(&guilty, "ask")
		r.add("a", 1)
		guilty = r.place(core.PriorityBackground, slow(r.answer("look>1"), time.Hour))
		beside := r.place(core.PriorityPersonWaiting, slow(r.answer("look>2"), 10*time.Second))
		r.at(3*time.Second, func() {
			r.w.Kill("a")
			r.relieves()
		})
		before := 0
		var answers error
		r.when(guilty.is(core.RunParked), time.Second, func() {
			before = *deaths
			if err := r.db.ResumeRun(guilty.rc.Org, guilty.run(), guilty.rc.Handle); !errors.Is(err, runstate.ErrState) {
				answers = fmt.Errorf("a resume without an answer gives %v", err)
			}
			check(r.db.GoOn(guilty.rc.Org, guilty.run(), guilty.rc.Handle))
			if err := r.db.GoOn(guilty.rc.Org, guilty.run(), guilty.rc.Handle); !errors.Is(err, runstate.ErrState) {
				answers = errors.Join(answers, fmt.Errorf("a second answer gives %v", err))
			}
			for _, m := range r.copies {
				if !r.w.Killed(m.name) {
					m.e.Wake(guilty.rc.Org, guilty.run(), engine.WakeResume)
				}
			}
		})
		return func() error {
			more := int(runstate.MaxTries-runstate.GoOnTries) + 1
			return errors.Join(answers, r.spent(guilty, *deaths-before, more),
				beside.ended(core.OutcomeFinished, core.OrderDone), r.sound())
		}
	})
}

// The stop of a person ends a run that parked for its takeovers without its journal being read, and its open change ends as
// unknown. Another signal waits for the answer, and does not have the journal read either.
func TestStopAfterNoProgress(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{sets(time.Hour)}, func(r *rig) func() error {
		var guilty *job
		deaths := r.kills(&guilty, "read")
		parked, read := false, 0
		r.reads = func(ref journal.Ref) {
			if parked && ref.Run == guilty.run() {
				read++
			}
		}
		r.add("a", 1)
		guilty = r.place(core.PriorityOrdered, r.answer("set>item"))
		r.at(3*time.Second, func() {
			r.w.Kill("a")
			r.relieves()
		})
		send := func(kind uint8, id byte) {
			check(r.kept.Put(context.Background(), guilty.ref(), journal.Signal{ID: [16]byte{id}, Kind: kind}))
			must(r.db.NoteSignal(guilty.rc.Org, guilty.run()))
		}
		var waiting error
		r.when(guilty.is(core.RunParked), time.Second, func() {
			parked = true
			send(journal.SignalSteer, 1)
			rt := r.w.Runtime("test")
			rt.Sleep(time.Minute)
			waiting = guilty.parked(core.ParkNoProgress)
			send(journal.SignalStop, 2)
		})
		return func() error {
			if *deaths != int(runstate.MaxTries) || read != 0 {
				return fmt.Errorf("%d copies died, and the journal was read %d times after the park", *deaths, read)
			}
			return errors.Join(waiting, guilty.ended(core.OutcomeStopped, core.OrderNotFinished), guilty.rows("unknown"))
		}
	})
}

// A copy that gives its shards away counts nothing for the runs it hands over.
func TestHandOverIsNoTry(t *testing.T) {
	play(t, 5, 10*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
		r.add("a", 1)
		// The first turn still runs when the wait of the hand-over is over, so no turn begins after it on the copy that leaves.
		j := r.place(core.PriorityOrdered, slow(r.answer("look>1"), 20*time.Second), slow(r.answer("look>2"), time.Hour))
		r.at(2*time.Second, func() {
			r.add("b", 2)
			r.copies[0].drain(func() {})
		})
		return func() error {
			if row, s := j.row(), r.copies[1].rec.Stats(); s.TakenOver != 1 || row.Tries != 0 {
				return fmt.Errorf("%d runs were handed over, and the run has %d tries", s.TakenOver, row.Tries)
			}
			return r.sound()
		}
	})
}

// The time that a run waits for its turn on a copy that dies before it takes the run up is held by nobody: the next holder
// ends the interval with the last entry of the run, not with the last sign of the copy that never had it (FG42).
func TestWaitingRunIsNotHeldByACopyThatNeverTookItUp(t *testing.T) {
	const runs, dies = 6, 3 * time.Second
	play(t, 5, 3*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
		r.config = Config{AsksPerSecond: 1}
		r.add("a", 1)
		for range runs {
			r.place(core.PriorityOrdered, r.answer("look>1"), slow(r.answer("look>2"), 20*time.Second))
		}
		r.at(dies, func() {
			r.w.Kill("a")
			r.add("b", 2)
		})
		r.when(func() bool { return len(r.after(dies)) > 0 }, 1500*time.Millisecond, func() {
			r.w.Kill("b")
			r.add("c", 3)
		})
		return func() error {
			for i, j := range r.jobs {
				if first := r.db.Intervals(r.org, j.run())[0]; first.EndedAt.Sub(began) > dies {
					return fmt.Errorf("job %d was held by the first copy until %v", i+1, first.EndedAt.Sub(began))
				}
				if err := j.ended(core.OutcomeFinished, core.OrderDone); err != nil {
					return err
				}
			}
			return r.sound()
		}
	})
}
