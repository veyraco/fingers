package toolcall

import (
	"errors"
	"strings"
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// earlierRow is a change of the attempt before, with the number n in its key.
func earlierRow(n int, tool, target, args string, scope core.Scope, state core.ChangeState, ref string) runstate.ChangeRow {
	run := core.RunID{9}
	return runstate.ChangeRow{
		Key: core.ToolKey{Org: core.OrgID{1}, Run: run, Epoch: 1, Turn: 1, Call: uint16(n)}, Run: run, Tool: tool, Target: target,
		Digest: core.DigestOf(tool, []byte(args)), Scope: scope, Effect: keyed, State: state, ResultRef: ref,
	}
}

func earlierTools() map[string]stub {
	return map[string]stub{
		"set":  {effect: keyed, target: "id"},
		"send": {effect: keyed, target: "id", outside: true},
		"file": {effect: keyed, target: "id", sandbox: true},
	}
}

const (
	inside, outside = core.ScopeInside, core.ScopeOutside
	first           = `{"id":"a","v":1}`
	second          = `{"id":"a","v":2}`
	note            = "\n\n[Note: an earlier attempt at this job already used set on \"a\", with other arguments. " +
		"The result above is the result of that change. This call was not executed. If your change is still needed, make the call again.]"
)

// closedWith answers CloseKey for every key.
func closedWith(b *bench, state port.CloseState) {
	b.closed = func(core.ToolKey) (port.CloseOutcome, error) {
		return port.CloseOutcome{State: state, Result: ok("made before")}, nil
	}
}

// The same change of an earlier attempt is not made again. Each row stands for one call.
func TestTheSameChangeReturnsTheEarlierResult(t *testing.T) {
	b := newBench(t, earlierTools())
	closedWith(b, port.CloseDone)
	rows := []runstate.ChangeRow{earlierRow(7, "set", "a", first, inside, core.ChangeDone, "")}
	out, err := b.run1(rows, call(1, "set", first), call(2, "set", first))
	wantOutcome(t, out, err, Continue, 0, "c1:=made before | c2:ok")
	if out.Results[0].Result.Status != port.ToolReplayed {
		t.Errorf("the status is %d", out.Results[0].Result.Status)
	}
	b.wantTrace("plan c1, plan c2, write c1 c2, rows c2, check c1, close c7, check c2, start c2, end c2, settle c2 done")
}

// The stored result of an outside change is enough: its owner may have forgotten the key.
func TestTheStoredResultOfAnOutsideChange(t *testing.T) {
	b := newBench(t, map[string]stub{"send": {effect: keyed, target: "id", outside: true, do: func(string) (port.ToolResult, error) {
		return port.ToolResult{Status: port.ToolOK, Body: []byte("sent " + strings.Repeat("é", 4000)), Private: true, Hosts: []string{"post.example"}}, nil
	}}})
	out, err := b.run1(nil, call(1, "send", first))
	if err != nil || out.Verdict != Continue || len(b.refs) != 1 {
		t.Fatalf("%+v %v", out, err)
	}
	ref := b.refs[0]
	b = newBench(t, earlierTools())
	out, err = b.run1([]runstate.ChangeRow{earlierRow(7, "send", "a", first, outside, core.ChangeDone, ref)}, call(1, "send", first))
	if err != nil || len(out.Results) != 1 || !out.Results[0].Reused || b.count("close")+b.count("start")+b.count("rows") > 0 {
		t.Fatalf("%+v %v, %s", out, err, b.trace())
	}
	r := out.Results[0].Result
	if !strings.HasPrefix(string(r.Body), "sent éé") || len(r.Body) > maxStoredResult || !r.Truncated || r.Label != port.LabelOutsideContent {
		t.Errorf("the stored result has %d bytes, truncated %v, label %d", len(r.Body), r.Truncated, r.Label)
	}
	if !out.Private || !out.Outside || len(out.Hosts) != 1 {
		t.Errorf("the flags of the stored result are lost: %+v", out)
	}
}

func TestStoredResults(t *testing.T) {
	failed := port.ToolResult{Status: port.ToolError, Body: []byte("no"), Label: port.LabelInside}
	if r, ok := readResult(StoredResult(failed)); !ok || r.Status != port.ToolError || string(r.Body) != "no" || r.Label != port.LabelInside {
		t.Errorf("got %+v %v", r, ok)
	}
	waits := port.ToolResult{Status: port.ToolOK, Body: []byte("placed"), WaitFor: core.OrderID{7}}
	if r, ok := readResult(StoredResult(waits)); !ok || r.WaitFor != waits.WaitFor {
		t.Errorf("got %+v %v", r, ok)
	}
	if ref := StoredResult(failed); strings.Contains(ref, "wait_for") {
		t.Errorf("a result without an order to wait for is stored as %s", ref)
	}
	named := port.ToolResult{Status: port.ToolOK, Body: []byte("page"), Replaces: "browser:1"}
	if r, ok := readResult(StoredResult(named)); !ok || r.Replaces != named.Replaces {
		t.Errorf("got %+v %v", r, ok)
	}
	if ref := StoredResult(failed); strings.Contains(ref, "replaces") {
		t.Errorf("a result without a key is stored as %s", ref)
	}
	for _, ref := range []string{"", "objects/7", "{", `{"text":"placed","wait_for":"7"}`} {
		if _, ok := readResult(ref); ok {
			t.Errorf("%q was read as a result", ref)
		}
	}
}

// Another change to the same outside target waits for a person; after the yes it runs.
func TestAnotherOutsideChangeWaitsForAPerson(t *testing.T) {
	b := newBench(t, earlierTools())
	closedWith(b, port.CloseDone)
	rows := []runstate.ChangeRow{earlierRow(7, "send", "a", first, outside, core.ChangeDone, "")}
	var outs [3]Outcome
	b.play(func() {
		outs[0], _ = b.answer(rows, call(1, "send", first), call(2, "send", second))
		outs[1], _ = b.answer(rows, call(3, "send", first)) // the row was used: this would be a second letter
		b.deps.Approve(core.DigestOf("send", []byte(second)))
		outs[2], _ = b.answer(rows, call(4, "send", second), call(5, "send", `{"id":"b"}`))
	})
	wantOutcome(t, outs[0], nil, NeedApproval, 1, "c1:=made before")
	wantOutcome(t, outs[1], nil, NeedApproval, 0, "")
	wantOutcome(t, outs[2], nil, Continue, 0, "c4:ok | c5:ok")
}

// Another change to the same inside target gets the earlier result once, with a note.
func TestAnotherInsideChangeGetsTheNoteOnce(t *testing.T) {
	b := newBench(t, earlierTools())
	closedWith(b, port.CloseDone)
	rows := []runstate.ChangeRow{
		earlierRow(7, "set", "a", first, inside, core.ChangeDone, ""), earlierRow(8, "set", "a", `{"id":"a","v":0}`, inside, core.ChangeDone, ""),
	}
	var outs [2]Outcome
	b.play(func() {
		outs[0], _ = b.answer(rows, call(1, "set", second), call(2, "set", `{"id":"b"}`), call(3, "set", `{"id":"a","v":3}`))
		outs[1], _ = b.answer(rows, call(4, "set", second))
	})
	wantOutcome(t, outs[0], nil, Continue, 0, "c1:=made before"+note+" | c2:ok | c3:ok")
	wantOutcome(t, outs[1], nil, Continue, 0, "c4:ok")
}

// An equal call later in the answer keeps its row; a similar one before it does not take it.
func TestEqualCallsMatchFirst(t *testing.T) {
	b := newBench(t, earlierTools())
	closedWith(b, port.CloseDone)
	rows := []runstate.ChangeRow{earlierRow(7, "set", "a", first, inside, core.ChangeDone, "")}
	out, err := b.run1(rows, call(1, "set", second), call(2, "set", first))
	wantOutcome(t, out, err, Continue, 0, "c1:ok | c2:=made before")
}

// A change that was planned and never ran is made now, in its turn and with a row.
func TestAChangeThatNeverRan(t *testing.T) {
	b := newBench(t, earlierTools())
	closedWith(b, port.CloseRefused)
	rows := []runstate.ChangeRow{earlierRow(7, "send", "a", first, outside, core.ChangePlanned, "")}
	var outs [2]Outcome
	b.play(func() {
		outs[0], _ = b.answer(rows, call(1, "send", first))
		outs[1], _ = b.answer(rows, call(2, "send", second)) // nothing was sent before, so nobody is asked
	})
	wantOutcome(t, outs[0], nil, Continue, 0, "c1:ok")
	wantOutcome(t, outs[1], nil, Continue, 0, "c2:ok")
	b.wantTrace("plan c1, write c1, check c1, close c7, rows c1, start c1, end c1, settle c1 done, " +
		"plan c2, write c2, rows c2, check c2, start c2, end c2, settle c2 done")
}

func TestAnUnknownEarlierChange(t *testing.T) {
	b := newBench(t, earlierTools())
	closedWith(b, port.CloseUnknown)
	rows := []runstate.ChangeRow{earlierRow(7, "send", "a", first, outside, core.ChangeUnknown, "")}
	out, err := b.run1(rows, call(1, "send", first), call(2, "set", first))
	wantOutcome(t, out, err, UnknownChange, 0, "")
	if b.count("start") > 0 {
		t.Error("a change was made that may have been made before")
	}
}

// Rows of this run, refused rows and calls in the sandbox do not match.
func TestWhatDoesNotMatch(t *testing.T) {
	own := earlierRow(1, "set", "a", first, inside, core.ChangeDone, "")
	own.Key.Run, own.Run = core.RunID{2}, core.RunID{2}
	command := earlierRow(1, "send", "a", first, outside, core.ChangeUnknown, "")
	command.Sandbox = true
	for name, c := range map[string]struct {
		row  runstate.ChangeRow
		tool string
	}{
		"own row":      {own, "set"},
		"refused row":  {earlierRow(1, "send", "a", first, outside, core.ChangeRefused, ""), "send"},
		"sandbox call": {earlierRow(1, "file", "a", first, inside, core.ChangeDone, ""), "file"},
		"sandbox row":  {command, "send"},
		"other tool":   {earlierRow(1, "send", "a", first, outside, core.ChangeDone, ""), "set"},
	} {
		b := newBench(t, earlierTools())
		out, err := b.run1([]runstate.ChangeRow{c.row}, call(1, c.tool, first))
		if err != nil || bodies(out) != "c1:ok" || out.Verdict != Continue {
			t.Errorf("%s: %s %s %v", name, out.Verdict, bodies(out), err)
		}
	}
}

// A sub-job that was cancelled because the attempt that placed it ended has no result, so the same words place a new one. Every other
// earlier sub-job is handed back as before (FG49, FG58).
func TestASubJobThatEndedWithItsAttemptIsPlacedAnew(t *testing.T) {
	placed := func(id core.OrderID) string {
		return StoredResult(port.ToolResult{Status: port.ToolOK, Body: []byte{'j', '0' + id[0]}, WaitFor: id})
	}
	gone := runstate.OrderRow{State: core.OrderCancelled, PlacerEnded: true}
	alone := runstate.OrderRow{State: core.OrderDone}
	for name, c := range map[string]struct {
		orders map[core.OrderID]runstate.OrderRow
		rows   int
		args   string
		want   string
	}{
		"cancelled with the attempt":       {map[core.OrderID]runstate.OrderRow{{1}: gone}, 1, first, "c1:ok"},
		"the same in other words":          {map[core.OrderID]runstate.OrderRow{{1}: gone}, 1, second, "c1:ok"},
		"both attempts before":             {map[core.OrderID]runstate.OrderRow{{1}: gone, {2}: gone}, 2, first, "c1:ok"},
		"the attempt after placed it anew": {map[core.OrderID]runstate.OrderRow{{1}: gone, {2}: alone}, 2, first, "c1:=j2"},
		"done":                             {map[core.OrderID]runstate.OrderRow{{1}: alone}, 1, first, "c1:=j1"},
		"done after the attempt had ended": {map[core.OrderID]runstate.OrderRow{{1}: {State: core.OrderDone, PlacerEnded: true}}, 1, first, "c1:=j1"},
		"not finished":                     {map[core.OrderID]runstate.OrderRow{{1}: {State: core.OrderNotFinished, PlacerEnded: true}}, 1, first, "c1:=j1"},
		"cancelled by a person":            {map[core.OrderID]runstate.OrderRow{{1}: {State: core.OrderCancelled}}, 1, first, "c1:=j1"},
		"not found":                        {nil, 1, first, "c1:=j1"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, earlierTools())
			b.orders = c.orders
			var rows []runstate.ChangeRow
			for n := 1; n <= c.rows; n++ {
				rows = append(rows, earlierRow(6+n, "set", "a", first, inside, core.ChangeDone, placed(core.OrderID{byte(n)})))
			}
			out, err := b.run1(rows, call(1, "set", c.args))
			wantOutcome(t, out, err, Continue, 0, c.want)
		})
	}

	b := newBench(t, earlierTools())
	b.orderErr = errors.New("the store is away")
	out, err := b.run1([]runstate.ChangeRow{earlierRow(7, "set", "a", first, inside, core.ChangeDone, placed(core.OrderID{1}))}, call(1, "set", first))
	if err == nil && out.Verdict == Continue || b.count("start") > 0 {
		t.Errorf("nobody knows what became of the sub-job, and the call ran: %s %v, %s", out.Verdict, err, b.trace())
	}
}

// A person said to go on about a change of the attempt before whose result is lost. The call gets that answer: the owner of
// the key is not asked and nothing is made (FG33, FG58).
func TestALostResultThatAPersonAnswered(t *testing.T) {
	b := newBench(t, earlierTools())
	closedWith(b, port.CloseUnknown)
	row := earlierRow(7, "set", "a", first, inside, core.ChangeDone, "")
	row.ResultLost, row.ByPerson = true, true
	out, err := b.run1([]runstate.ChangeRow{row}, call(1, "set", first))
	wantOutcome(t, out, err, Continue, 0, "c1:="+render("engine/change_result_lost.txt", "name", "set"))
	if len(out.Results) == 1 && out.Results[0].Result.Status != port.ToolUnknown {
		t.Errorf("the status is %d, want unknown", out.Results[0].Result.Status)
	}
	if n := b.count("close") + b.count("start"); n != 0 {
		t.Errorf("the owner was asked or the call was made: %s", b.trace())
	}
}
