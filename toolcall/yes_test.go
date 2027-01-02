package toolcall

import (
	"context"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// eachAsking runs a test with a changing and with a reading tool "pay" that needs the yes of a person, and hands it the digest of
// its call without arguments.
func eachAsking(t *testing.T, test func(t *testing.T, b *bench, pay core.Digest)) {
	for name, tool := range map[string]stub{"a change": {effect: keyed, ask: true}, "a reading call": {ask: true}} {
		t.Run(name, func(t *testing.T) {
			test(t, newBench(t, map[string]stub{"pay": tool, "read": {}}), core.DigestOf("pay", []byte(`{}`)))
		})
	}
}

// The journal counts a yes for every result, so a call that was refused uses one up here too: the copy that takes the run over must
// not know of fewer yeses than this one (GR667).
func TestARefusedCallUsesItsYes(t *testing.T) {
	eachAsking(t, func(t *testing.T, b *bench, pay core.Digest) {
		b.refuse["c1"] = "no"
		var outs [2]Outcome
		var errs [2]error
		b.play(func() {
			b.deps.Approve(pay)
			outs[0], errs[0] = b.answer(nil, call(1, "pay", `{}`))
			outs[1], errs[1] = b.answer(nil, call(2, "pay", `{}`))
		})
		wantOutcome(t, outs[0], errs[0], Continue, 0, "c1:!no")
		wantOutcome(t, outs[1], errs[1], NeedApproval, 0, "")
	})
}

// So does a call that gets the result of an earlier change.
func TestAReusedResultUsesItsYes(t *testing.T) {
	b := newBench(t, map[string]stub{"set": {effect: keyed, target: "id", ask: true}})
	closedWith(b, port.CloseDone)
	b.deps.Approve(core.DigestOf("set", []byte(first)))
	rows := []runstate.ChangeRow{earlierRow(7, "set", "a", first, inside, core.ChangeDone, "")}
	out, err := b.run1(rows, call(1, "set", first), call(2, "set", first))
	wantOutcome(t, out, err, NeedApproval, 1, "c1:=made before")
}

// A yes lets a call start before its end and never from its end on.
func TestTheEndOfAYes(t *testing.T) {
	eachAsking(t, func(t *testing.T, b *bench, pay core.Digest) {
		var outs [2]Outcome
		var errs [2]error
		b.play(func() {
			b.deps.ApproveUntil(port.Yes{Digest: pay, Until: b.deps.RT.Now()})
			outs[0], errs[0] = b.answer(nil, call(1, "pay", `{}`))
			b.deps.ApproveUntil(port.Yes{Digest: pay, Until: b.deps.RT.Now().Add(time.Minute)})
			outs[1], errs[1] = b.answer(nil, call(1, "pay", `{}`))
		})
		wantOutcome(t, outs[0], errs[0], NeedApproval, 0, "")
		wantOutcome(t, outs[1], errs[1], Continue, 0, "c1:ok")
	})
}

// The host may take long to answer about the rights. A yes that ends meanwhile does not count: the call is not sent and asks again.
func TestAYesThatEndsWhileTheCallWaits(t *testing.T) {
	eachAsking(t, func(t *testing.T, b *bench, pay core.Digest) {
		b.deps.Start = func(context.Context, Planned) error { b.deps.RT.Sleep(time.Minute); return nil }
		var outs [2]Outcome
		var errs [2]error
		sent := 0
		b.play(func() {
			b.deps.ApproveUntil(port.Yes{Digest: pay, Until: b.deps.RT.Now().Add(30 * time.Second)})
			outs[0], errs[0] = b.answer(nil, call(1, "pay", `{}`))
			sent = b.count("start")
			b.deps.Approve(pay)
			outs[1], errs[1] = b.answer(nil, call(1, "pay", `{}`))
		})
		wantOutcome(t, outs[0], errs[0], NeedApproval, 0, "")
		wantOutcome(t, outs[1], errs[1], Continue, 0, "c1:ok")
		if sent != 0 || b.count("start") != 1 {
			t.Errorf("%d calls were sent on a yes that had ended: %s", sent, b.trace())
		}
	})
}

// Of two yeses for equal calls the one that ends first is used first, so the other one still counts later.
func TestTheFirstYesToEndIsUsedFirst(t *testing.T) {
	eachAsking(t, func(t *testing.T, b *bench, pay core.Digest) {
		var outs [3]Outcome
		var errs [3]error
		b.play(func() {
			now := b.deps.RT.Now()
			b.deps.ApproveUntil(port.Yes{Digest: pay, Until: now.Add(time.Hour)}, port.Yes{Digest: pay, Until: now.Add(time.Minute)})
			outs[0], errs[0] = b.answer(nil, call(1, "pay", `{}`))
			b.deps.RT.Sleep(2 * time.Minute)
			outs[1], errs[1] = b.answer(nil, call(2, "pay", `{}`))
			outs[2], errs[2] = b.answer(nil, call(3, "pay", `{}`))
		})
		wantOutcome(t, outs[0], errs[0], Continue, 0, "c1:ok")
		wantOutcome(t, outs[1], errs[1], Continue, 0, "c2:ok")
		wantOutcome(t, outs[2], errs[2], NeedApproval, 0, "")
	})
}

// A call that needs a yes and is planned with another digest than its entry has does not start: the journal would count the yes of
// the entry for it. That one is used up, and the one for the new plan waits for the call that the model makes anew. A call that
// needs no yes runs.
func TestACallThatIsPlannedOtherwiseThanItsEntry(t *testing.T) {
	eachAsking(t, func(t *testing.T, b *bench, pay core.Digest) {
		entry := core.Digest{9}
		b.deps.Entered = func(uint16) core.Digest { return entry }
		var outs [3]Outcome
		var errs [3]error
		left := 0
		b.play(func() {
			outs[0], errs[0] = b.answer(nil, call(1, "pay", `{}`), call(2, "read", `{}`))
			b.deps.Approve(pay, entry)
			outs[1], errs[1] = b.answer(nil, call(3, "pay", `{}`), call(4, "read", `{}`))
			left = b.deps.yeses(entry)
			b.deps.Entered = nil
			outs[2], errs[2] = b.answer(nil, call(5, "pay", `{}`), call(6, "pay", `{}`))
		})
		wantOutcome(t, outs[0], errs[0], Continue, 0, "c1:!Tool pay failed: internal error. | c2:ok")
		wantOutcome(t, outs[1], errs[1], Continue, 0, "c3:!Tool pay failed: internal error. | c4:ok")
		wantOutcome(t, outs[2], errs[2], NeedApproval, 1, "c5:ok")
		if b.count("start c1")+b.count("start c3") != 0 || left != 0 {
			t.Errorf("%d yeses for the entry are left: %s", left, b.trace())
		}
		if b.tools["pay"].effect.Changes() && (b.count("settle c1 refused") != 1 || b.count("settle c3 refused") != 1) {
			t.Errorf("the rows are not refused: %s", b.trace())
		}
	})
}

// The copy before may have begun a call that has no plan any more, or that needs no yes now. Its result stands under the digest of
// the entry, so that yes is used.
func TestTheYesOfAnEntryThatCountsNoMore(t *testing.T) {
	for _, tool := range []string{"gone", "read"} {
		eachAsking(t, func(t *testing.T, b *bench, pay core.Digest) {
			b.deps.Entered = func(number uint16) core.Digest { return pay }
			var out Outcome
			var err error
			b.play(func() {
				b.deps.Approve(pay)
				out, err = b.answer(nil, call(1, tool, `{}`), call(2, "pay", `{}`))
			})
			if err != nil || out.Verdict != NeedApproval || out.At != 1 || len(out.Results) != 1 {
				t.Errorf("%s: %s at %d with %q (%v)", tool, out.Verdict, out.At, bodies(out), err)
			}
		})
	}
}

func TestUseUp(t *testing.T) {
	eachAsking(t, func(t *testing.T, b *bench, pay core.Digest) {
		b.deps.UseUp(pay) // nothing is there yet
		b.deps.Approve(pay, pay)
		b.deps.UseUp(pay, core.Digest{9})
		out, err := b.run1(nil, call(1, "pay", `{}`), call(2, "pay", `{}`))
		wantOutcome(t, out, err, NeedApproval, 1, "c1:ok")
	})
}
