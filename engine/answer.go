package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// An order of the kind core.OrderKindAnswer answers one message of a person (FG9). Its run is the run of a job with fewer
// rights, and every rule of the difference stands in this file or asks answers():
//
//   - It has answerSteps steps and answerTime of held time (FG45). The last step is sent without tools, and a call that the
//     model makes there all the same does not run.
//   - A tool that changes something is never called (U18). The first such call becomes a card, and the run ends behind it;
//     no later call of that answer runs. Whoever the card is shown to carries it out with their own right.
//   - No call has a change row, because no change is ever sent.
//   - A tool that reads and needs the yes of a person does not run: nobody is asked.
//   - No code of the sandbox, no sub-job, and no wait: where a job would park, an answer fails.
//   - A result is cut at answerResultBytes.
//   - Its end needs no proof and has no evidence (engine/lifecycle).
const (
	answerSteps       = 12
	answerTime        = 90 * time.Second
	answerResultBytes = 8 << 10
)

// Card is a call that an answer did not make, because it changes something (U18). Only the engine makes one: it is in the
// details of the result of a call whose plan changes something, and no such call of an answer reaches its tool.
type Card struct {
	Tool      string          `json:"card"`      // the tool that would have run
	Arguments json.RawMessage `json:"arguments"` // canonical (RFC 8785)
	Target    string          `json:"target,omitempty"`
	Digest    string          `json:"digest"` // core.DigestOf(tool, arguments), in hexadecimal
}

// Cards returns the cards of the entries of a journal, in their order. The entries have plain bodies and are the accepted
// ones of the journal of a run whose order has the kind core.OrderKindAnswer; for another run the answer means nothing.
func Cards(entries []journal.Entry) ([]Card, error) {
	cards, _, err := cardsOf(entries)
	return cards, err
}

// cardsOf also returns the turn of the last card, zero when there is none.
func cardsOf(entries []journal.Entry) (cards []Card, turn core.Turn, err error) {
	changing := map[uint64]bool{} // by turn and number of the call
	for _, e := range entries {
		if e.Kind != journal.KindAnswer && e.Kind != journal.KindResults {
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return nil, 0, fmt.Errorf("engine: entry %s: %w", e.Pos, err)
		}
		switch m := body.(type) {
		case *journalv1.Answer:
			for _, part := range m.GetParts() {
				if c := part.GetToolCall(); c != nil && len(c.GetDigest()) > 0 && core.EffectKind(c.GetEffect()).Changes() {
					changing[uint64(m.GetTurn())<<32|uint64(c.GetNumber())] = true
				}
			}
		case *journalv1.Results:
			for _, r := range m.GetResults() {
				var card Card
				if changing[uint64(m.GetTurn())<<32|uint64(r.GetNumber())] && len(r.GetDetails()) > 0 &&
					json.Unmarshal(r.GetDetails(), &card) == nil && card.Tool != "" {
					cards, turn = append(cards, card), core.Turn(m.GetTurn())
				}
			}
		}
	}
	return cards, turn, nil
}

func (a *actor) answers() bool { return a.rc.OrderKind == core.OrderKindAnswer }

// noRows is the state of toolcall for an answer. toolcall writes the row of a changing call before it asks whether the call
// may run, and no such call of an answer is ever sent. So every row counts as written and none is stored: a copy that takes
// the run over finds nothing whose outcome it would have to ask for, and makes the card.
type noRows struct{ runstate.Store }

// PlanChanges implements runstate.Store.
func (noRows) PlanChanges(
	_ context.Context, _ core.Fence, _ core.OrgID, plans []runstate.ChangePlan, _ runstate.Flags,
) ([]runstate.PlanOutcome, error) {
	outcomes := make([]runstate.PlanOutcome, len(plans))
	for i, p := range plans {
		outcomes[i] = runstate.PlanOutcome{Key: p.Key, Result: runstate.PlanWritten}
	}
	return outcomes, nil
}

// SettleChange implements runstate.Store.
func (noRows) SettleChange(context.Context, core.Fence, core.OrgID, core.ToolKey, core.ChangeState, string) error {
	return nil
}

// lastStep reports whether the step of the turn is the one without tools, which only an answer has: the last that the
// limits allow, or one that follows a card, which a copy that took the run over can still make.
func (a *actor) lastStep() bool {
	return a.answers() && (int(a.loop.turn) >= a.stepLimit() || a.carded != 0 && a.carded < a.loop.turn)
}

// A job whose manifest names the form of the final answer (port.RunSettings.OutputSchema) gives that answer in a step
// without tools, which is the one that takes the form (form). It is the last step that the limits allow, or, when the
// model ends earlier by an answer that asks for no call, one further step that the engine asks for. A job without a form
// has no such step, and an answer has its own rule (lastStep).
func (a *actor) formStep() bool {
	return a.formed() && (a.host.forming || int(a.loop.turn-a.host.turns) >= a.stepLimit())
}

// formDue reports whether the model ended early, so that it is asked for its final answer in the form before the run goes
// on to its host and its proof. An answer that was cut off is not asked again, and neither is one that took the form. The
// journal says all of it: the request stands in the entry of the answer that followed it.
func (a *actor) formDue() bool {
	return a.formed() && a.host.ended && !a.host.formed && !a.host.last && a.stop == dialect.StopEnd && a.halt.err() == nil &&
		int(a.loop.turn-a.host.turns) < a.stepLimit()
}

// formed reports whether the final answer of the run has a form and the run is a job.
func (a *actor) formed() bool {
	return false && !a.answers() && a.rc.Manifest.Doc.RunSettings().OutputSchema != nil
}

// answerRule is asked for every call of an answer that has a plan, before anybody else is. A refusal means that the call
// does not run.
func (a *actor) answerRule(p toolcall.Planned) *Refusal {
	switch {
	case a.lastStep() || a.carded != 0 || p.Plan.Sandbox || p.Plan.Script:
		return &Refusal{Text: texts.Get("engine/answer_not_run.txt")}
	case !p.Plan.Effect.Changes() && p.Plan.Approval != port.ApprovalNone: // an answer waits for nobody
		return &Refusal{Text: texts.Get("engine/answer_not_run.txt")}
	case !p.Plan.Effect.Changes():
		return nil
	}
	details, err := cardBytes(Card{
		Tool: p.Plan.Tool, Arguments: p.Plan.Canonical, Target: p.Plan.Target, Digest: fmt.Sprintf("%x", p.Plan.Digest),
	})
	if err != nil { // the arguments are no JSON: there is nothing that a person could be shown
		return &Refusal{Text: texts.Get("engine/answer_not_run.txt")}
	}
	a.carded = a.loop.turn
	return &Refusal{Text: texts.Get("engine/answer_card.txt"), EndRun: true, details: details}
}

// cardBytes writes a card as JSON without HTML escaping, so that its arguments stay the canonical bytes of its digest.
func cardBytes(c Card) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(c); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// answerResult is a result as an answer keeps it: cut, and without an order to wait for, because an answer places no
// sub-job.
func answerResult(r port.ToolResult) port.ToolResult {
	r.WaitFor = core.OrderID{}
	left := answerResultBytes
	cut := func(b []byte) []byte {
		if len(b) <= left {
			left -= len(b)
			return b
		}
		n := left
		for n > 0 && !utf8.RuneStart(b[n]) {
			n--
		}
		left, r.Truncated = 0, true
		return bytes.Clone(b[:n])
	}
	r.Body = cut(r.Body)
	r.Content = slices.Clone(r.Content)
	for i, part := range r.Content {
		if part.Kind == dialect.ContentText {
			r.Content[i].Text = cut(part.Text)
		}
	}
	return r
}
