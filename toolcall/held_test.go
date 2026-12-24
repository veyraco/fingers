package toolcall

import (
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// With NeedApproval the outcome says whose yes the call waits for: the rule of its plan, with a person added to it when
// another attempt changed the same outside target with other arguments, also to a call that only the host holds: the yes
// of the host never stands for that of a person (U18, S-101).
func TestWhoseYesACallWaitsFor(t *testing.T) {
	for name, c := range map[string]struct {
		tool    stub
		changed bool // an earlier attempt sent something else to the same outside target
		want    port.ApprovalNeed
	}{
		"a person":                           {tool: stub{effect: keyed, ask: true}, want: port.ApprovalAskPerson},
		"the host":                           {tool: stub{effect: keyed, holds: true}, want: port.ApprovalHostHolds},
		"both":                               {tool: stub{effect: keyed, holds: true, ask: true}, want: port.ApprovalHostHoldsAndAskPerson},
		"a reading call that the host holds": {tool: stub{holds: true}, want: port.ApprovalHostHolds},
		"a second outside change": {
			tool: stub{effect: keyed, outside: true, target: "id"}, changed: true, want: port.ApprovalAskPerson,
		},
		"a second outside change that the host holds": {
			tool: stub{effect: keyed, outside: true, target: "id", holds: true}, changed: true, want: port.ApprovalHostHoldsAndAskPerson,
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, map[string]stub{"send": c.tool})
			var rows []runstate.ChangeRow
			if c.changed {
				rows = append(rows, earlierRow(7, "send", "a", first, outside, core.ChangeDone, ""))
			}
			out, err := b.run1(rows, call(1, "send", second))
			wantOutcome(t, out, err, NeedApproval, 0, "")
			if out.Need != c.want {
				t.Errorf("the call waits for %d, want %d", out.Need, c.want)
			}
		})
	}
}

// One yes lets one call pass, also when the plan no longer asks for it by the time the call runs, because what the host
// held it for is over. A yes that stayed behind would let a later equal call pass without anybody (U18).
func TestAYesIsUsedByTheCallThatItWasFor(t *testing.T) {
	for name, tool := range map[string]stub{"a change": {effect: keyed}, "a reading call": {}} {
		b := newBench(t, map[string]stub{"pay": tool})
		var outs [2]Outcome
		var errs [2]error
		b.play(func() {
			b.deps.Approve(core.DigestOf("pay", []byte(`{}`))) // the host's yes for the call that it held
			outs[0], errs[0] = b.answer(nil, call(1, "pay", `{}`))
			asked := tool
			asked.ask = true
			b.tools["pay"] = asked
			outs[1], errs[1] = b.answer(nil, call(2, "pay", `{}`))
		})
		t.Log(name)
		wantOutcome(t, outs[0], errs[0], Continue, 0, "c1:ok")
		wantOutcome(t, outs[1], errs[1], NeedApproval, 0, "")
	}
}
