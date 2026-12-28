package engine

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

// spied keeps what every end hands over.
type spied struct {
	runstate.Store
	ends *[]runstate.EndInput
}

func (s spied) EndRun(ctx context.Context, f core.Fence, in runstate.EndInput) (runstate.EndResult, error) {
	*s.ends = append(*s.ends, in)
	return s.Store.EndRun(ctx, f, in)
}

// Without a life cycle too, the end that a limit makes names the limit, in the close entry and to the store.
func TestPlainEndNamesTheLimit(t *testing.T) {
	play(t, 2, 2*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		var ends []runstate.EndInput
		r.config.Turns = 3
		r.add("a", 1, Hooks{Lifecycle: plainLifecycle{func(run Run) runstate.Store { return spied{run.(*actor).state, &ends} }}})
		j := r.place(nil)
		for i := range 5 {
			check(r.script.Add(r.says("look>" + strconv.Itoa(i))))
		}
		return func() {
			j.ended(core.OutcomeLimit)
			if len(ends) != 1 || ends[0].Limit != runstate.LimitKindTurns {
				t.Fatalf("the ends are %+v", ends)
			}
			entries := j.entries()
			body, err := journal.DecodeBody(journal.KindClose, entries[len(entries)-1].Body)
			check(err)
			if closed := body.(*journalv1.Close); closed.GetLimit() != uint32(LimitTurns) {
				t.Errorf("the close entry names the limit %d", closed.GetLimit())
			}
		}
	})
}
