package recovery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/runstate"
)

// spied keeps what the life cycle hands over at every end.
type spied struct {
	runstate.Store
	ends *[]runstate.EndInput
}

func (s spied) EndRun(ctx context.Context, f core.Fence, in runstate.EndInput) (runstate.EndResult, error) {
	*s.ends = append(*s.ends, in)
	return s.Store.EndRun(ctx, f, in)
}

// A journal whose confirmed entries are gone, although what is left reads well, gives no numbers: counted from what is
// left they would be too small. So it is for the end that recovery makes, after an error or a stop, and for the stop of a
// parked run.
func TestLostTailHasNoNumbers(t *testing.T) {
	price := tool("price", core.EffectRepeatableWithKey, core.ScopeInside, 0)
	price.AskPerson = true
	tail := func(n int) bool { return n > 1 }
	for name, c := range map[string]struct {
		parked, stop bool
		outcome      core.Outcome
	}{
		"an error":               {outcome: core.OutcomeFailed},
		"a stop":                 {stop: true, outcome: core.OutcomeStopped},
		"a stop of a parked run": {parked: true, stop: true, outcome: core.OutcomeStopped},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 8*time.Minute, []fake.Tool{looks(0), sets(0), price}, func(r *rig) func() error {
				var ends []runstate.EndInput
				r.lifeStates = func(s runstate.Store) runstate.Store { return spied{s, &ends} }
				r.add("a", 1)
				second := slow(r.answer("look>1"), 10*time.Second)
				if c.parked {
					second = r.answer("price>item2")
				}
				j := r.place(core.PriorityOrdered, r.answer("set>item"), second)
				j.again = []fake.Answer{r.answer("set>item"), r.answer(allDone)}
				j.repeats()
				if c.parked {
					r.when(j.is(core.RunParked), time.Second, func() {
						j.lose(tail)
						j.stop()
					})
				} else {
					r.when(func() bool { return len(r.asked) == 2 }, 2*time.Second, func() {
						r.w.Kill("a")
						j.lose(tail)
						if c.stop {
							j.stop()
						}
						r.add("b", 2)
					})
				}
				return func() error {
					for _, in := range ends {
						if in.Run != j.runs[0] {
							continue
						}
						if in.Outcome != c.outcome {
							return fmt.Errorf("the outcome is %s, want %s", in.Outcome, c.outcome)
						}
						if in.Totals != nil || in.ModelUse != nil || in.ToolUse != nil {
							return fmt.Errorf("the end hands over %+v, %+v and %+v", in.Totals, in.ModelUse, in.ToolUse)
						}
						return nil
					}
					return errors.New("the first attempt did not end")
				}
			})
		})
	}
}
