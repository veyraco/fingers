package toolcall

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

var errTaken = errors.New("the right was taken away")

// takenAfter makes Start say no from the moment this is in the log, and returns the calls that it was asked for.
func (b *bench) takenAfter(event string) *[]string {
	asked := &[]string{}
	b.deps.Start = func(_ context.Context, p Planned) error {
		*asked = append(*asked, p.Call.ProviderID)
		if slices.Contains(b.log, event) {
			return errTaken
		}
		return nil
	}
	return asked
}

// A no that comes after the check holds a call back: it is not sent, its row stays as planned, and it did not use its yes (AD21).
func TestANoAtTheStartKeepsTheYes(t *testing.T) {
	for name, tool := range map[string]stub{"a change": {effect: keyed, ask: true}, "a reading call": {ask: true}} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, map[string]stub{"pay": tool})
			b.takenAfter("check c1")
			var outs [3]Outcome
			var errs [3]error
			sent, settled := 0, 0
			b.play(func() {
				b.deps.Approve(core.DigestOf("pay", []byte(`{}`)))
				outs[0], errs[0] = b.answer(nil, call(1, "pay", `{}`), call(2, "pay", `{}`))
				sent, settled = b.count("start"), b.count("settle")
				b.deps.Start = nil
				outs[1], errs[1] = b.answer(nil, call(1, "pay", `{}`))
				outs[2], errs[2] = b.answer(nil, call(2, "pay", `{}`))
			})
			if !errors.Is(errs[0], errTaken) || len(outs[0].Results) != 0 || sent != 0 || settled != 0 {
				t.Errorf("got %v and %s; %d calls were sent and %d rows settled: %s", errs[0], bodies(outs[0]), sent, settled, b.trace())
			}
			wantOutcome(t, outs[1], errs[1], Continue, 0, "c1:ok")
			wantOutcome(t, outs[2], errs[2], NeedApproval, 0, "")
		})
	}
}

// Each reading call is asked for at its own start. After a no none starts any more, not even when a place gets free later; those
// that run go to their end and keep their results.
func TestANoWhileReadsWait(t *testing.T) {
	b := newBench(t, map[string]stub{
		"read": {takes: time.Second}, "slow": {takes: 5 * time.Second}, "set": {effect: keyed},
	})
	b.deps.Limits.ParallelReads = 2
	asked := b.takenAfter("end c1")
	out, err := b.run1(nil, call(1, "read", `{}`), call(2, "slow", `{}`), call(3, "read", `{"n":3}`), call(4, "read", `{"n":4}`), call(5, "set", `{}`))
	if !errors.Is(err, errTaken) || bodies(out) != "c1:ok | c2:ok" {
		t.Errorf("got %v and %s", err, bodies(out))
	}
	if !slices.Equal(*asked, []string{"c1", "c2", "c3"}) || b.count("start") != 2 || b.count("check c5") != 0 {
		t.Errorf("asked for %v: %s", *asked, b.trace())
	}
}

// Between the check of a payment and its start the owner of an earlier one is asked. A no that comes meanwhile holds it back.
func TestANoWhileAPaymentIsClosed(t *testing.T) {
	row := with(paid(7, "shop"), func(r *runstate.ChangeRow) { r.State, r.ResultRef = core.ChangePlanned, "" })
	b := newBench(t, payTools())
	closedWith(b, port.CloseRefused)
	b.takenAfter("close c7")
	out, err := b.run1([]runstate.ChangeRow{row}, call(1, "pay", toWhom("baker")))
	if !errors.Is(err, errTaken) || len(out.Results) != 0 || b.count("close c7") != 1 || b.count("start")+b.count("settle c1") != 0 {
		t.Errorf("got %v and %s: %s", err, bodies(out), b.trace())
	}
}

// A call that gets the result of an earlier change does not start, so nobody is asked for it.
func TestAReusedResultIsNoStart(t *testing.T) {
	b := newBench(t, earlierTools())
	closedWith(b, port.CloseDone)
	asked := b.takenAfter("close c7")
	rows := []runstate.ChangeRow{earlierRow(7, "set", "a", first, inside, core.ChangeDone, "")}
	out, err := b.run1(rows, call(1, "set", first))
	wantOutcome(t, out, err, Continue, 0, "c1:=made before")
	if len(*asked) != 0 {
		t.Errorf("asked for %v", *asked)
	}
}
