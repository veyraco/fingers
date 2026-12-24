package lifecycle

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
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
// FG54). This holds for the loop of the engine and for a loop outside it.
func TestStopStoredByTheCheck(t *testing.T) {
	for name, c := range map[string]struct {
		loop     core.LoopKind
		requests int // of the model of the engine
		kinds    string
	}{
		"the loop of the engine": {core.LoopEngine, 1, "open answer steer close"},
		"a loop outside":         {core.LoopSDK, 0, "open steer close"},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, time.Minute, nil, func(r *rig) func() {
				starts := 0
				r.proof = stopping{r}
				r.sdk = func(_ *Lifecycle, run engine.Run) (engine.Verdict, error) {
					x := run.(engine.ExternalRun)
					for range maxReturns + 1 {
						if verdict, err := x.Finish(context.Background()); err != nil || verdict != engine.Continue {
							return verdict, err
						}
						if _, err := x.NewStart(context.Background()); err != nil {
							return engine.Ended, err
						}
						starts++
					}
					return engine.Ended, errors.New("the run was sent back once too often")
				}
				r.add("a", 1)
				j := r.place(c.loop, nil)
				check(r.script.Add(r.says(allDone), r.says(allDone), r.says(allDone)))
				return func() {
					j.ended(core.OutcomeStopped, core.OrderNotFinished, c.kinds)
					if n := len(r.script.Requests()); n != c.requests || starts != 0 {
						t.Errorf("%d requests and %d starts, want %d and 0", n, starts, c.requests)
					}
					if n, err := returns(j.entries()); n != 0 || err != nil {
						t.Errorf("%d returns are counted, and %v", n, err)
					}
				}
			})
		})
	}
}
