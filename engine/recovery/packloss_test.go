package recovery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

// counted returns how many journals the life cycles of all copies counted as not whole, and what they said of the last one.
func counted(r *rig) (n uint64, last string) {
	for _, m := range r.copies {
		if s := m.life.Stats(); s.Unreadable > 0 {
			n, last = n+s.Unreadable, s.LastUnreadable
		}
	}
	return n, last
}

// countedOnce says that exactly one journal was counted, the one of the first attempt.
func countedOnce(r *rig, j *job) error {
	if n, last := counted(r); n != 1 || !strings.Contains(last, j.runs[0].String()) {
		return fmt.Errorf("%d journals are counted, the last one as %q", n, last)
	}
	return nil
}

// A restart notes a loss in the journal and moves the row of the run on. From then on only that mark says that confirmed
// entries are gone, and packing counts the run by it, also behind the close entry of the restart.
func TestPackingCountsTheLossThatARestartNoted(t *testing.T) {
	for name, cut := range map[string]func(r *rig){
		"the restart writes its end":           func(*rig) {},
		"the copy dies behind the open entry":  func(r *rig) { kills(r, journal.KindOpen, map[string]string{"b": "c"}) },
		"the copy dies behind the close entry": func(r *rig) { kills(r, journal.KindClose, map[string]string{"b": "c"}) },
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 20*time.Minute, []fake.Tool{looks(0), sets(0), approving()}, func(r *rig) func() error {
				j, _ := lostByPosition(r)
				cut(r)
				return func() error {
					if marks(j) == 0 {
						return errors.New("no open entry says that a part was lost")
					}
					return errors.Join(j.ended(core.OutcomeFinished, core.OrderDone), countedOnce(r, j))
				}
			})
		})
	}
}

// ahead shows the life cycle a row that names more than the journal holds, once on says so: what a loss behind the
// restart looks like.
type ahead struct {
	runstate.Store
	on *bool
}

func (a ahead) Run(ctx context.Context, org core.OrgID, id core.RunID) (runstate.RunRow, error) {
	row, err := a.Store.Run(ctx, org, id)
	if *a.on {
		row.LastEpoch += 100
	}
	return row, err
}

// A run that parked behind the restart and is stopped there has no close entry. It is counted once, also when the journal
// lost more since and so the row of the run tells of a loss too, and packing it again counts nothing more.
func TestPackingCountsAStoppedRestartOnce(t *testing.T) {
	for name, c := range map[string]struct {
		more bool   // the row tells of a loss too
		says string // what the count says of the run
	}{
		"only the mark says it":            {says: "restart"},
		"the mark and the row both say it": {more: true, says: "the row of the run names"},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 20*time.Minute, []fake.Tool{looks(0), sets(0), approving()}, func(r *rig) func() error {
				row := false
				r.lifeStates = func(s runstate.Store) runstate.Store { return ahead{s, &row} }
				j, lost := lostByPosition(r)
				away, stopped, again := true, false, false
				var wrong error
				r.refuses = func(by string, kind journal.Kind) bool { return away && by == "b" && kind == journal.KindClose }
				r.when(func() bool { return lost() && j.is(core.RunParked)() }, time.Minute, func() {
					away, stopped, row = false, true, c.more
					j.stop()
				})
				r.when(func() bool { n, _ := counted(r); return stopped && j.is(core.RunEnded)() && n > 0 }, time.Minute, func() {
					ref := journal.Ref{Org: j.rc.Org, Run: j.runs[0]}
					wrong = r.copies[1].life.Pack(context.Background(), ref)
					again = true
				})
				return func() error {
					if wrong != nil || !again {
						return fmt.Errorf("the run was packed again: %v, %v", again, wrong)
					}
					if first := j.rowOf(j.runs[0]); first.Outcome != core.OutcomeStopped || marks(j) != 1 {
						return fmt.Errorf("the outcome is %s, %d open entries carry the mark", first.Outcome, marks(j))
					}
					if err := countedOnce(r, j); err != nil {
						return err
					}
					if _, last := counted(r); !strings.Contains(last, c.says) {
						return fmt.Errorf("the count says %q", last)
					}
					return nil
				}
			})
		})
	}
}

// A takeover that finds nothing lost leaves no mark, and the run is packed as a whole one.
func TestPackingCountsNoWholeRun(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{looks(0), sets(0)}, func(r *rig) func() error {
		r.add("a", 1)
		j := r.place(core.PriorityOrdered, r.answer("set>item"), slow(r.answer("look>1"), 10*time.Second))
		j.repeats()
		r.when(func() bool { return len(r.asked) == 2 }, 2*time.Second, func() {
			r.w.Kill("a")
			r.add("b", 2)
		})
		return func() error {
			if n, last := counted(r); n != 0 {
				return fmt.Errorf("%d journals are counted, the last one as %q", n, last)
			}
			if r.copies[1].life.Stats().Packed != 1 {
				return errors.New("the run was not packed")
			}
			return j.ended(core.OutcomeFinished, core.OrderDone)
		}
	})
}
