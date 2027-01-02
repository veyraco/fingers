package journal

import (
	"fmt"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/port"
)

// ScriptCall is one tool call that code made while a call of the model ran, as the journal holds it (TL18).
type ScriptCall struct {
	Number     uint16
	ExternalID string
	Tool       string
	// Effect is zero for a call that failed in planning: nothing ran. Such a call without a result, like one that only
	// reads, is asked under a new number when the code sends it again, so one ExternalID can stand twice in a list.
	Effect core.EffectKind
	// Counted says whether the call costs credits or is a call of an app, as its plan said (port.ToolPlan.Counted). Zero is
	// not known, and whatever is not core.MoneyNo counts as yes.
	Counted core.Money
	// Answered says that the journal has its result. A call without one may have been made.
	Answered bool
	// Origin says who asked: port.OriginSandboxScript or port.OriginScript, and port.OriginNotKnown for an entry that does
	// not say. It is a fact for records and gives no right (FG8).
	Origin port.CallOrigin
}

// OriginOf reads who asked for a question of a script or of the code of a command. Zero, as in an entry that was written
// before the field, is port.OriginNotKnown and not the loop of the engine.
//
// Invariant: a number that no such question can have is refused with ErrBody and never read as another origin. The loop of
// the engine and a move of the host stand in answers, which say which of the two they are (Answer.host_move).
func OriginOf(c *journalv1.ScriptCall) (port.CallOrigin, error) {
	switch n := c.GetOrigin(); n {
	case uint32(port.OriginNotKnown), uint32(port.OriginSandboxScript), uint32(port.OriginScript):
		return port.CallOrigin(n), nil
	default:
		return port.OriginNotKnown, fmt.Errorf("%w: %s: the origin %d of a call is not known", ErrBody, KindScriptCalls, n)
	}
}

// Changes reports whether the call was planned as one that changes something.
func (c ScriptCall) Changes() bool { return c.Effect != 0 && c.Effect != core.EffectReads }

// MayRepeat reports whether the engine may run a command a second time by itself, given the calls that its code made
// (engine.ScriptRecords). It is the one question about this: nothing else decides it.
//
// Invariant: a command is repeated only when none of its calls changes something and none is counted. A call that is not
// known to be uncounted counts, so an entry that was written before the mark stops the repeat. A call that failed in
// planning (no Effect) never ran and stops nothing.
func MayRepeat(calls []ScriptCall) bool {
	for _, c := range calls {
		if c.Changes() || c.counts() {
			return false
		}
	}
	return true
}

// counts reports whether the call was planned as one that costs credits or is a call of an app, or as one of which nobody
// knows that it is neither.
func (c ScriptCall) counts() bool { return c.Effect != 0 && c.Counted != core.MoneyNo }

// Outgrown reports whether next, a later plan of the same question, says something that the entry of c does not: that it
// changes something, or that it is counted. Then an entry of next has to stand before the call goes out (engine, the replay
// of a script), and next takes the place of c. Nothing outgrows a change: it stops a repeat and is counted already.
func (c ScriptCall) Outgrown(next ScriptCall) bool {
	return !c.Changes() && (next.Changes() || next.counts() && !c.counts())
}

// ScriptCallsOf returns the calls that the code of one call of the model made, in the order of their first entry. The call
// is named by its turn and its number, which are the parts of its key that stay over a takeover. entries have open bodies
// (Load). A question with a second entry under its number (Outgrown) is listed once, as the second one has it.
//
// Invariant: the entry of a call stands before the call goes out, so a change that was made is in this list, also when its
// result is not.
func ScriptCallsOf(entries []Entry, turn core.Turn, parent uint16) ([]ScriptCall, error) {
	var out []ScriptCall
	at := map[uint32]int{} // the place in out, by the number of the call
	for _, e := range entries {
		if e.Kind != KindScriptCalls {
			continue
		}
		body, err := DecodeBody(e.Kind, e.Body)
		if err != nil {
			return nil, err
		}
		m, ok := body.(*journalv1.ScriptCalls)
		if !ok || m.GetTurn() != uint32(turn) || m.GetParent() != uint32(parent) {
			continue
		}
		for _, c := range m.GetCalls() {
			call := c.GetCall()
			origin, err := OriginOf(c)
			if err != nil {
				return nil, err
			}
			next := ScriptCall{
				Origin: origin,
				Number: uint16(call.GetNumber()), ExternalID: c.GetExternalId(), Tool: call.GetTool(),
				Effect: core.EffectKind(call.GetEffect()), Counted: core.Money(call.GetCounted()),
			}
			if i, known := at[call.GetNumber()]; known {
				out[i] = next
				continue
			}
			at[call.GetNumber()] = len(out)
			out = append(out, next)
		}
		for _, r := range m.GetResults() {
			if i, known := at[r.GetNumber()]; known && !r.GetAborted() {
				out[i].Answered = true
			}
		}
	}
	return out, nil
}
