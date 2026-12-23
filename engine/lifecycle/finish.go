package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// maxReturns is how often one attempt goes back to the model because its proof failed (FG12).
const maxReturns = 2

// The words of the notice about a failed proof (FG12). They belong into conformance/texts, as engine/proof_missing.txt;
// docs/built/FX-25.md has the lines. The first text also marks the notice in the journal, where the returns are counted.
const (
	proofMissing     = "The job is not done yet: a check of its result found that something is missing. Finish it, then end your turn again. Missing:"
	unfinishedAnswer = "Your last answer did not come to its end."
)

// errFaultyCheck means that the answer of a proof check contradicts the order or itself. Nothing is done by it, and
// another attempt would get the same answer.
var errFaultyCheck = errors.New("lifecycle: the proof check gave an answer that cannot be used")

// Finish implements engine.Lifecycle: the proof step. The model says that it is done, and named code looks whether it is
// (FG12).
//
//   - Proved: the run ends, the order is done, and the evidence is stored, in one write.
//   - Missing: the model gets the points, at most maxReturns times in one attempt. The journal is what counts, so neither
//     a compaction nor a change of the copy begins the count again. After that the order ends as not finished: the job had
//     its tries, and another attempt would begin with the same rule.
//   - Later: the run ends and gives its place back, and the order waits for its proof without a clock (FG14).
func (l *Lifecycle) Finish(ctx context.Context, r engine.Run) (engine.Verdict, error) {
	f, rc := r.Fence(), r.Context()
	entries, err := l.read(ctx, r)
	switch {
	case isLost(err):
		return engine.Lost, err
	case errors.Is(err, journal.ErrChain) || errors.Is(err, journal.ErrBody):
		return engine.Ended, err
	case err != nil: // no entry can be written either, so the run waits for its journal
		return engine.Parked, l.Park(ctx, r, core.ParkJournalUnavailable, time.Time{}, "")
	}
	closed, _, _, err := fate(entries)
	if err != nil {
		return engine.Ended, err
	}
	if closed != nil {
		return l.endAgain(ctx, f, l.leave(ctx, r), closed, entries[len(entries)-1].Pos)
	}
	order, err := l.order(ctx, f, rc.Org, rc.Order)
	if err != nil {
		return after(err), err
	}
	proof, err := l.prove(ctx, r, order.ProofKind)
	if err != nil {
		return after(err), err
	}
	points := proof.Points
	switch {
	case proof.State == port.ProofProved:
		return l.close(ctx, r, ending{outcome: core.OutcomeFinished, state: core.OrderDone, evidence: proof.Evidence})
	case proof.State == port.ProofLater && !cutOff(r.LastStop()):
		return l.close(ctx, r, waits(order, proof.Deadline))
	case proof.State == port.ProofLater: // half an answer is not a delivery
		points = []string{unfinishedAnswer}
	}
	returned, err := returns(entries)
	if err != nil {
		return engine.Ended, err
	}
	if returned >= maxReturns {
		return l.close(ctx, r, ending{outcome: core.OutcomeLimit, state: core.OrderNotFinished})
	}
	return engine.Continue, r.Inject(dialect.Block{Kind: dialect.BlockNotice, Text: []byte(proofMissing + "\n- " + strings.Join(points, "\n- "))})
}

// cutOff reports whether the last answer ended before the model was through with it.
func cutOff(stop dialect.StopReason) bool {
	switch stop {
	case dialect.StopMaxOutput, dialect.StopTimeLimit, dialect.StopRefused, dialect.StopOther:
		return true
	}
	return false
}

// prove asks the named check of the order, and looks whether its answer can be used: an order that needs one kind of proof
// is not done by another one, and an evidence without an id is none.
func (l *Lifecycle) prove(ctx context.Context, r engine.Run, kind core.ProofKind) (proof port.ProofResult, err error) {
	f, rc := r.Fence(), r.Context()
	var rule port.DoneRule
	if err := l.ask(ctx, f, "lifecycle/rule", func(ctx context.Context) (err error) {
		rule, err = l.d.Rules.Rule(ctx, rc)
		return err
	}); err != nil {
		return proof, fmt.Errorf("lifecycle: the definition of done: %w", err)
	}
	rule.Kind = kind
	if err := l.ask(ctx, f, "lifecycle/proof", func(ctx context.Context) (err error) {
		proof, err = l.d.Proof.Check(ctx, rc, rule)
		return err
	}); err != nil {
		return proof, fmt.Errorf("lifecycle: the proof check: %w", err)
	}
	usable := false
	switch proof.State {
	case port.ProofProved:
		usable = proof.Evidence.ID != "" && proof.Evidence.Kind == kind
	case port.ProofMissing:
		usable = len(proof.Points) > 0
	case port.ProofLater: // a delivery on time has happened or not; there is nothing to wait for
		usable = proof.Later == kind && kind != core.ProofDeliveryOnTime
	}
	if !usable {
		return proof, errFaultyCheck
	}
	return proof, nil
}

// waits is the end of a run that has delivered and whose proof comes later (FG14). An outside event is awaited until the
// deadline of the check, else until that of the order. A draft is accepted silently only at a time that the check named:
// nobody may lose the right to say no because of a deadline that was meant for the work.
func waits(order runstate.OrderRow, deadline time.Time) ending {
	e := ending{outcome: core.OutcomeWaitingForProof, state: core.OrderWaitingForProof}
	kind := core.DueSilentAcceptance
	if order.ProofKind == core.ProofOutsideEvent {
		kind = core.DueProofDeadline
		if deadline.IsZero() {
			deadline = order.DeadlineAt
		}
	}
	if !deadline.IsZero() {
		e.due, e.dueKind = deadline, kind
	}
	return e
}

// returns counts how often the attempt went back to the model because its proof failed. A notice that was lost with its
// copy before an entry had it was never read by the model, and does not count.
func returns(entries []journal.Entry) (int, error) {
	n := 0
	for _, e := range entries {
		if e.Kind != journal.KindAnswer && e.Kind != journal.KindResults && e.Kind != journal.KindLoopStart {
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return 0, fmt.Errorf("lifecycle: entry %s: %w", e.Pos, err)
		}
		for _, notice := range body.(interface{ GetNotices() []*journalv1.Notice }).GetNotices() {
			if strings.HasPrefix(string(notice.GetText()), proofMissing) {
				n++
			}
		}
	}
	return n, nil
}
