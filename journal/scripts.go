package journal

import (
	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
)

// ScriptCall is one tool call that code made while a call of the model ran, as the journal holds it (TL18).
type ScriptCall struct {
	Number     uint16
	ExternalID string
	Tool       string
	// Effect is zero for a call that failed in planning: nothing ran. Such a call without a result, like one that only
	// reads, is asked under a new number when the code sends it again, so one ExternalID can stand twice in a list.
	Effect core.EffectKind
	// Answered says that the journal has its result. A call without one may have been made.
	Answered bool
}

// Changes reports whether the call was planned as one that changes something.
func (c ScriptCall) Changes() bool { return c.Effect != 0 && c.Effect != core.EffectReads }

// ScriptCallsOf returns the calls that the code of one call of the model made, in the order of their first entry. The call
// is named by its turn and its number, which are the parts of its key that stay over a takeover. entries have open bodies
// (Load).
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
			at[call.GetNumber()] = len(out)
			out = append(out, ScriptCall{
				Number: uint16(call.GetNumber()), ExternalID: c.GetExternalId(), Tool: call.GetTool(),
				Effect: core.EffectKind(call.GetEffect()),
			})
		}
		for _, r := range m.GetResults() {
			if i, known := at[r.GetNumber()]; known && !r.GetAborted() {
				out[i].Answered = true
			}
		}
	}
	return out, nil
}
