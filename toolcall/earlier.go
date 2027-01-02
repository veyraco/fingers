package toolcall

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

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
	// closed has the rows still planned whose owner was asked because of a payment, and did not say that the call never ran.
	closed map[core.ToolKey]bool
}

// changed names what a call changes.
type changed struct{ tool, target string }

// init makes the maps, so that a copy of the value shares what is noted later (Deps.Nested).
func (e *earlierChanges) init() {
	if e.spent == nil {
		e.spent = map[core.ToolKey]core.ChangeState{}
	}
	if e.noted == nil {
		e.noted = map[changed]bool{}
	}
	if e.closed == nil {
		e.closed = map[core.ToolKey]bool{}
	}
}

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
// call waits for. A call that moves money needs a person while a payment of an earlier attempt is not repeated, and so does
// another change to the same outside target. That holds also when the host holds the call anyway: the yes of the host never
// stands for that of a person (S-101).
func (b *batch) need(it *item) port.ApprovalNeed {
	switch {
	case it.earlier != nil:
		return port.ApprovalNone
	case len(it.behind) == 0:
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
//
// A call that needs a yes and is not planned as its entry says gets an error result here (Deps.Entered).
//
// The verdict is another one than Continue when a stop came while the owner of an earlier payment was asked.
func (b *batch) held(ctx context.Context, calls []*item) (int, error) {
	reserved := map[core.Digest]int{}
	for i, it := range calls {
		digest := it.Plan.Digest
		if reserved[digest] < b.d.yeses(digest) {
			if b.replanned(it) {
				if err := b.refuse(ctx, it); err != nil || b.verdict != Continue {
					return i, err
				}
				continue
			}
			reserved[digest]++
			it.approved = true
			continue
		}
		var err error
		if it.behind, err = b.unrepeated(ctx, it); err != nil {
			return i, b.interrupted(err, it.at)
		}
		if it.payment = len(it.behind) > 0; !it.payment {
			it.behind = b.sameTarget(it)
		}
		if it.waits = b.need(it); it.waits == port.ApprovalNone {
			continue
		}
		if !b.replanned(it) {
			return i, nil
		}
		if err := b.refuse(ctx, it); err != nil || b.verdict != Continue {
			return i, err
		}
	}
	return len(calls), nil
}

// replanned reports whether the plan of a call is another one than the journal holds for it (Deps.Entered).
func (b *batch) replanned(it *item) bool {
	return b.d.Entered != nil && b.d.Entered(it.Call.Number) != it.Plan.Digest
}

// outdated uses up the yeses for the calls that are planned now with another digest than their entries have, or that get no
// plan any more. The copy before may have begun such a call on that yes, and the journal counts it for the result (GR667).
func (b *batch) outdated() {
	if b.d.Entered == nil {
		return
	}
	for _, it := range b.items {
		if entered := b.d.Entered(it.Call.Number); entered != it.Plan.Digest {
			b.d.UseUp(entered)
		}
	}
}

// refuse gives a call that is not planned as its entry says its error result. The yes for its plan stays: no call started on
// it. That for the digest of its entry is used up by outdated.
func (b *batch) refuse(ctx context.Context, it *item) error {
	it.result = internalError(it.Plan.Tool, errors.New("toolcall: the call needs a yes and is planned with another digest than its entry has"))
	return b.settleRefused(ctx, it)
}

// unrepeated returns the payments of earlier attempts that hold back a call that moves money, newest first: those of the whole
// job tree that a run made which does not work in the same attempt (core.RunLine), and whose result no call of this attempt got.
// Another attempt of an order above can have placed the same work as a new sub-job, so the rows of the own order are not enough.
// The tool and the target do not matter, because code cannot know whether another payee is another debt, and money does not come
// back. Whether a change moves money is the word of its tool; without it, it does.
//
// The owner of a payment of the own order that is still planned is asked first. When it says that the call never ran, the row
// does not count; an unknown one does. The owner of one of another order is not asked: its run can be alive, and the answer would
// cut into it. Such a row counts.
func (b *batch) unrepeated(ctx context.Context, it *item) ([]*runstate.ChangeRow, error) {
	if it.earlier != nil || !it.changes() || it.Plan.Sandbox || it.Plan.Scope != core.ScopeOutside || !it.Plan.Money.Moves() {
		return nil, nil
	}
	seen := &b.d.earlier
	var rows []*runstate.ChangeRow
	for _, row := range b.rows {
		if row.Scope != core.ScopeOutside || !row.Money.Moves() || seen.spent[row.Key] != 0 {
			continue
		}
		if row.State == core.ChangePlanned && !seen.closed[row.Key] {
			rc := b.rc
			rc.Run = row.Key.Run // the owner knows the key as one of that run
			outcome, err := b.closeKey(ctx, rc, row.Tool, row.Key)
			if err != nil {
				return nil, err
			}
			if outcome.State == port.CloseRefused {
				seen.spend(row.Key, core.ChangeRefused)
				continue
			}
			if seen.closed == nil {
				seen.closed = map[core.ToolKey]bool{}
			}
			seen.closed[row.Key] = true
		}
		rows = append(rows, row)
	}
	if err := b.readTree(ctx); err != nil {
		return nil, err
	}
	for i := range b.tree {
		if row := &b.tree[i]; row.Order != b.rc.Order && row.MayBePayment() && !b.rc.Line.SameAttempt(row.Line) {
			rows = append(rows, &row.ChangeRow)
		}
	}
	newestFirst(rows)
	return rows, nil
}

// readTree reads the payments of the job tree, once for an answer, and only when it holds a call that they can hold back. The
// change rows of the answer are written before. So of two attempts that pay at the same moment at least one sees the other.
func (b *batch) readTree(ctx context.Context) (err error) {
	if !b.treeRead {
		b.tree, err = b.d.State.PaymentsOfTree(ctx, b.rc.Org, b.rc.RootOrder)
		b.treeRead = err == nil
	}
	return err
}

// newestFirst sorts rows that the store gave oldest first.
func newestFirst(rows []*runstate.ChangeRow) {
	slices.Reverse(rows)
	slices.SortStableFunc(rows, func(x, y *runstate.ChangeRow) int { return y.CreatedAt.Compare(x.CreatedAt) })
}

// Repeated notes that a call with this digest got the result of a change that an earlier attempt made. run is the run of the
// call, and rows are the change rows of its order. A copy that reads a run from its journal says so for every such result:
// otherwise a payment that this attempt has repeated already would hold back the next one, and an equal call would get the
// same result a second time.
func (d *Deps) Repeated(run core.RunID, rows []runstate.ChangeRow, digest core.Digest) {
	for _, made := range []bool{true, false} { // reuse passes over a planned change that never ran when a later attempt made it
		for i := range rows {
			row := &rows[i]
			if row.Key.Run != run && !row.Sandbox && row.State != core.ChangeRefused && (row.State == core.ChangeDone) == made &&
				row.Digest == digest && d.earlier.spent[row.Key] == 0 {
				d.earlier.spend(row.Key, core.ChangeDone)
				return
			}
		}
	}
}

// ErrDeclined is the error of Deps.Check for a call that a person declined, or that nobody approved in time. The refusal
// beside it is what the model reads when the call did not wait because of an earlier payment. The call never starts, also when
// that refusal is empty.
var ErrDeclined = errors.New("toolcall: the call was declined")

// declined returns what the model reads about a call that got no yes: with payments of earlier attempts that this one has not
// repeated a fixed text that names them, and otherwise the refusal of the caller. The text is never empty, because an empty
// refusal lets a call run.
func (b *batch) declined(ctx context.Context, it *item, refusal string) (string, error) {
	rows, err := b.unrepeated(ctx, it)
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		if refusal == "" {
			refusal = render("loop/blocked.txt")
		}
		return refusal, nil
	}
	var list strings.Builder
	for _, row := range rows[:min(len(rows), runstate.MaxEarlier)] {
		list.WriteString("\n- " + row.Tool + " on " + quoted(row.Target) + ", " + row.State.String())
		if !row.CreatedAt.IsZero() {
			list.WriteString(", " + row.CreatedAt.UTC().Format(time.RFC3339))
		}
	}
	return render("engine/earlier_payment.txt",
		"name", it.Plan.Tool, "target", quoted(it.Plan.Target), "count", strconv.Itoa(len(rows)), "payments", list.String()), nil
}

// longestTarget is how much of a target a text for the model repeats. It is a guess.
const longestTarget = 200

// quoted is a target as one quoted line. It can be text from outside, so it must not look like a line of the engine.
func quoted(target string) string {
	if len(target) > longestTarget {
		cut := longestTarget
		for cut > 0 && !utf8.RuneStart(target[cut]) {
			cut--
		}
		target = target[:cut] + "..."
	}
	return strconv.Quote(target)
}

// starts asks whether a call may start (Deps.Start) and uses up the yes that is reserved for it. It is the last thing before
// the call is handed to its tool, so a call that a stop or a no of Deps.Start held back keeps its yes. After an error the call
// must not start, and neither when it reports false: then the verdict says why.
//
// Deps.Start may take long. When the yes came to its end meanwhile, the call is looked at again as one without a yes.
func (b *batch) starts(ctx context.Context, it *item) (bool, error) {
	if b.d.Start != nil {
		if err := b.d.Start(ctx, it.Planned); err != nil {
			return false, err
		}
	}
	if !it.approved {
		return true, nil
	}
	it.approved = false
	if b.d.useYes(it.Plan.Digest) {
		return true, nil
	}
	free, err := b.held(ctx, []*item{it})
	switch {
	case err != nil || b.verdict != Continue:
		return false, err
	case free == 0:
		b.end(NeedApproval, it.at)
		return false, nil
	}
	return b.starts(ctx, it)
}

// ended uses up the yes of a call that got its result without having started: one that was refused, or that got the result
// of an earlier change. The journal counts a yes for its result as for any other, so no later call may pass on it (GR667).
func (b *batch) ended(it *item) {
	if it.result != nil && it.approved {
		b.d.useYes(it.Plan.Digest)
		it.approved = false
	}
}

// sameTarget returns the changes of earlier attempts to the outside target of a call, newest first (FG58).
func (b *batch) sameTarget(it *item) []*runstate.ChangeRow {
	if it.earlier != nil || !it.changes() || it.Plan.Sandbox || it.Plan.Scope != core.ScopeOutside {
		return nil
	}
	var rows []*runstate.ChangeRow
	for _, row := range b.rows {
		if row.Tool == it.Plan.Tool && row.Target == it.Plan.Target && b.d.earlier.spent[row.Key] != core.ChangeRefused {
			rows = append(rows, row)
		}
	}
	newestFirst(rows)
	return rows
}

// reuse gives a call the result of the earlier change that stands for it. done is false when no earlier
// change is left that counts: one that never ran does not, and neither does one that placed a sub-job which ended with the attempt that
// placed it (wentWithIt). A later attempt can have made the same change, and then that row counts (another). Without one the call
// runs like any other.
func (b *batch) reuse(ctx context.Context, it *item) (done bool, err error) {
	row := it.earlier
	outcome := port.CloseOutcome{State: port.CloseDone}
	stored := false
	if row.State == core.ChangeDone {
		outcome.Result, stored = readResult(row.ResultRef)
		if !stored && row.ResultLost && row.ByPerson { // a person said: go on without the result, so nobody is asked (FG33)
			b.handOn(it, port.ToolResult{
				Status: port.ToolUnknown, Label: port.LabelInside,
				Body: []byte(render("engine/change_result_lost.txt", "name", row.Tool)),
			})
			return true, nil
		}
	}
	if !stored {
		rc := b.rc
		rc.Run = row.Key.Run // the owner knows the key as one of that run
		if outcome, err = b.closeKey(ctx, rc, row.Tool, row.Key); err != nil {
			return true, b.interrupted(err, it.at)
		}
	}
	gone, err := b.wentWithIt(ctx, outcome)
	if err != nil {
		return true, b.interrupted(err, it.at)
	}
	switch {
	case gone || outcome.State == port.CloseRefused:
		b.d.earlier.spend(row.Key, core.ChangeRefused)
		if it.earlier = b.another(it); it.earlier != nil {
			return b.reuse(ctx, it)
		}
	case outcome.Done():
		b.handOn(it, outcome.Result)
		return true, nil
	case it.Plan.Effect != core.EffectRepeatable:
		b.end(UnknownChange, it.at)
		return true, nil
	}
	it.earlier, it.similar = nil, false
	return false, nil
}

// handOn gives a call the result of the earlier change that stands for it, and uses the row up.
func (b *batch) handOn(it *item, result port.ToolResult) {
	b.accept(it, result)
	it.reused = true
	if it.result.Status == port.ToolOK {
		it.result.Status = port.ToolReplayed
	}
	if it.similar {
		addText(it.result, render("engine/earlier_change.txt", "name", it.Plan.Tool, "target", it.Plan.Target))
		b.d.earlier.note(changed{it.Plan.Tool, it.Plan.Target})
	}
	b.d.earlier.spend(it.earlier.Key, core.ChangeDone)
}

// another returns the next earlier change that fits the call as the one before did (match), and that no other call has, or nil.
func (b *batch) another(it *item) *runstate.ChangeRow {
	for _, row := range b.rows {
		if row.Tool == it.Plan.Tool && row.Target == it.Plan.Target && b.d.earlier.spent[row.Key] == 0 &&
			(it.similar || row.Digest == it.Plan.Digest) &&
			!slices.ContainsFunc(b.items, func(other *item) bool { return other.earlier == row }) {
			return row
		}
	}
	return nil
}

// wentWithIt reports whether an earlier result names a sub-job that was cancelled because the run that placed it ended (FG49, FG58).
// Such a result is not handed back: the sub-job has none, and the model could never place it again. The call then runs like any
// other and places a new one. A sub-job that ended by itself, that a person cancelled, or that is not found is no such case.
func (b *batch) wentWithIt(ctx context.Context, outcome port.CloseOutcome) (bool, error) {
	if !outcome.Done() || outcome.Result.WaitFor.IsZero() {
		return false, nil
	}
	switch order, err := b.d.State.Order(ctx, b.rc.Org, outcome.Result.WaitFor); {
	case errors.Is(err, runstate.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	default:
		return order.CancelledWithPlacer(), nil
	}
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
	Replaces  string   `json:"replaces,omitempty"` // port.ToolResult.Replaces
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
		Inside: r.Label == port.LabelInside, Private: r.Private, Hosts: r.Hosts, Replaces: r.Replaces,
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
		Truncated: s.Truncated, Replaces: s.Replaces,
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
