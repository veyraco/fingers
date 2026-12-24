package toolcall

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

const keyed = core.EffectRepeatableWithKey

func TestVerdictNames(t *testing.T) {
	want := []string{"verdict(0)", "continue", "need_approval", "repeat_stop", "fenced", "unknown_change", "stopped", "verdict(7)"}
	for i, name := range want {
		if got := Verdict(i).String(); got != name {
			t.Errorf("%d is %q, want %q", i, got, name)
		}
	}
}

// Everything is planned first; the answer and the rows are written before anything starts; groups follow each other; a
// group is checked before its first call starts, and a change runs alone.
func TestOrderOfAnAnswer(t *testing.T) {
	b := newBench(t, map[string]stub{"read": {takes: time.Second}, "set": {effect: keyed, takes: time.Second}})
	b.deps.Limits.ParallelReads = 1
	out, err := b.run1(nil, call(1, "read", `{"n":1}`), call(2, "read", `{"n":2}`), call(3, "set", `{"n":3}`),
		call(4, "set", `{"n":4}`), call(5, "none", `{}`), call(6, "read", `{"n":6}`))
	wantOutcome(t, out, err, Continue, 0, "c1:ok | c2:ok | c3:ok | c4:ok | c5:!Tool none not found | c6:ok")
	b.wantTrace("plan c1, plan c2, plan c3, plan c4, plan c6, write c1 c2 c3 c4 c6, rows c3 c4, " +
		"check c1, check c2, start c1, end c1, start c2, end c2, check c3, start c3, end c3, settle c3 done, " +
		"check c4, start c4, end c4, settle c4 done, check c6, start c6, end c6")
}

func TestReadsRunTogetherUpToTheLimit(t *testing.T) {
	b := newBench(t, map[string]stub{"read": {takes: time.Second}, "set": {effect: keyed, takes: time.Second}})
	var calls []port.ToolCall
	for n := 1; n <= 25; n++ {
		calls = append(calls, call(n, "read", fmt.Sprintf(`{"n":%d}`, n)))
	}
	calls = append(calls, call(26, "set", `{}`), call(27, "read", `{}`))
	var took time.Duration
	var out Outcome
	var err error
	b.play(func() {
		from := b.deps.RT.Steady()
		out, err = b.answer(nil, calls...)
		took = b.deps.RT.Steady() - from
	})
	if err != nil || out.Verdict != Continue || len(out.Results) != 27 {
		t.Fatalf("%+v %v", out, err)
	}
	if b.most != 10 {
		t.Errorf("%d calls ran at the same time, want 10", b.most)
	}
	if took != 7*time.Second { // both writes 2, reads 3, the change 1, the last read 1
		t.Errorf("the answer took %s", took)
	}
	for i, r := range out.Results {
		if r.Call.Number != uint16(i+1) {
			t.Fatalf("result %d is of call %d", i, r.Call.Number)
		}
	}
}

// Six changing calls: one write of six rows and six settles, below the bound of 14 state writes.
func TestStateWritesOfSixChanges(t *testing.T) {
	b := newBench(t, map[string]stub{"set": {effect: keyed}})
	var calls []port.ToolCall
	for n := 1; n <= 6; n++ {
		calls = append(calls, call(n, "set", fmt.Sprintf(`{"n":%d}`, n)))
	}
	if out, err := b.run1(nil, calls...); err != nil || out.Verdict != Continue {
		t.Fatalf("%+v %v", out, err)
	}
	if b.count("rows") != 1 || b.count("settle") != 6 {
		t.Errorf("%d writes of rows and %d settles", b.count("rows"), b.count("settle"))
	}
}

func TestRefusals(t *testing.T) {
	for _, endRun := range []bool{true, false} {
		b := newBench(t, map[string]stub{"read": {}, "set": {effect: keyed}})
		b.deps.Limits.ParallelReads = 1
		b.refuse["c2"], b.refuse["c4"], b.endRun = "not this one", "nor this", endRun
		out, err := b.run1(nil, call(1, "read", `{}`), call(2, "read", `{"n":2}`), call(3, "read", `{"n":3}`), call(4, "set", `{}`), call(5, "set", `{"n":5}`))
		wantOutcome(t, out, err, Continue, 0, "c1:ok | c2:!not this one | c3:ok | c4:!nor this | c5:ok")
		b.wantTrace("plan c1, plan c2, plan c3, plan c4, plan c5, write c1 c2 c3 c4 c5, rows c4 c5, " +
			"check c1, check c2, check c3, start c1, end c1, start c3, end c3, " +
			"check c4, settle c4 refused, check c5, start c5, end c5, settle c5 done")
		for i, r := range out.Results {
			if want := endRun && (i == 1 || i == 3); r.Result.EndRun != want {
				t.Errorf("endRun %v: %s has EndRun %v", endRun, r.Call.ProviderID, r.Result.EndRun)
			}
		}
	}
}

func TestStopDuringTheChecks(t *testing.T) {
	b := newBench(t, map[string]stub{"read": {}, "set": {effect: keyed}})
	b.stopAfter = "check c2"
	out, err := b.run1(nil, call(1, "read", `{}`), call(2, "read", `{}`), call(3, "read", `{}`), call(4, "set", `{}`))
	wantOutcome(t, out, err, Stopped, 0, "")
	b.wantTrace("plan c1, plan c2, plan c3, plan c4, write c1 c2 c3 c4, rows c4, check c1, check c2")
}

// A stop that arrives while a call is refused wins: the call has no result, so nothing asks the run to end, and its row
// stays as planned (GR664). Earlier refusals stay.
func TestStopDuringARefusal(t *testing.T) {
	b := newBench(t, map[string]stub{"set": {effect: keyed}})
	b.refuse["c1"], b.endRun, b.stopAfter = "no", true, "check c1"
	out, err := b.run1(nil, call(1, "set", `{}`))
	wantOutcome(t, out, err, Stopped, 0, "")
	b.wantTrace("plan c1, write c1, rows c1, check c1")

	b = newBench(t, map[string]stub{"read": {}})
	b.refuse["c1"], b.refuse["c2"], b.endRun, b.stopAfter = "no", "nor this", true, "check c2"
	out, err = b.run1(nil, call(1, "read", `{}`), call(2, "read", `{"n":2}`))
	wantOutcome(t, out, err, Stopped, 1, "c1:!no")
	b.wantTrace("plan c1, plan c2, write c1 c2, check c1, check c2")
}

func TestStopAfterTheLastCheck(t *testing.T) {
	b := newBench(t, map[string]stub{"read": {}})
	b.stopAfter = "check c2"
	out, err := b.run1(nil, call(1, "read", `{}`), call(2, "read", `{}`))
	wantOutcome(t, out, err, Stopped, 0, "")
	if b.count("start") > 0 {
		t.Error("a call started after the stop")
	}
}

// A call that waits for a free place does not start after a stop; the calls that run end and keep their results.
func TestStopWhileReadsWait(t *testing.T) {
	b := newBench(t, map[string]stub{"read": {takes: time.Second}, "slow": {takes: 5 * time.Second}})
	b.deps.Limits.ParallelReads = 2
	b.stopAfter = "end c1"
	out, err := b.run1(nil, call(1, "read", `{}`), call(2, "slow", `{}`), call(3, "read", `{"n":3}`), call(4, "none", `{}`), call(5, "read", `{"n":5}`))
	wantOutcome(t, out, err, Stopped, 2, "c1:ok | c2:ok | c4:!Tool none not found")
}

func TestStopAfterAChange(t *testing.T) {
	b := newBench(t, map[string]stub{"set": {effect: keyed}})
	b.stopAfter = "start c1"
	out, err := b.run1(nil, call(1, "set", `{}`), call(2, "set", `{"n":2}`))
	wantOutcome(t, out, err, Stopped, 1, "c1:ok")
	b.wantTrace("plan c1, plan c2, write c1 c2, rows c1 c2, check c1, start c1, end c1, settle c1 done")
}

func TestWithoutCheckAndStopEveryCallRuns(t *testing.T) {
	b := newBench(t, map[string]stub{"read": {}, "set": {effect: keyed}})
	b.deps.Check, b.deps.Stopped = nil, nil
	out, err := b.run1(nil, call(1, "set", `{}`), call(2, "read", `{}`))
	wantOutcome(t, out, err, Continue, 0, "c1:ok | c2:ok")
}

// An error of the check ends the schedule. The row of the call that did not start stays as planned.
func TestAnErrorOfTheCheckIsReturned(t *testing.T) {
	b := newBench(t, map[string]stub{"read": {}, "set": {effect: keyed}})
	lost := errors.New("the lease is lost")
	b.checkErr["c2"] = lost
	out, err := b.run1(nil, call(1, "read", `{}`), call(2, "set", `{}`), call(3, "read", `{}`))
	if !errors.Is(err, lost) || bodies(out) != "c1:ok" {
		t.Errorf("got %v and %s", err, bodies(out))
	}
	if b.count("settle")+b.count("start c2")+b.count("check c3") > 0 {
		t.Errorf("the schedule went on: %s", b.trace())
	}
}

// A check that fails because the stop ended the context means the stop. Without a stop, and while the context lives, its
// error is returned: a lost lease must not look like a stop (GR664).
func TestAFailedCheckInAContextThatEnded(t *testing.T) {
	lost := errors.New("the lease is lost")
	run := func(t *testing.T, failing string, stop, end bool, calls ...port.ToolCall) (*bench, Outcome, error) {
		b := newBench(t, map[string]stub{"read": {}, "set": {effect: keyed}})
		b.checkErr[failing] = lost
		if stop {
			b.stopAfter = "check " + failing
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		check := b.deps.Check
		b.deps.Check = func(ctx context.Context, p Planned) (string, bool, error) {
			refusal, endRun, err := check(ctx, p)
			if err != nil && end {
				cancel()
			}
			return refusal, endRun, err
		}
		var out Outcome
		var err error
		b.play(func() { out, err = b.deps.Run(ctx, b.rc, b.fence, 1, calls, nil) })
		return b, out, err
	}
	t.Run("a stop and an ended context", func(t *testing.T) {
		b, out, err := run(t, "c1", true, true, call(1, "set", `{}`))
		wantOutcome(t, out, err, Stopped, 0, "")
		b.wantTrace("plan c1, write c1, rows c1, check c1")
	})
	t.Run("the second of two reading calls", func(t *testing.T) {
		b, out, err := run(t, "c2", true, true, call(1, "read", `{}`), call(2, "read", `{"n":2}`))
		wantOutcome(t, out, err, Stopped, 0, "")
		b.wantTrace("plan c1, plan c2, write c1 c2, check c1, check c2")
	})
	t.Run("an ended context without a stop", func(t *testing.T) {
		b, out, err := run(t, "c1", false, true, call(1, "set", `{}`))
		if !errors.Is(err, lost) || out.Verdict == Stopped || b.count("settle")+b.count("start") > 0 {
			t.Errorf("got %v and %+v: %s", err, out, b.trace())
		}
	})
	t.Run("a lost lease in a living context", func(t *testing.T) {
		for _, stop := range []bool{false, true} {
			b, out, err := run(t, "c1", stop, false, call(1, "set", `{}`))
			if !errors.Is(err, lost) || out.Verdict == Stopped || b.count("settle")+b.count("start") > 0 {
				t.Errorf("stop %v: got %v and %+v: %s", stop, err, out, b.trace())
			}
		}
	})
}

func TestErrorsOfTheWritesEndTheAnswer(t *testing.T) {
	broken := errors.New("broken")
	for name, spoil := range map[string]func(*bench){
		"the answer":  func(b *bench) { b.deps.WriteAnswer = func(context.Context, []Planned) error { return broken } },
		"the rows":    func(b *bench) { b.planErr = broken },
		"the settles": func(b *bench) { b.settleErr = broken },
	} {
		b := newBench(t, map[string]stub{"set": {effect: keyed}})
		spoil(b)
		out, err := b.run1(nil, call(1, "set", `{}`), call(2, "set", `{"n":2}`))
		if !errors.Is(err, broken) || b.count("start c2") > 0 || name != "the settles" && b.count("start") > 0 {
			t.Errorf("%s: %v, %+v, %s", name, err, out, b.trace())
		}
	}
}

func TestAFencedCopyStartsNothing(t *testing.T) {
	b := newBench(t, map[string]stub{"read": {}, "set": {effect: keyed}})
	b.planErr = fmt.Errorf("lost: %w", runstate.ErrFenced)
	out, err := b.run1(nil, call(1, "read", `{}`), call(2, "set", `{}`))
	wantOutcome(t, out, err, Fenced, 1, "")
	if b.count("start") > 0 {
		t.Error("a fenced copy started a call")
	}

	b = newBench(t, map[string]stub{"set": {effect: keyed}})
	b.settleErr = runstate.ErrFenced
	out, err = b.run1(nil, call(1, "set", `{}`), call(2, "set", `{"n":2}`))
	wantOutcome(t, out, err, Fenced, 0, "c1:ok")
	if b.count("start c2") > 0 {
		t.Error("a fenced copy went on")
	}
}

func TestApproval(t *testing.T) {
	b := newBench(t, map[string]stub{"read": {}, "pay": {effect: keyed, ask: true}})
	calls := []port.ToolCall{call(1, "read", `{}`), call(2, "pay", `{}`), call(3, "read", `{"n":3}`)}
	var first, second Outcome
	var err1, err2 error
	b.play(func() {
		if first, err1 = b.answer(nil, calls...); err1 != nil {
			return
		}
		key := core.ToolKey{Org: b.rc.Org, Run: b.rc.Run, Epoch: 5, Turn: 1, Call: 2}
		digest := core.DigestOf("pay", []byte(`{}`))
		b.rows[key] = runstate.ChangeRow{Key: key, Digest: digest, State: core.ChangePlanned}
		b.deps.Approve(digest)
		second, err2 = b.answer(nil, calls[1:]...)
	})
	wantOutcome(t, first, err1, NeedApproval, 1, "c1:ok")
	wantOutcome(t, second, err2, Continue, 0, "c2:ok | c3:ok")
	if b.count("start c2") != 1 {
		t.Error(b.trace())
	}
}

// One yes covers one call: a second equal call asks again, in the same answer and later.
func TestOneYesCoversOneCall(t *testing.T) {
	for name, tool := range map[string]stub{"a change": {effect: keyed, ask: true}, "a reading call": {ask: true}} {
		b := newBench(t, map[string]stub{"pay": tool})
		b.deps.Limits.RepeatWarning = 4 // three equal calls are no subject of this test
		calls := []port.ToolCall{call(1, "pay", `{}`), call(2, "pay", `{}`), call(3, "pay", `{}`)}
		digest := core.DigestOf("pay", []byte(`{}`))
		var outs [3]Outcome
		var errs [3]error
		b.play(func() {
			b.deps.Approve(digest)
			outs[0], errs[0] = b.answer(nil, calls...)
			outs[1], errs[1] = b.answer(nil, calls[1:]...)
			b.deps.Approve(digest, digest)
			outs[2], errs[2] = b.answer(nil, calls[1:]...)
		})
		t.Log(name)
		wantOutcome(t, outs[0], errs[0], NeedApproval, 1, "c1:ok")
		wantOutcome(t, outs[1], errs[1], NeedApproval, 0, "")
		wantOutcome(t, outs[2], errs[2], Continue, 0, "c2:ok | c3:ok")
		if b.count("start") != 3 {
			t.Error(b.trace())
		}
	}
}

// A call that a stop held back did not use its yes.
func TestAStopKeepsTheYes(t *testing.T) {
	b := newBench(t, map[string]stub{"pay": {effect: keyed, ask: true}})
	b.stopAfter = "check c1"
	var outs [2]Outcome
	var errs [2]error
	b.play(func() {
		b.deps.Approve(core.DigestOf("pay", []byte(`{}`)))
		outs[0], errs[0] = b.answer(nil, call(1, "pay", `{}`))
		b.stopAfter = ""
		outs[1], errs[1] = b.answer(nil, call(1, "pay", `{}`))
	})
	wantOutcome(t, outs[0], errs[0], Stopped, 0, "")
	wantOutcome(t, outs[1], errs[1], Continue, 0, "c1:ok")
}

// A call that a hook refuses never asks a person.
func TestCheckComesBeforeApproval(t *testing.T) {
	b := newBench(t, map[string]stub{"pay": {effect: keyed, ask: true}})
	b.refuse["c1"] = "no"
	out, err := b.run1(nil, call(1, "pay", `{}`))
	wantOutcome(t, out, err, Continue, 0, "c1:!no")
}

// A key that already has a row with other arguments runs nothing.
func TestARowOfAnotherCall(t *testing.T) {
	b := newBench(t, map[string]stub{"set": {effect: keyed}})
	key := core.ToolKey{Org: b.rc.Org, Run: b.rc.Run, Epoch: 5, Turn: 1, Call: 1}
	b.rows[key] = runstate.ChangeRow{Key: key, Digest: core.Digest{1}, State: core.ChangeDone}
	out, err := b.run1(nil, call(1, "set", `{}`))
	wantOutcome(t, out, err, Continue, 0, "c1:!Tool set failed: internal error.")
	if b.count("start") > 0 {
		t.Error("the call ran")
	}
}

// What a lost or odd answer of a changing call means. The call is never sent twice.
func TestLostAnswers(t *testing.T) {
	broken := errors.New("private words of the network")
	status := func(s port.ToolStatus) func(string) (port.ToolResult, error) {
		return func(string) (port.ToolResult, error) { return port.ToolResult{Status: s}, nil }
	}
	fails := func(string) (port.ToolResult, error) { return port.ToolResult{}, broken }
	outcome := func(s port.CloseState) func(core.ToolKey) (port.CloseOutcome, error) {
		return func(core.ToolKey) (port.CloseOutcome, error) {
			return port.CloseOutcome{State: s, Result: ok("made")}, nil
		}
	}
	noAnswer := func(core.ToolKey) (port.CloseOutcome, error) { return port.CloseOutcome{}, broken }
	const failed, internal = "c1:!Tool set failed: the tool service did not answer.", "c1:!Tool set failed: internal error."
	mayHaveRun := "c1:!" + texts.Get("engine/sandbox_result_unknown.txt")
	for name, c := range map[string]struct {
		tool    stub
		close   func(core.ToolKey) (port.CloseOutcome, error)
		verdict Verdict
		results string
		asked   int
		state   string
	}{
		"done":            {stub{effect: keyed, do: fails}, outcome(port.CloseDone), Continue, "c1:made", 1, "done"},
		"refused":         {stub{effect: keyed, do: fails}, outcome(port.CloseRefused), Continue, failed, 1, "refused"},
		"unknown":         {stub{effect: keyed, do: fails}, outcome(port.CloseUnknown), UnknownChange, "", 1, "unknown"},
		"nobody answers":  {stub{effect: keyed, do: fails}, noAnswer, UnknownChange, "", 3, "unknown"},
		"repeatable":      {stub{effect: core.EffectRepeatable, do: fails}, noAnswer, Continue, failed, 3, "unknown"},
		"expired":         {stub{effect: keyed, do: status(port.ToolKeyExpired)}, outcome(port.CloseDone), Continue, "c1:made", 1, "done"},
		"no status":       {stub{effect: keyed, do: status(0)}, outcome(port.CloseRefused), Continue, failed, 1, "refused"},
		"outside silence": {stub{effect: keyed, do: status(port.ToolUnknown)}, nil, UnknownChange, "", 0, "unknown"},
		"other digest":    {stub{effect: keyed, do: status(port.ToolDigestMismatch)}, nil, Continue, internal, 0, "refused"},
		"closed key":      {stub{effect: keyed, do: status(port.ToolKeyClosed)}, nil, Continue, internal, 0, "refused"},
		"sandbox":         {stub{effect: keyed, sandbox: true, do: fails}, nil, Continue, mayHaveRun, 0, "unknown"},
		"sandbox silence": {stub{effect: keyed, sandbox: true, do: status(port.ToolUnknown)}, nil, Continue, mayHaveRun, 0, "unknown"},
		"sandbox again":   {stub{effect: core.EffectRepeatable, sandbox: true, do: fails}, nil, Continue, failed, 0, "unknown"},
		"sandbox digest":  {stub{effect: keyed, sandbox: true, do: status(port.ToolDigestMismatch)}, nil, Continue, internal, 0, "refused"},
		"error of tool": {stub{effect: keyed, do: func(string) (port.ToolResult, error) {
			return port.ToolResult{Status: port.ToolError, Body: []byte("no such row"), Label: port.LabelInside}, nil
		}}, nil, Continue, "c1:!no such row", 0, "done"},
	} {
		b := newBench(t, map[string]stub{"set": c.tool})
		b.closed = c.close
		out, err := b.run1(nil, call(1, "set", `{}`))
		if err != nil || out.Verdict != c.verdict || bodies(out) != c.results {
			t.Errorf("%s: %s with %q (%v), want %s with %q", name, out.Verdict, bodies(out), err, c.verdict, c.results)
		}
		if b.count("start") != 1 || b.count("close") != c.asked || b.count("settle c1 "+c.state) != 1 || b.count("settle") != 1 {
			t.Errorf("%s: %s", name, b.trace())
		}
		for _, r := range out.Results {
			if strings.Contains(string(r.Result.Body), "private") {
				t.Errorf("%s: the model reads the cause", name)
			}
			told := c.results == failed && name != "no status" || name == "sandbox"
			if told && !strings.Contains(string(r.Result.Details), "private words") {
				t.Errorf("%s: the details are %q", name, r.Result.Details)
			}
		}
	}
}

// A command of the sandbox that an older epoch planned is sent under its first key: there its result is found when it ran
// already, and it has no second row (FG59). Everything else gets a key of this epoch.
func TestACommandKeepsItsFirstKey(t *testing.T) {
	const args = `{}`
	own := func(call uint16, epoch core.Epoch, tool string) runstate.ChangeRow {
		return runstate.ChangeRow{
			Key: core.ToolKey{Org: core.OrgID{1}, Run: core.RunID{2}, Epoch: epoch, Turn: 1, Call: call}, Run: core.RunID{2}, Tool: tool,
			Digest: core.DigestOf(tool, []byte(args)), Effect: keyed, State: core.ChangePlanned, Sandbox: tool == "bash" || tool == "look",
		}
	}
	other := own(1, 1, "bash")
	other.Key.Run, other.Run = core.RunID{9}, core.RunID{9}
	turn := own(1, 1, "bash")
	turn.Key.Turn = 2
	digest := own(1, 1, "bash")
	digest.Digest = core.Digest{1}
	for name, c := range map[string]struct {
		tool  string
		rows  []runstate.ChangeRow
		epoch core.Epoch
	}{
		"planned before":       {"bash", []runstate.ChangeRow{own(1, 4, "bash"), own(1, 3, "bash")}, 3},
		"never planned":        {"bash", nil, 5},
		"another call":         {"bash", []runstate.ChangeRow{own(2, 3, "bash")}, 5},
		"another turn":         {"bash", []runstate.ChangeRow{turn}, 5},
		"other arguments":      {"bash", []runstate.ChangeRow{digest}, 5},
		"another run":          {"bash", []runstate.ChangeRow{other}, 5},
		"not in the sandbox":   {"set", []runstate.ChangeRow{own(1, 3, "set")}, 5},
		"reads in the sandbox": {"look", []runstate.ChangeRow{own(1, 3, "look")}, 5},
	} {
		b := newBench(t, map[string]stub{"bash": {effect: keyed, sandbox: true}, "set": {effect: keyed}, "look": {sandbox: true}})
		for _, row := range c.rows {
			b.rows[row.Key] = row
		}
		out, err := b.run1(c.rows, call(1, c.tool, args))
		wantOutcome(t, out, err, Continue, 0, "c1:ok")
		if len(b.keys) != 1 || b.keys[0].Epoch != c.epoch {
			t.Errorf("%s: sent under %v, want epoch %d", name, b.keys, c.epoch)
		}
	}
}

// A command whose first copy is unknown for good is not run again, unless a second run does no harm. One whose row is done is sent
// again for its result only: when the broker does not give it, the row keeps what it says, the model is told, and the run goes on.
func TestAnUnknownCommandOfTheSandbox(t *testing.T) {
	status := func(s port.ToolStatus) func(string) (port.ToolResult, error) {
		return func(string) (port.ToolResult, error) { return port.ToolResult{Status: s}, nil }
	}
	silent := func(string) (port.ToolResult, error) { return port.ToolResult{}, errors.New("nobody answers") }
	mayHaveRun := "c1:!" + texts.Get("engine/sandbox_result_unknown.txt")
	const failed, internal = "c1:!Tool bash failed: the tool service did not answer.", "c1:!Tool bash failed: internal error."
	const again, unknown, done = core.EffectRepeatable, core.ChangeUnknown, core.ChangeDone
	for name, c := range map[string]struct {
		effect core.EffectKind
		row    core.ChangeState
		do     func(string) (port.ToolResult, error)
		want   string
		starts int
		end    core.ChangeState
	}{
		"unknown":                      {keyed, unknown, nil, mayHaveRun, 0, unknown},
		"unknown, and harmless":        {again, unknown, nil, "c1:ok", 1, done},
		"done":                         {keyed, done, nil, "c1:ok", 1, done},
		"done, and no answer":          {keyed, done, silent, mayHaveRun, 1, done},
		"done, and nobody knows":       {keyed, done, status(port.ToolUnknown), mayHaveRun, 1, done},
		"done, and another command":    {keyed, done, status(port.ToolDigestMismatch), internal, 1, done},
		"done, and a closed key":       {keyed, done, status(port.ToolKeyClosed), internal, 1, done},
		"done, harmless and no answer": {again, done, silent, failed, 1, done},
	} {
		b := newBench(t, map[string]stub{"bash": {effect: c.effect, sandbox: true, do: c.do}})
		key := core.ToolKey{Org: b.rc.Org, Run: b.rc.Run, Epoch: 3, Turn: 1, Call: 1}
		row := runstate.ChangeRow{
			Key: key, Run: b.rc.Run, Tool: "bash", Digest: core.DigestOf("bash", []byte(`{}`)), Effect: c.effect, State: c.row, Sandbox: true,
		}
		b.rows[key] = row
		out, err := b.run1([]runstate.ChangeRow{row}, call(1, "bash", `{}`))
		t.Log(name)
		wantOutcome(t, out, err, Continue, 0, c.want)
		if got := b.state(key); got != c.end || b.count("start") != c.starts {
			t.Errorf("%s: the row is %s, want %s: %s", name, got, c.end, b.trace())
		}
	}
}

// A refused command did not run. But when an older epoch planned it, the copy of that time may have sent it, and nobody knows.
func TestARefusedCommandOfTheSandbox(t *testing.T) {
	for epoch, want := range map[core.Epoch]core.ChangeState{3: core.ChangeUnknown, 5: core.ChangeRefused} {
		b := newBench(t, map[string]stub{"bash": {effect: keyed, sandbox: true}})
		b.refuse["c1"] = "not this one"
		key := core.ToolKey{Org: b.rc.Org, Run: b.rc.Run, Epoch: epoch, Turn: 1, Call: 1}
		row := runstate.ChangeRow{
			Key: key, Run: b.rc.Run, Tool: "bash", Digest: core.DigestOf("bash", []byte(`{}`)), Effect: keyed, State: core.ChangePlanned, Sandbox: true,
		}
		b.rows[key] = row
		out, err := b.run1([]runstate.ChangeRow{row}, call(1, "bash", `{}`))
		wantOutcome(t, out, err, Continue, 0, "c1:!not this one")
		if got := b.state(key); got != want || b.count("start") > 0 {
			t.Errorf("planned in epoch %d: the row is %s, want %s: %s", epoch, got, want, b.trace())
		}
	}
}

// What the run has read goes with the rows, so that a sub-job finds it at its order (FG51). A sandbox cannot make a run wait.
func TestTheRowsCarryTheFlags(t *testing.T) {
	waits := func(string) (port.ToolResult, error) {
		return port.ToolResult{Status: port.ToolOK, Body: []byte("ok"), Label: port.LabelInside, WaitFor: core.OrderID{7}}, nil
	}
	b := newBench(t, map[string]stub{"set": {effect: keyed, do: waits}, "bash": {effect: keyed, sandbox: true, do: waits}})
	b.deps.Flags = func() runstate.Flags { return runstate.Flags{PrivateRead: true, Hosts: []string{"a.example"}} }
	out, err := b.run1(nil, call(1, "set", `{}`), call(2, "bash", `{}`))
	wantOutcome(t, out, err, Continue, 0, "c1:ok | c2:ok")
	if len(b.flags) == 0 || !b.flags[0].PrivateRead || !slices.Equal(b.flags[0].Hosts, []string{"a.example"}) {
		t.Errorf("the rows came with %+v", b.flags)
	}
	if out.Results[0].Result.WaitFor != (core.OrderID{7}) || !out.Results[1].Result.WaitFor.IsZero() {
		t.Errorf("the run waits for %s and %s", out.Results[0].Result.WaitFor, out.Results[1].Result.WaitFor)
	}
}

// What a call of an answer has read is written once more before the next change of the answer starts: a sub-job that the
// change places never starts with fewer flags than its order has (FG51).
func TestTheFlagsAreWrittenAgainBeforeAChange(t *testing.T) {
	reads := func(string) (port.ToolResult, error) {
		return port.ToolResult{Status: port.ToolOK, Body: []byte("x"), Label: port.LabelInside, Private: true, Hosts: []string{"a.example"}}, nil
	}
	b := newBench(t, map[string]stub{"set": {effect: keyed}, "look": {do: reads}})
	out, err := b.run1(nil, call(1, "set", `{"id":1}`), call(2, "look", `{}`), call(3, "set", `{"id":2}`), call(4, "set", `{"id":3}`))
	wantOutcome(t, out, err, Continue, 0, "c1:ok | c2:x | c3:ok | c4:ok")
	if len(b.flags) != 2 || b.flags[0].PrivateRead || !b.flags[1].PrivateRead || !slices.Equal(b.flags[1].Hosts, []string{"a.example"}) {
		t.Fatalf("the rows came with %+v", b.flags)
	}
	second := slices.Index(b.log, "rows c3")
	if second < 0 || second > slices.Index(b.log, "start c3") {
		t.Errorf("the flags were not there before the change started: %s", b.trace())
	}
}

func TestLostAnswerOfARead(t *testing.T) {
	b := newBench(t, map[string]stub{"read": {do: func(string) (port.ToolResult, error) { return port.ToolResult{}, errors.New("gone") }}})
	out, err := b.run1(nil, call(1, "read", `{}`))
	wantOutcome(t, out, err, Continue, 0, "c1:!Tool read failed: the tool service did not answer.")
	if b.count("close")+b.count("settle") > 0 {
		t.Error("a reading call has no key at an owner and no row")
	}
}

// When the context ends, the calls that run end without a result, and nothing is settled that nobody knows.
func TestTheContextEnds(t *testing.T) {
	for _, effect := range []core.EffectKind{core.EffectReads, keyed} {
		for _, stopped := range []bool{true, false} {
			b := newBench(t, map[string]stub{"slow": {effect: effect, takes: 10 * time.Second}})
			if stopped {
				b.stopAfter = "end c1"
			}
			var out Outcome
			var err error
			b.play(func() {
				ctx, cancel := context.WithCancel(context.Background())
				b.deps.RT.After(5*time.Second, cancel)
				out, err = b.deps.Run(ctx, b.rc, b.fence, 1, []port.ToolCall{call(1, "slow", `{}`), call(2, "slow", `{"n":2}`)}, nil)
			})
			if stopped {
				wantOutcome(t, out, err, Stopped, 0, "")
			} else if !errors.Is(err, context.Canceled) {
				t.Errorf("effect %s: the error %v", effect, err)
			}
			if b.count("settle") > 0 {
				t.Errorf("effect %s: %s", effect, b.trace())
			}
		}
	}
}

func TestRepeatedCalls(t *testing.T) {
	b := newBench(t, map[string]stub{"read": {}, "other": {}})
	same := func(n int) port.ToolCall { return call(n, "read", `{"b":1, "a":2}`) }
	const warning = "\n\n[Warning: this is call 3 in a row to read with the same arguments and the same result. Change the approach. The run stops at call 5.]"
	var outs [4]Outcome
	b.play(func() {
		for i, calls := range [][]port.ToolCall{
			{same(1), same(2), call(3, "other", `{}`), same(4)}, // another call ends the row
			{call(1, "read", `{"a":2,"b":1}`)},                  // the order of the members does not count
			{same(1)},                                           // the third
			{same(1), same(2), call(3, "other", `{}`), call(4, "none", `{}`)},
		} {
			out, err := b.answer(nil, calls...)
			if err != nil {
				t.Error(err)
			}
			outs[i] = out
		}
	})
	wantOutcome(t, outs[0], nil, Continue, 0, "c1:ok | c2:ok | c3:ok | c4:ok")
	wantOutcome(t, outs[1], nil, Continue, 0, "c1:ok")
	wantOutcome(t, outs[2], nil, Continue, 0, "c1:ok"+warning)
	wantOutcome(t, outs[3], nil, RepeatStop, 1, "c1:ok | c2:ok | c3:ok | c4:!Tool none not found")
}

// A changing call after the fifth equal one does not start, and calls that never had a plan count like the others.
func TestRepeatStopHoldsBackTheNextGroup(t *testing.T) {
	b := newBench(t, map[string]stub{"set": {effect: keyed}})
	var calls []port.ToolCall
	for n := 1; n <= 5; n++ {
		calls = append(calls, call(n, "none", `{}`))
	}
	out, err := b.run1(nil, append(calls, call(6, "set", `{}`))...)
	if err != nil || out.Verdict != RepeatStop || out.At != 4 || len(out.Results) != 5 || b.count("start") > 0 {
		t.Errorf("%+v %v, %s", out, err, b.trace())
	}
}

func TestAnotherResultEndsTheRow(t *testing.T) {
	n := 0
	b := newBench(t, map[string]stub{"poll": {do: func(string) (port.ToolResult, error) { n++; return ok(fmt.Sprint(n)), nil }}})
	b.deps.Limits.ParallelReads = 1
	var calls []port.ToolCall
	for n := 1; n <= 7; n++ {
		calls = append(calls, call(n, "poll", `{}`))
	}
	out, err := b.run1(nil, calls...)
	wantOutcome(t, out, err, Continue, 0, "c1:1 | c2:2 | c3:3 | c4:4 | c5:5 | c6:6 | c7:7")
}

func TestLabelsAndFlags(t *testing.T) {
	answer := func(r port.ToolResult) stub {
		return stub{max: 5, do: func(string) (port.ToolResult, error) { r.Status = port.ToolOK; return r, nil }}
	}
	b := newBench(t, map[string]stub{
		"inside":  answer(port.ToolResult{Label: port.LabelInside, Body: []byte("aaaéé")}),
		"private": answer(port.ToolResult{Label: port.LabelInside, Private: true, Hosts: []string{"b.example", "a.example"}}),
		"web":     answer(port.ToolResult{Hosts: []string{"a.example"}, Body: []byte("x")}),
	})
	out, err := b.run1(nil, call(1, "inside", `{}`))
	if err != nil || out.Outside || out.Private || out.Hosts != nil {
		t.Errorf("%+v %v", out, err)
	}
	if r := out.Results[0].Result; string(r.Body) != "aaaé" || !r.Truncated {
		t.Errorf("a long result was cut to %q", r.Body)
	}
	b = newBench(t, b.tools)
	out, err = b.run1(nil, call(1, "private", `{}`), call(2, "web", `{}`))
	if err != nil || !out.Outside || !out.Private || !slices.Equal(out.Hosts, []string{"a.example", "b.example"}) {
		t.Errorf("%+v %v", out, err)
	}
	if out.Results[1].Result.Label != port.LabelOutsideContent {
		t.Error("a result without a label does not count as content from outside")
	}
}

// The body of a result is cut to the size of a journal entry when the tool allows more or has no limit.
func TestAResultIsCutToAJournalEntry(t *testing.T) {
	for _, limit := range []int{0, 4 * journal.MaxEntryBytes} {
		b := newBench(t, map[string]stub{"read": {max: limit, do: func(string) (port.ToolResult, error) {
			return ok(strings.Repeat("x", journal.MaxEntryBytes+1)), nil
		}}})
		out, err := b.run1(nil, call(1, "read", `{}`))
		if err != nil || len(out.Results) != 1 {
			t.Fatalf("%s %v", out.Verdict, err)
		}
		if r := out.Results[0].Result; len(r.Body) != journal.MaxEntryBytes || !r.Truncated {
			t.Errorf("limit %d: a result of %d bytes, truncated: %v", limit, len(r.Body), r.Truncated)
		}
	}
}

// Images keep their places and get no text into them; what the owner returned is not written to.
func TestAddText(t *testing.T) {
	body := append(make([]byte, 0, 64), "body"...)
	r := port.ToolResult{Body: body}
	addText(&r, "more")
	if string(r.Body) != "body\n\nmore" || string(body[:cap(body)][4:6]) == "\n\n" {
		t.Errorf("got %q", r.Body)
	}
	parts := []dialect.ContentPart{{Kind: dialect.ContentImage}}
	r = port.ToolResult{Content: parts}
	addText(&r, "more")
	if len(r.Content) != 2 || len(parts) != 1 || string(r.Content[1].Text) != "more" || r.Body != nil {
		t.Errorf("got %+v", r)
	}
}
