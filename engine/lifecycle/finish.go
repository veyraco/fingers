package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// maxReturns is how often one attempt goes back to the model because its proof failed (FG12).
const maxReturns = engine.MaxReturns

// How a run waits for a proof check that does not answer: it parks, and is looked at again after a pause that doubles with
// each try. All three are guesses (docs/architecture/limits-and-clock.md).
const (
	checkPauseFrom = 5 * time.Minute
	checkPauseTo   = time.Hour
	checkTries     = 26 // the attempt fails at this try in a row without an answer
)

var (
	// errFaultyCheck means that the answer of a proof check contradicts the order or itself. Nothing is done by it, and
	// another attempt would get the same answer.
	errFaultyCheck = errors.New("lifecycle: the proof check gave an answer that cannot be used")
	// errSilentCheck means that the proof check did not answer. It may answer later.
	errSilentCheck = errors.New("lifecycle: the proof check does not answer")
)

// Finish implements engine.Lifecycle: the proof step. The model says that it is done, and named code looks whether it is
// (FG12).
//
//   - Proved: the run ends, the order is done, and the evidence is stored, in one write.
//   - Missing: the model gets the points, at most maxReturns times in one attempt. The journal is what counts, so neither
//     a compaction nor a change of the copy begins the count again. After that the order ends as not finished: the job had
//     its tries, and another attempt would begin with the same rule.
//   - Later: the run ends and gives its place back, and the order waits for its proof without a clock (FG14).
//   - No answer: the run parks and asks the check again later, without asking the model (waitForCheck).
//
// The check and its parameters are those that the order got when it was placed (FG10).
//
// Two kinds of order are done without a proof: an answer, and a set-up order of size 0 that names no check (setUpWithoutProof).
// No check is asked for them and the evidence names no proof. A whole answer ends the run and the order in one write; half
// an answer goes back like a missing point, and after the last return the order ends as not finished.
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
		return l.endAgain(ctx, f, l.leave(ctx, r), closed, entries)
	}
	order, err := l.order(ctx, f, rc.Org, rc.Order)
	if err != nil {
		return after(err), err
	}
	var proof port.ProofResult
	if rc.OrderKind == core.OrderKindAnswer || setUpWithoutProof(order) {
		// No check is asked and the evidence names no proof (kind zero): this is never proved work. It is through when the model
		// ended its answer, or made a card; half an answer goes back like a missing point of a job.
		if !cutOff(r.LastStop()) {
			done := ending{outcome: core.OutcomeFinished, state: core.OrderDone, report: report(entries)}
			return l.close(ctx, r, done, 0)
		}
		proof = port.ProofResult{State: port.ProofMissing, Points: []string{texts.Get("engine/answer_unfinished.txt")}}
	} else {
		proof, err = l.prove(ctx, r, order)
	}
	switch {
	case errors.Is(err, errSilentCheck):
		return l.waitForCheck(ctx, r, entries, err)
	case err != nil:
		return after(err), err
	}
	points := proof.Points
	switch {
	case proof.State == port.ProofProved:
		done := ending{outcome: core.OutcomeFinished, state: core.OrderDone, evidence: proof.Evidence, report: report(entries)}
		return l.close(ctx, r, done, 0)
	case proof.State == port.ProofLater && !cutOff(r.LastStop()):
		later := waits(order, proof.Deadline, l.d.RT.Now())
		later.report = report(entries)
		return l.close(ctx, r, later, 0)
	case proof.State == port.ProofLater: // half an answer is not a delivery
		points = []string{texts.Get("engine/answer_unfinished.txt")}
	}
	returned, err := returns(entries)
	if err != nil {
		return engine.Ended, err
	}
	if returned >= maxReturns {
		spent := ending{outcome: core.OutcomeLimit, state: core.OrderNotFinished, report: report(entries), limit: runstate.LimitKindReturns}
		return l.close(ctx, r, spent, 0)
	}
	notice := texts.Get("engine/proof_missing.txt") + "\n- " + strings.Join(points, "\n- ")
	return engine.Continue, r.Inject(dialect.Block{Kind: dialect.BlockNotice, Text: []byte(notice)})
}

// waitForCheck waits for a proof check that did not answer: the run parks with core.ParkServiceDown and holds no place, and
// the platform gives it one again at the due time, which is later with each try. It then asks the check again at once. A
// check that stays silent for checkTries tries in a row fails the attempt.
func (l *Lifecycle) waitForCheck(ctx context.Context, r engine.Run, entries []journal.Entry, cause error) (engine.Verdict, error) {
	tries, err := silentTries(entries)
	if err != nil {
		return engine.Ended, err
	}
	if tries+1 >= checkTries {
		return l.Fail(ctx, r, engine.Cause{Kind: engine.CauseError, Err: cause})
	}
	due := l.d.RT.Now().Add(min(checkPauseFrom<<min(tries, 10), checkPauseTo))
	switch err := l.Park(ctx, r, core.ParkServiceDown, due, "the proof check does not answer"); {
	case errors.Is(err, runstate.ErrState): // somebody closed the order: nobody would wake the run
		return l.Fail(ctx, r, engine.Cause{Kind: engine.CauseStop})
	case err != nil:
		return after(err), err
	}
	return engine.Parked, nil
}

// silentTries counts how often in a row the run was parked for a silent check: the park entries for that reason at the end
// of the journal, with nothing but open entries between them. A park because the definitions were away, because the rights
// of the run could not be read, or because there was no room for its sandbox, is not one of them and ends no row: it uses
// up nothing of the attempt.
func silentTries(entries []journal.Entry) (int, error) {
	n := 0
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if e.Kind == journal.KindOpen {
			continue
		}
		if e.Kind != journal.KindPark {
			break
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return 0, fmt.Errorf("lifecycle: entry %s: %w", e.Pos, err)
		}
		park := body.(*journalv1.Park)
		if core.ParkReason(park.GetReason()) != core.ParkServiceDown {
			break
		}
		switch park.GetNote() {
		case engine.NoteDefinitionsAway, engine.NoteRightsUnknown, engine.NoteNoRoomForSandbox:
			continue
		}
		n++
	}
	return n, nil
}

// cutOff reports whether the last answer ended before the model was through with it.
func cutOff(stop dialect.StopReason) bool {
	switch stop {
	case dialect.StopMaxOutput, dialect.StopTimeLimit, dialect.StopRefused, dialect.StopOther:
		return true
	}
	return false
}

// setUpWithoutProof reports whether the order is set-up work that is done by its answer alone: it is of the kind set-up,
// it names no check, and its size is known to be 0. All three are needed. A named check always wins, and the proof kind in
// the row of such an order is not read. The answer comes from the order row, so every copy gives it the same.
func setUpWithoutProof(order runstate.OrderRow) bool {
	return order.Kind == core.OrderKindSetup && order.DoneCheck == "" && order.SizeZero
}

// prove asks the named check of the order, and looks whether its answer can be used: an order that needs one kind of proof
// is not done by another one, and an evidence without an id is none. An order without a check waits for its proof, and no
// check is called; Finish does not come here with a set-up order that is done without one.
func (l *Lifecycle) prove(ctx context.Context, r engine.Run, order runstate.OrderRow) (proof port.ProofResult, err error) {
	f, rc, kind := r.Fence(), r.Context(), order.ProofKind
	if order.DoneCheck == "" {
		if kind == core.ProofDeliveryOnTime { // such an order cannot be placed without a check
			return proof, errFaultyCheck
		}
		return port.ProofResult{State: port.ProofLater, Later: kind}, nil
	}
	rule := port.DoneRule{Name: order.DoneCheck, Parameters: order.DoneParameters, Kind: kind}
	switch err := l.ask(ctx, f, "lifecycle/proof", func(ctx context.Context) (err error) {
		proof, err = l.d.Proof.Check(ctx, rc, rule)
		return err
	}); {
	case isLost(err):
		return proof, err
	case err != nil:
		return proof, fmt.Errorf("%w: %w", errSilentCheck, err)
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

// waits is the end of a run that has delivered and whose proof comes later (FG14). A time that the check named wins. Without
// one an outside event is awaited until the deadline of the order, and a draft is accepted silently AcceptWithinSeconds
// after the end of the run, or never when the order names no such time: nobody may lose the right to say no because of a
// deadline that was meant for the work. now is the end of the run, or zero when it is not known.
func waits(order runstate.OrderRow, deadline, now time.Time) ending {
	e := ending{outcome: core.OutcomeWaitingForProof, state: core.OrderWaitingForProof}
	kind := core.DueSilentAcceptance
	switch {
	case order.ProofKind == core.ProofOutsideEvent:
		kind = core.DueProofDeadline
		if deadline.IsZero() {
			deadline = order.DeadlineAt
		}
	case deadline.IsZero() && !now.IsZero() && order.AcceptWithinSeconds > 0:
		deadline = now.Add(time.Duration(order.AcceptWithinSeconds) * time.Second)
	}
	if !deadline.IsZero() {
		e.due, e.dueKind = deadline, kind
	}
	return e
}

// returns counts how often the attempt went back to the model because its proof failed: the notices of that kind. A copy
// that did not know the kind wrote such a notice as one of another kind, which begins with the same line. A notice that was
// lost with its copy before an entry had it was never read by the model, and does not count.
func returns(entries []journal.Entry) (int, error) {
	first, _, _ := strings.Cut(texts.Get("engine/proof_missing.txt"), "\n")
	n := 0
	for _, e := range entries {
		if e.Kind != journal.KindAnswer && e.Kind != journal.KindResults && e.Kind != journal.KindMove {
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return 0, fmt.Errorf("lifecycle: entry %s: %w", e.Pos, err)
		}
		if m, ok := body.(*journalv1.Move); ok && port.MoveKind(m.GetKind()) == port.MovePoints {
			n++
		}
		for _, notice := range body.(interface{ GetNotices() []*journalv1.Notice }).GetNotices() {
			switch notice.GetKind() {
			case journalv1.NoticeKind_NOTICE_KIND_PROOF_MISSING:
				n++
			case journalv1.NoticeKind_NOTICE_KIND_OTHER:
				if strings.HasPrefix(string(notice.GetText()), first) {
					n++
				}
			}
		}
	}
	return n, nil
}
