package port

import (
	"context"
	"time"

	"github.com/veyraco/fingers/core"
)

// ProofChecker runs the definition of done of a job: named code with the job's
// parameters, never the model's own statement (FG12, FG13).
type ProofChecker interface {
	// Check returns Proved{Evidence} | Missing{Points} | Later{Kind}.
	Check(ctx context.Context, rc RunContext, rule DoneRule) (ProofResult, error)
}

// DoneRule is the definition of done an order fixed when it was placed (FG10, FG12).
type DoneRule struct {
	Name       string         // the named check of the job definition
	Parameters []byte         // the job's parameters, as JSON
	Kind       core.ProofKind // the kind of proof the order needs (FG13)
}

// ProofState is the verdict of a proof check (FG12).
type ProofState uint8

// The verdicts of a proof check.
const (
	// ProofProved means the job is done; the result carries the evidence.
	ProofProved ProofState = 1
	// ProofMissing means points are missing; they go back to the model a limited number
	// of times (FG12).
	ProofMissing ProofState = 2
	// ProofLater means the proof comes later: an outside event or a person's acceptance (FG14).
	ProofLater ProofState = 3
)

// ProofResult is the answer of a proof check: Proved{Evidence} | Missing{Points} |
// Later{Kind} (FG12, FG13).
type ProofResult struct {
	State    ProofState
	Evidence Evidence       // set when State is ProofProved
	Points   []string       // set when State is ProofMissing: what is missing, in words for the model
	Later    core.ProofKind // set when State is ProofLater: the proof the order now waits for
	// Deadline is set when State is ProofLater: when the wait ends (FG14). Zero means, for an outside event, the
	// deadline of the order. For a draft it means the end of the run plus the AcceptWithinSeconds of the order; an order
	// without that number is never accepted silently.
	Deadline time.Time
}

// Evidence is the proof stored with a job order: its kind, id and digest (FG13, RC30).
type Evidence struct {
	Kind   core.ProofKind
	ID     string
	Digest [32]byte
}
