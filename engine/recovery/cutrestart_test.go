package recovery

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

// A restart is the end of an attempt whose journal lost confirmed entries. It takes two entries, an open one and a close
// one, and it can be cut off between them. What is then the last entry is newer than the one that the row names, so the
// position says nothing of the loss any more. The tests of this file cut a restart off and ask that the loss is still seen.

// approving is a tool whose call waits for a person, so that the run parks and its row names an entry.
func approving() fake.Tool {
	price := tool("price", core.EffectRepeatableWithKey, core.ScopeInside, 0)
	price.AskPerson = true
	return price
}

// lostByPosition places a run that parks for a person and goes on, and then takes its copy "a" away together with the park
// entry and everything behind it. What is left is a chain that shows no loss by itself: only the row does, which names the
// park entry. The copy "b" takes the run over. lost reports when that has happened.
func lostByPosition(r *rig) (j *job, lost func() bool) {
	r.add("a", 1)
	j = r.place(core.PriorityOrdered, r.answer("set>item"), r.answer("price>item2"), slow(r.answer("look>1"), 10*time.Second))
	j.again = []fake.Answer{r.answer("set>item"), r.answer(allDone)}
	j.repeats()
	r.when(j.is(core.RunParked), time.Second, func() { j.approve(digest("price", "item2")) })
	gone := false
	r.when(func() bool { return len(r.asked) == 3 }, 2*time.Second, func() {
		r.w.Kill("a")
		j.lose(func(n int) bool { return n >= 5 })
		gone = true
		r.add("b", 2)
	})
	return j, func() bool { return gone }
}

// forLoss says that the first attempt ended because a part of its journal was lost: it failed, it handed over no numbers,
// and the next attempt finished the order.
func forLoss(r *rig, j *job, ends []runstate.EndInput) error {
	if err := errors.Join(r.sound(), j.ended(core.OutcomeFinished, core.OrderDone)); err != nil {
		return err
	}
	if first := j.rowOf(j.runs[0]); len(j.runs) != 2 || first.Outcome != core.OutcomeFailed {
		return fmt.Errorf("%d attempts, the first one %s", len(j.runs), first.Outcome)
	}
	if n := marks(j); n == 0 {
		return errors.New("no open entry of the first attempt says that a part was lost")
	}
	return noNumbers(j, ends)
}

// marks counts the open entries of the first attempt that carry the mark of a loss.
func marks(j *job) int {
	entries, err := j.entries(j.runs[0])
	check(err)
	n := 0
	for _, e := range entries {
		if e.Kind != journal.KindOpen {
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		check(err)
		if body.(*journalv1.Open).GetLostPart() {
			n++
		}
	}
	return n
}

func noNumbers(j *job, ends []runstate.EndInput) error {
	seen := false
	for _, in := range ends {
		if in.Run != j.runs[0] {
			continue
		}
		seen = true
		if in.Totals != nil || in.ModelUse != nil || in.ToolUse != nil {
			return fmt.Errorf("the end hands over %+v, %+v and %+v", in.Totals, in.ModelUse, in.ToolUse)
		}
	}
	if !seen {
		return errors.New("the first attempt did not end")
	}
	return nil
}

// kills lets the copy die when the journal has taken an entry of this kind from it, and starts the next one.
func kills(r *rig, kind journal.Kind, next map[string]string) {
	started := byte(2)
	r.appended = func(by string, got journal.Kind) {
		successor, ok := next[by]
		if !ok || got != kind {
			return
		}
		delete(next, by)
		started++
		id := started
		r.when(r.dead(by), 2*time.Second, func() { r.add(successor, id) })
		r.w.Kill(by) // last: a task that kills its own group does not return
	}
}

func TestCutRestartKeepsTheLoss(t *testing.T) {
	for name, cut := range map[string]func(r *rig){
		"the copy dies behind the open entry": func(r *rig) { kills(r, journal.KindOpen, map[string]string{"b": "c"}) },
		"twice in a row":                      func(r *rig) { kills(r, journal.KindOpen, map[string]string{"b": "c", "c": "d"}) },
		"the close entry is refused and the copy dies": func(r *rig) {
			dies := false
			r.refuses = func(by string, kind journal.Kind) bool {
				if by != "b" || kind != journal.KindClose {
					return false
				}
				if !dies {
					dies = true
					r.when(func() bool { return true }, 5*time.Second, func() {
						r.w.Kill("b")
						r.add("c", 3)
					})
				}
				return true
			}
		},
		"behind the close entry, which changes nothing": func(r *rig) { kills(r, journal.KindClose, map[string]string{"b": "c"}) },
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 20*time.Minute, []fake.Tool{looks(0), sets(0), approving()}, func(r *rig) func() error {
				var ends []runstate.EndInput
				r.lifeStates = func(s runstate.Store) runstate.Store { return spied{s, &ends} }
				j, _ := lostByPosition(r)
				cut(r)
				return func() error {
					if !r.w.Killed("b") {
						return errors.New("the restart was not cut off")
					}
					if made := r.made(); made["item"] != 1 || made["item2"] != 1 {
						return fmt.Errorf("the changes are %v", made)
					}
					return forLoss(r, j, ends)
				}
			})
		})
	}
}

// A journal with a gap is restarted too. The open entry of the restart begins a chain that reads well by itself.
func TestCutRestartOfAGapKeepsTheLoss(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
		var ends []runstate.EndInput
		r.lifeStates = func(s runstate.Store) runstate.Store { return spied{s, &ends} }
		r.add("a", 1)
		j := r.place(core.PriorityOrdered, r.answer("look>1"), slow(r.answer("look>2"), 10*time.Second))
		j.again = []fake.Answer{r.answer(allDone)}
		j.repeats()
		r.when(func() bool { return len(r.asked) == 2 }, 2*time.Second, func() {
			r.w.Kill("a")
			j.lose(func(n int) bool { return n == 2 })
			r.add("b", 2)
		})
		kills(r, journal.KindOpen, map[string]string{"b": "c"})
		return func() error {
			if !r.w.Killed("b") {
				return errors.New("the restart was not cut off")
			}
			return forLoss(r, j, ends)
		}
	})
}

// A restart whose close entry the journal does not take parks the run. Neither the answer "go on" nor a stop reads the open
// entry as the end of the loss: they come to the run without a takeover.
func TestCutRestartThatParked(t *testing.T) {
	for name, stop := range map[string]bool{"a person says go on": false, "a person stops it": true} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 20*time.Minute, []fake.Tool{looks(0), sets(0), approving()}, func(r *rig) func() error {
				var ends []runstate.EndInput
				r.lifeStates = func(s runstate.Store) runstate.Store { return spied{s, &ends} }
				j, lost := lostByPosition(r)
				away, parked := true, false
				r.refuses = func(by string, kind journal.Kind) bool { return away && by == "b" && kind == journal.KindClose }
				r.when(func() bool { return lost() && j.is(core.RunParked)() }, time.Minute, func() {
					away, parked = false, true
					if stop {
						j.stop()
					} else {
						j.resume()
					}
				})
				return func() error {
					if !parked {
						return errors.New("the run did not park")
					}
					if !stop {
						return forLoss(r, j, ends)
					}
					if first := j.rowOf(j.runs[0]); first.Outcome != core.OutcomeStopped {
						return fmt.Errorf("the outcome is %s", first.Outcome)
					}
					return noNumbers(j, ends)
				}
			})
		})
	}
}

// A takeover that finds nothing lost marks nothing, and being cut off behind its open entry makes no loss of it.
func TestCutTakeoverIsNoLoss(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{looks(0), sets(0)}, func(r *rig) func() error {
		r.add("a", 1)
		j := r.place(core.PriorityOrdered, r.answer("set>item"), slow(r.answer("look>1"), 10*time.Second))
		j.repeats()
		r.when(func() bool { return len(r.asked) == 2 }, 2*time.Second, func() {
			r.w.Kill("a")
			r.add("b", 2)
		})
		kills(r, journal.KindOpen, map[string]string{"b": "c"})
		return func() error {
			if !r.w.Killed("b") {
				return errors.New("the takeover was not cut off")
			}
			if len(j.runs) != 1 {
				return fmt.Errorf("%d attempts", len(j.runs))
			}
			if n := marks(j); n != 0 {
				return fmt.Errorf("%d open entries say that a part was lost", n)
			}
			return errors.Join(r.sound(), j.ended(core.OutcomeFinished, core.OrderDone))
		}
	})
}
