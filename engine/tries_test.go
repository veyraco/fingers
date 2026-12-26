package engine

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// tallied counts a takeover of every run before it is recovered, as engine/recovery does.
type tallied struct{ r *rig }

// Adopt implements Recovery.
func (h tallied) Adopt(ctx context.Context, e *Engine, g runstate.ShardGrant, previous *runstate.Lease) error {
	rows, err := e.LeftOver(ctx, g.Shard)
	if err != nil {
		return err
	}
	s := e.shard(g.Shard)
	if s == nil {
		return ErrLost
	}
	for _, row := range rows {
		if _, _, err := e.d.State.CountTry(ctx, e.fence(s), row.Org, row.ID); err != nil {
			return err
		}
		h.r.note("counted")
	}
	return recovering{}.Adopt(ctx, e, g, previous)
}

func (s loggedRows) ClearTries(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID) error {
	s.r.note("further")
	return s.Store.ClearTries(ctx, f, org, run)
}

// An answer to a question of a script that was there before is replayed, and does not count as getting further. The first
// answer that was not there does.
func TestReplayedAnswerIsNotGettingFurther(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{scripted(), sets(3 * time.Second)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("set", "a")))
			if !r.w.Killed("a") {
				r.w.Kill("a") // the answer to the first question is kept, and the second one was not asked yet
			}
			return one + printed(ask(question("set", "b"))), ""
		}
		check(r.script.Add(r.runs([]string{"set"}, "try"), r.says("Done.")))
		r.when("answer set", time.Minute, func() { r.add("b", 2, Hooks{Recovery: tallied{r}}) })
		return func() {
			j.ended(core.OutcomeFinished)
			from := slices.Index(r.log, "counted")
			if from < 0 {
				t.Fatalf("nothing was counted: %v", r.log)
			}
			after := r.log[from:]
			call, further := slices.Index(after, "call set"), slices.Index(after, "further")
			if call < 0 || further < call {
				t.Errorf("the run got further before its first new answer: %v", after)
			}
			if n := j.row().Tries; n != 0 {
				t.Errorf("the run has %d tries", n)
			}
		}
	})
}
