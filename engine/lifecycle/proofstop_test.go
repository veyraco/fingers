package lifecycle

import (
	"context"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// stopping is a check that stores a stop signal of the run and then answers that something is missing, as a host does whose
// check finds what no work of the agent can cure. Nothing wakes the engine and the row of the run does not count the
// signal, so only a read of the list can bring the stop in time.
type stopping struct{ r *rig }

func (s stopping) Check(ctx context.Context, rc port.RunContext, _ port.DoneRule) (port.ProofResult, error) {
	err := s.r.kept.Put(ctx, journal.Ref{Org: rc.Org, Run: rc.Run}, journal.Signal{ID: [16]byte{7}, Kind: journal.SignalStop})
	return missing("delivered after the agreed time"), err
}

// A stop that the host stores with a proof that is missing is heard before the run goes back to the model: the run ends as
// stopped, nobody asks the model again, the notice about the proof is written nowhere, and no return is counted (FG12,
// FG54).
func TestStopStoredByTheCheck(t *testing.T) {
	play(t, 3, time.Minute, nil, func(r *rig) func() {
		r.proof = stopping{r}
		r.add("a", 1)
		j := r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says(allDone), r.says(allDone), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeStopped, core.OrderNotFinished, "open answer steer close")
			if n := len(r.script.Requests()); n != 1 {
				t.Errorf("%d requests, want 1", n)
			}
			if n, err := returns(j.entries()); n != 0 || err != nil {
				t.Errorf("%d returns are counted, and %v", n, err)
			}
		}
	})
}
