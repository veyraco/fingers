package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// listing counts the reads of the signals, and lets each one fail when broken is set.
type listing struct {
	journal.Signals
	reads  *int
	broken error
}

func (s listing) List(ctx context.Context, ref journal.Ref) ([]journal.Signal, error) {
	*s.reads++
	if s.broken != nil {
		return nil, s.broken
	}
	return s.Signals.List(ctx, ref)
}

// The signals are read once after each proof that is missing, and not after a proof that holds. A read that fails is no
// way for a run to fail: the run goes back to the model, and a stop comes on the ways that bring every stop (FG54).
func TestSignalsReadAfterAMissingProof(t *testing.T) {
	missing := port.ProofResult{State: port.ProofMissing, Points: []string{"the total"}}
	proved := port.ProofResult{State: port.ProofProved, Evidence: port.Evidence{Kind: core.ProofOutsideEvent, ID: "reply"}}
	for name, broken := range map[string]error{"read": nil, "not read": errors.New("the signals are away")} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, time.Minute, nil, func(r *rig) func() {
				m := r.add("a", 1, Hooks{})
				reads := 0
				m.e.d.Signals = listing{m.e.d.Signals, &reads, broken}
				j := r.place(nil)
				check(r.host.Proofs.Set("done", missing, missing, proved))
				check(r.script.Add(r.says("done"), r.says("done"), r.says("done")))
				return func() {
					j.ended(core.OutcomeFinished)
					if n := len(r.script.Requests()); n != 3 || reads != 2 {
						t.Errorf("%d requests and %d reads of the signals, want 3 and 2", n, reads)
					}
				}
			})
		})
	}
}
