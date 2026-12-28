package recovery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

// held is the time for which the run had its place, over all closed intervals.
func (j *job) held() (all time.Duration) {
	for _, iv := range j.r.db.Intervals(j.rc.Org, j.run()) {
		all += iv.Held()
	}
	return all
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
				// Its step takes longer than the 30 s that the line once waited at most.
				beside := r.place(core.PriorityPersonWaiting, slow(r.answer("look>2"), 45*time.Second))
				r.at(3*time.Second, func() {
					r.w.Kill("a")
					r.relieves()
				})
				return func() error {
					// The run waited for its turn while the other one's step ran: that time is nobody's.
					if held := guilty.held(); held >= 30*time.Second {
						return fmt.Errorf("the run that waited held its place for %s", held)
					}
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
					m.e.Wake(guilty.rc.Org, guilty.run(), core.ShardOf(guilty.run(), shards), engine.WakeResume)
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

// Two runs that a person let go on are begun by the engine itself, through the line of recovery: the second one asks no
// model before the first one got further, or aloneFor has passed.
func TestPlacedRunsAreBegunOneAtATime(t *testing.T) {
	play(t, 3, time.Hour, []fake.Tool{looks(0)}, func(r *rig) func() error {
		var runs []*job
		answered := false
		// Both runs kill every copy that reads them, until both are parked for it.
		r.onRead = func(by string, run core.RunID) {
			theirs := slices.ContainsFunc(runs, func(j *job) bool { return j.run() == run })
			if !answered && theirs && by != "a" && !r.w.Killed(by) {
				r.w.Kill(by)
			}
		}
		r.add("a", 1)
		for range 2 {
			runs = append(runs, r.place(core.PriorityBackground, slow(r.answer("look>1"), time.Hour)))
		}
		r.at(3*time.Second, func() {
			r.w.Kill("a")
			r.relieves()
		})
		const thinks = 20 * time.Second // less than aloneFor, so only getting further can open the gate earlier
		var asked []time.Duration
		var tries []int16
		var since time.Time
		both := func() bool { return runs[0].is(core.RunParked)() && runs[1].is(core.RunParked)() }
		r.when(both, time.Minute, func() {
			answered, since = true, r.db.Now()
			rt := r.w.Runtime("test")
			r.onAsk = func(string, core.RunID) { asked = append(asked, rt.Steady()) }
			for _, j := range runs {
				j.says = []fake.Answer{slow(r.answer(allDone), thinks)}
				check(r.db.GoOn(j.rc.Org, j.run(), j.rc.Handle))
				tries = append(tries, j.row().Tries)
			}
			for _, j := range runs {
				for _, m := range r.copies {
					if !r.w.Killed(m.name) {
						m.e.Wake(j.rc.Org, j.run(), core.ShardOf(j.run(), shards), engine.WakeResume)
					}
				}
			}
		})
		return func() error {
			if want := []int16{runstate.GoOnTries, runstate.GoOnTries}; !slices.Equal(tries, want) || len(asked) != 2 {
				return fmt.Errorf("the runs had %d tries and asked the model %d times after the answers", tries, len(asked))
			}
			if gap := asked[1] - asked[0]; gap < thinks {
				return fmt.Errorf("the second run asked the model %s after the first one, which got further after %s", gap, thinks)
			}
			// A placed run pays nothing for its wait: the second one held its place for its own step alone.
			for _, j := range runs {
				var held time.Duration
				for _, iv := range r.db.Intervals(j.rc.Org, j.run()) {
					if !iv.StartedAt.Before(since) {
						held += iv.Held()
					}
				}
				if held > thinks+10*time.Second {
					return fmt.Errorf("a run held its place for %s after the answer, with a step of %s", held, thinks)
				}
			}
			return errors.Join(runs[0].ended(core.OutcomeFinished, core.OrderDone),
				runs[1].ended(core.OutcomeFinished, core.OrderDone), r.sound())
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
		// The sweep does not read the journal of a run that ended at the limit, and no host here gives history days.
		var swept error
		looked := false
		r.when(guilty.is(core.RunEnded), time.Minute, func() {
			m := r.copies[len(r.copies)-1]
			may, err := m.life.Ready(context.Background(), guilty.ref())
			if s := m.life.Stats(); may || err != nil || s.NotRead != 1 {
				swept = fmt.Errorf("the journal may go: %v (%v), and %d are counted as not read", may, err, s.NotRead)
			}
			looked = true
		})
		return func() error {
			if !looked {
				return errors.New("the sweep was not made")
			}
			if *deaths != int(runstate.MaxTries) || read != 0 {
				return fmt.Errorf("%d copies died, and the journal was read %d times after the park", *deaths, read)
			}
			return errors.Join(waiting, swept, guilty.ended(core.OutcomeStopped, core.OrderNotFinished), guilty.rows("unknown"))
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

// late is a run store of recovery whose list of runs reaches the recovery after something happened.
type late struct {
	runstate.Store
	listed func(rows []runstate.RunRow)
}

// RunsOfShard implements runstate.Store.
func (s late) RunsOfShard(ctx context.Context, f core.Fence, after runstate.RunCursor, limit int) ([]runstate.RunRow, error) {
	rows, err := s.Store.RunsOfShard(ctx, f, after, limit)
	if err == nil {
		s.listed(rows)
	}
	return rows, err
}

// deaf is a run store of an engine that cannot list its runs while off says so.
type deaf struct {
	runstate.Store
	off *bool
}

// RunsOfShard implements runstate.Store.
func (s deaf) RunsOfShard(ctx context.Context, f core.Fence, after runstate.RunCursor, limit int) ([]runstate.RunRow, error) {
	if *s.off {
		return nil, errAway
	}
	return s.Store.RunsOfShard(ctx, f, after, limit)
}

// Recovery can be asked again for a shard whose placed runs were let go already. It lists a placed run that was taken over
// twice, and the run is begun before recovery comes to it: the run that goes on keeps its open interval.
func TestASecondAdoptLeavesABegunRunItsInterval(t *testing.T) {
	play(t, 3, 40*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
		var j *job
		answered, off, armed, done := false, false, false, false
		r.onRead = func(by string, run core.RunID) {
			if !answered && j != nil && run == j.run() && by != "a" && !r.w.Killed(by) {
				r.w.Kill(by)
			}
		}
		var wake func()
		r.recStates = func(rt core.Runtime, s runstate.Store) runstate.Store {
			return late{s, func(rows []runstate.RunRow) {
				placed := func(row runstate.RunRow) bool { return row.ID == j.run() && row.State == core.RunPlaced }
				if !armed || !slices.ContainsFunc(rows, placed) {
					return
				}
				armed, off = false, false
				wake()
				for !j.is(core.RunRunning)() {
					rt.Sleep(100 * time.Millisecond)
				}
				off = true
			}}
		}
		r.engStates = func(_ core.Runtime, s runstate.Store) runstate.Store { return deaf{s, &off} }
		r.add("a", 1)
		j = r.place(core.PriorityBackground, slow(r.answer("look>1"), time.Hour))
		r.at(3*time.Second, func() {
			r.w.Kill("a")
			r.relieves()
		})
		var wrong error
		r.when(j.is(core.RunParked), time.Minute, func() {
			m := r.copies[len(r.copies)-1]
			list := r.grants[core.ShardOf(j.run(), shards)]
			g := list[len(list)-1]
			wake = func() { m.e.Wake(j.rc.Org, j.run(), core.ShardOf(j.run(), shards), engine.WakeResume) }
			answered, off, armed = true, true, true
			j.says = []fake.Answer{slow(r.answer(allDone), time.Minute)}
			check(r.db.GoOn(j.rc.Org, j.run(), j.rc.Handle))
			m.rt.Go("second adopt", func() {
				_ = m.rec.Adopt(context.Background(), m.e, g.ShardGrant, g.previous) // the list that follows fails
				held := r.db.Intervals(j.rc.Org, j.run())
				switch {
				case armed:
					wrong = errors.New("the run was not listed as placed")
				case !j.is(core.RunRunning)() || !held[len(held)-1].Open():
					wrong = fmt.Errorf("the run is %s with the intervals %+v; want it running with an open one", j.row().State, held)
				}
				off, done = false, true
			})
		})
		return func() error {
			if !done {
				return errors.New("recovery was not asked again")
			}
			return errors.Join(wrong, j.ended(core.OutcomeFinished, core.OrderDone), r.sound())
		}
	})
}

// A run that waits about a minute in the line while two copies die pays for none of it: its open interval was closed when
// it began to wait.
func TestAWaitThroughTwoDeathsIsNobodys(t *testing.T) {
	play(t, 3, time.Hour, []fake.Tool{looks(0)}, func(r *rig) func() error {
		r.add("a", 1)
		step := func() fake.Answer { return slow(r.answer("look>1"), 20*time.Minute) }
		one := r.place(core.PriorityPersonWaiting, step())
		two := r.place(core.PriorityPersonWaiting, step())
		waits := r.place(core.PriorityBackground, step())
		r.at(3*time.Second, func() {
			r.w.Kill("a")
			r.relieves()
		})
		var from, to time.Time
		var waited int16
		kill := func() { r.w.Kill(r.copies[len(r.copies)-1].name) }
		// b and c count all three together, so they stand at two. d takes up one of the two urgent runs and dies. e takes up
		// the other one, which has fewer takeovers, and dies. The third run waits under d and under e.
		r.when(func() bool { return waits.row().Tries >= 1 }, 20*time.Second, kill)
		r.when(func() bool { return waits.row().Tries >= 2 }, 20*time.Second, func() {
			from = r.db.Now()
			kill()
		})
		r.when(func() bool { return one.row().Tries+two.row().Tries >= 5 }, 30*time.Second, kill)
		r.when(func() bool { return one.row().Tries+two.row().Tries >= 6 }, 30*time.Second, func() {
			to, waited = r.db.Now(), waits.row().Tries
			kill()
		})
		return func() error {
			if waited != 2 || to.Sub(from) < time.Minute {
				return fmt.Errorf("the run that should wait stood at %d tries, and the two copies lived %s", waited, to.Sub(from))
			}
			var held time.Duration
			for _, iv := range r.db.Intervals(waits.rc.Org, waits.run()) {
				begin, end := iv.StartedAt, iv.EndedAt
				if iv.Open() {
					end = r.db.Now()
				}
				if begin.Before(from) {
					begin = from
				}
				if end.After(to) {
					end = to
				}
				held += max(end.Sub(begin), 0)
			}
			if held != 0 {
				return fmt.Errorf("the run that waited held its place for %s of its wait", held)
			}
			return r.sound()
		}
	})
}
