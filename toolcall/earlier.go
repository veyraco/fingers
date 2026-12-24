package toolcall

import (
	"context"
	"encoding/json"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// earlierChanges is what the run already did with the changes of earlier attempts (FG58).
type earlierChanges struct {
	// spent has the rows that no other call may match: ChangeDone when the result was given to the model,
	// ChangeRefused when the owner said that the call never ran.
	spent map[core.ToolKey]core.ChangeState
	// noted has the targets whose earlier change the model was told about in place of a call with other arguments.
	noted map[changed]bool
}

// changed names what a call changes.
type changed struct{ tool, target string }

func (e *earlierChanges) spend(key core.ToolKey, state core.ChangeState) {
	if e.spent == nil {
		e.spent = map[core.ToolKey]core.ChangeState{}
	}
	e.spent[key] = state
}

func (e *earlierChanges) note(c changed) {
	if e.noted == nil {
		e.noted = map[changed]bool{}
	}
	e.noted[c] = true
}

// match finds the calls whose change an earlier attempt already made (FG58):
//
//   - the same tool, target and arguments: the call gets the earlier result;
//   - another change to the same target inside the platform: the call gets the earlier result once, with a note;
//   - another change to the same target outside: a person is asked (need).
//
// Each row stands for one call. Exact matches are found first for the whole answer, so that a similar call does not take
// the row of an equal one after it. A call in the sandbox has no match, and the row of one is none for any call: its files
// are those of its own attempt, and nobody could be asked about it.
func (b *batch) match(earlier []runstate.ChangeRow) {
	seen := &b.d.earlier
	for i := range earlier {
		row := &earlier[i]
		if row.Key.Run != b.rc.Run && !row.Sandbox && row.State != core.ChangeRefused && seen.spent[row.Key] != core.ChangeRefused {
			b.rows = append(b.rows, row)
		}
	}
	if len(b.rows) == 0 {
		return
	}
	taken := map[core.ToolKey]bool{}
	find := func(it *item, fits func(*runstate.ChangeRow) bool) bool {
		for _, row := range b.rows {
			if row.Tool == it.Plan.Tool && row.Target == it.Plan.Target && seen.spent[row.Key] == 0 && !taken[row.Key] && fits(row) {
				it.earlier, taken[row.Key] = row, true
				return true
			}
		}
		return false
	}
	matchable := func(it *item) bool { return it.ok && it.changes() && !it.Plan.Sandbox }
	for _, it := range b.items {
		if matchable(it) {
			find(it, func(row *runstate.ChangeRow) bool { return row.Digest == it.Plan.Digest })
		}
	}
	noted := map[changed]bool{}
	for _, it := range b.items {
		c := changed{it.Plan.Tool, it.Plan.Target}
		if matchable(it) && it.earlier == nil && it.Plan.Scope == core.ScopeInside && !noted[c] && !seen.noted[c] {
			it.similar = find(it, func(*runstate.ChangeRow) bool { return true })
			noted[c] = it.similar
		}
	}
}

// need is the approval rule (U18): code decides, from the plan and from what earlier attempts did outside, whose yes a
// call waits for. Another change to the same outside target needs a person, also when the host holds the call anyway:
// the yes of the host never stands for that of a person (S-101).
func (b *batch) need(it *item) port.ApprovalNeed {
	switch {
	case it.earlier != nil:
		return port.ApprovalNone
	case !b.repeatsOutside(it):
		return it.Plan.Approval
	case it.Plan.Approval == port.ApprovalHostHolds || it.Plan.Approval == port.ApprovalHostHoldsAndAskPerson:
		return port.ApprovalHostHoldsAndAskPerson
	}
	return port.ApprovalAskPerson
}

// held returns the place of the first of these calls that has to wait for a yes, or their number when none has to. Each
// call before it takes a yes of its digest, as far as there are any, also when it waits for none any more: what the host
// held a call for can be over when the call is planned again, and a yes that stayed behind would let a later equal call
// pass without anybody (U18).
func (b *batch) held(calls []*item) int {
	reserved := map[core.Digest]int{}
	for i, it := range calls {
		digest := it.Plan.Digest
		if reserved[digest] < b.d.approved[digest] {
			reserved[digest]++
			it.approved = true
			continue
		}
		if it.waits = b.need(it); it.waits != port.ApprovalNone {
			return i
		}
	}
	return len(calls)
}

// starts uses up the yes that is reserved for a call. It is called when the call starts, so a call that a stop held back
// keeps its yes.
func (b *batch) starts(it *item) {
	if it.approved {
		b.d.approved[it.Plan.Digest]--
		it.approved = false
	}
}

// repeatsOutside reports whether an earlier attempt already changed the same outside target.
func (b *batch) repeatsOutside(it *item) bool {
	if !it.changes() || it.Plan.Sandbox || it.Plan.Scope != core.ScopeOutside {
		return false
	}
	for _, row := range b.rows {
		if row.Tool == it.Plan.Tool && row.Target == it.Plan.Target && b.d.earlier.spent[row.Key] != core.ChangeRefused {
			return true
		}
	}
	return false
}

// reuse gives a call the result of the earlier change that stands for it. done is false when that change never happened:
// the call then runs like any other.
func (b *batch) reuse(ctx context.Context, it *item) (done bool, err error) {
	row := it.earlier
	outcome := port.CloseOutcome{State: port.CloseDone}
	stored := false
	if row.State == core.ChangeDone {
		outcome.Result, stored = readResult(row.ResultRef)
	}
	if !stored {
		rc := b.rc
		rc.Run = row.Key.Run // the owner knows the key as one of that run
		if outcome, err = b.closeKey(ctx, rc, row.Tool, row.Key); err != nil {
			return true, b.interrupted(err, it.at)
		}
	}
	switch {
	case outcome.Done():
		b.accept(it, outcome.Result)
		it.reused = true
		if it.result.Status == port.ToolOK {
			it.result.Status = port.ToolReplayed
		}
		if it.similar {
			addText(it.result, render("engine/earlier_change.txt", "name", it.Plan.Tool, "target", it.Plan.Target))
			b.d.earlier.note(changed{it.Plan.Tool, it.Plan.Target})
		}
		b.d.earlier.spend(row.Key, core.ChangeDone)
		return true, nil
	case outcome.State == port.CloseRefused:
		b.d.earlier.spend(row.Key, core.ChangeRefused)
	case it.Plan.Effect != core.EffectRepeatable:
		b.end(UnknownChange, it.at)
		return true, nil
	}
	it.earlier, it.similar = nil, false
	return false, nil
}

// maxStoredResult is how much of the text of a result a change row holds.
const maxStoredResult = 4 << 10

// storedResult is the short result of a change in runstate.ChangeRow.ResultRef: of an outside change, because its owner may have
// forgotten it when the next attempt asks (FG58), and of a command of the sandbox, because nobody else knows it (FG39). It is
// stored, so a field is only added.
type storedResult struct {
	Failed    bool     `json:"failed,omitempty"`
	Text      string   `json:"text"`
	Truncated bool     `json:"truncated,omitempty"`
	Inside    bool     `json:"inside,omitempty"`
	Private   bool     `json:"private,omitempty"`
	Hosts     []string `json:"hosts,omitempty"`
	WaitFor   string   `json:"wait_for,omitempty"` // the order that the run has to wait for, as a UUID (FG49)
}

// StoredResult returns the short form of a result, which a change row keeps where runstate.KeepsResult says so. For a change
// that was made outside, a further attempt gives it to the model in place of a second change (FG58). For a command of the
// sandbox that may not run twice, it is what the call gets when the sandbox was lost before the result was in the journal
// (FG39). Whoever settles such a row stores it: Run, the engine for a call that it did not see to its end, the session of the
// sandbox before the run gets another one, and the platform for a change of which a person said that it was made. Images are
// left out of it.
func StoredResult(r port.ToolResult) string {
	for i, part := range r.Content {
		if i > 0 {
			r.Body = append(r.Body[:len(r.Body):len(r.Body)], '\n')
		}
		r.Body = append(r.Body[:len(r.Body):len(r.Body)], part.Text...)
	}
	cut(&r, maxStoredResult)
	s := storedResult{
		Failed: r.Status == port.ToolError, Text: string(r.Body), Truncated: r.Truncated,
		Inside: r.Label == port.LabelInside, Private: r.Private, Hosts: r.Hosts,
	}
	if !r.WaitFor.IsZero() {
		s.WaitFor = r.WaitFor.String()
	}
	out, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	return string(out)
}

// ReadStoredResult returns the result that StoredResult made a short form of. ok is false when ref holds none, which is so for
// a change inside the platform and for a command of the sandbox whose result is only in the journal.
func ReadStoredResult(ref string) (r port.ToolResult, ok bool) { return readResult(ref) }

// readResult reads what StoredResult wrote. ok is false for a row without a result or with a reference to an object.
func readResult(ref string) (r port.ToolResult, ok bool) {
	var s storedResult
	if ref == "" || ref[0] != '{' || json.Unmarshal([]byte(ref), &s) != nil {
		return port.ToolResult{}, false
	}
	r = port.ToolResult{
		Status: port.ToolReplayed, Body: []byte(s.Text), Label: port.LabelOutsideContent, Private: s.Private, Hosts: s.Hosts,
		Truncated: s.Truncated,
	}
	if s.Failed {
		r.Status = port.ToolError
	}
	if s.Inside {
		r.Label = port.LabelInside
	}
	if s.WaitFor != "" {
		order, err := core.ParseID[core.OrderID](s.WaitFor)
		if err != nil {
			return port.ToolResult{}, false
		}
		r.WaitFor = order
	}
	return r, true
}
