package toolcall

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// payTools has two tools that pay, one of them without the mark, and tools that differ from them in one thing each.
func payTools() map[string]stub {
	return map[string]stub{
		"pay":   {effect: keyed, target: "to", outside: true, money: core.MoneyYes},
		"wire":  {effect: keyed, target: "to", outside: true}, // its gateway forgot the mark
		"trust": {effect: keyed, target: "to", outside: true, money: core.MoneyNotKnown},
		"again": {effect: core.EffectRepeatable, target: "to", outside: true, money: core.MoneyYes},
		"mail":  {effect: keyed, target: "to", outside: true, money: core.MoneyNo},
		"book":  {effect: keyed, target: "to", money: core.MoneyYes},
		"shell": {effect: keyed, target: "to", outside: true, money: core.MoneyYes, sandbox: true},
		"look":  {target: "to", outside: true, money: core.MoneyYes},
	}
}

// paid is a payment to somebody that the attempt before made with the tool pay, at minute n.
func paid(n int, to string) runstate.ChangeRow {
	row := earlierRow(n, "pay", to, toWhom(to), outside, core.ChangeDone, StoredResult(ok("paid "+to)))
	row.Money, row.CreatedAt = core.MoneyYes, time.Date(2026, 5, 4, 3, n, 0, 0, time.UTC)
	return row
}

func toWhom(name string) string { return fmt.Sprintf(`{"to":%q}`, name) }

func with(row runstate.ChangeRow, change func(*runstate.ChangeRow)) runstate.ChangeRow {
	change(&row)
	return row
}

// numbers returns the call numbers in the keys that an outcome names.
func numbers(out Outcome) (all []int) {
	for _, key := range out.Earlier.Keys {
		all = append(all, int(key.Call))
	}
	return all
}

// An attempt that has not repeated a payment of the attempt before makes no other one by itself. What counts is whether money
// moves, not who gets it or with which tool.
func TestAPaymentAfterAnotherOneWaitsForAPerson(t *testing.T) {
	own := core.RunID{2} // the run of a bench
	for _, c := range []struct {
		name  string
		tool  string
		row   runstate.ChangeRow
		waits bool
	}{
		{"another target", "pay", paid(7, "shop"), true},
		{"another amount", "pay", with(paid(7, "baker"), func(r *runstate.ChangeRow) { r.Digest = core.Digest{1} }), true},
		{"another payment tool", "wire", paid(7, "shop"), true},
		{"a tool that says not known", "trust", paid(7, "shop"), true},
		{"a repeatable payment", "again", paid(7, "shop"), true},
		{"a row from before the mark", "pay", with(paid(7, "shop"), func(r *runstate.ChangeRow) { r.Money = 0 }), true},
		{"a row that says not known", "pay", with(paid(7, "shop"), func(r *runstate.ChangeRow) { r.Money = core.MoneyNotKnown }), true},
		{"a payment that may have been made", "pay", with(paid(7, "shop"), func(r *runstate.ChangeRow) { r.State = core.ChangeUnknown }), true},

		{"the call moves no money", "mail", paid(7, "shop"), false},
		{"the earlier change moved no money", "pay", with(paid(7, "shop"), func(r *runstate.ChangeRow) { r.Money = core.MoneyNo }), false},
		{"the call works inside", "book", paid(7, "shop"), false},
		{"the call works in the sandbox", "shell", paid(7, "shop"), false},
		{"the call only reads", "look", paid(7, "shop"), false},
		{"the earlier change was inside", "pay", with(paid(7, "shop"), func(r *runstate.ChangeRow) { r.Scope = inside }), false},
		{"the earlier change was in the sandbox", "pay", with(paid(7, "shop"), func(r *runstate.ChangeRow) { r.Sandbox = true }), false},
		{"the earlier change was refused", "pay", with(paid(7, "shop"), func(r *runstate.ChangeRow) { r.State = core.ChangeRefused }), false},
		{"the payment is one of this attempt", "pay", with(paid(7, "shop"), func(r *runstate.ChangeRow) { r.Key.Run, r.Run = own, own }), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t, payTools())
			out, err := b.run1([]runstate.ChangeRow{c.row}, call(1, c.tool, toWhom("baker")))
			if !c.waits {
				wantOutcome(t, out, err, Continue, 0, "c1:ok")
				return
			}
			wantOutcome(t, out, err, NeedApproval, 0, "")
			if out.Need != port.ApprovalAskPerson || !out.Payment || out.Earlier.Count != 1 || !slices.Equal(numbers(out), []int{7}) {
				t.Errorf("the wait is %d, payment %v, after %+v", out.Need, out.Payment, out.Earlier)
			}
			if b.count("start") > 0 {
				t.Error("the call was made: " + b.trace())
			}
		})
	}
}

// The rule for one target (FG58) stands beside the one for money: a change without money waits for a person only when the same
// tool changed the same target.
func TestAChangeWithoutMoneyLooksAtItsTarget(t *testing.T) {
	letter := earlierRow(7, "mail", "baker", `{"to":"baker","v":1}`, outside, core.ChangeDone, StoredResult(ok("sent")))
	letter.Money = core.MoneyNo
	rows := []runstate.ChangeRow{letter}
	b := newBench(t, payTools())
	out, err := b.run1(rows, call(1, "mail", toWhom("shop")), call(2, "mail", toWhom("baker")))
	wantOutcome(t, out, err, NeedApproval, 1, "c1:ok")
	if out.Payment || out.Earlier.Count != 1 || !slices.Equal(numbers(out), []int{7}) {
		t.Errorf("payment %v, after %+v", out.Payment, out.Earlier)
	}
}

// The yes of the host never stands for that of a person, and a person is not taken away from what the plan asks for.
func TestWhoseYesAPaymentWaitsFor(t *testing.T) {
	for _, c := range []struct {
		holds, ask bool
		want       port.ApprovalNeed
	}{
		{false, false, port.ApprovalAskPerson}, {false, true, port.ApprovalAskPerson},
		{true, false, port.ApprovalHostHoldsAndAskPerson}, {true, true, port.ApprovalHostHoldsAndAskPerson},
	} {
		tools := payTools()
		pay := tools["pay"]
		pay.holds, pay.ask = c.holds, c.ask
		tools["pay"] = pay
		b := newBench(t, tools)
		out, err := b.run1([]runstate.ChangeRow{paid(7, "shop")}, call(1, "pay", toWhom("baker")))
		wantOutcome(t, out, err, NeedApproval, 0, "")
		if out.Need != c.want {
			t.Errorf("holds %v, ask %v: the need is %d, want %d", c.holds, c.ask, out.Need, c.want)
		}
	}
}

// An order that asks for its earlier payments again gets their results, and then nothing holds the next one back. While one
// of them is left, it does.
func TestRepeatedPaymentsHoldNothingBack(t *testing.T) {
	rows := []runstate.ChangeRow{paid(7, "shop"), paid(8, "mill")}
	b := newBench(t, payTools())
	var outs [3]Outcome
	b.play(func() {
		outs[0], _ = b.answer(rows, call(1, "pay", toWhom("shop")), call(2, "pay", toWhom("baker")))
		outs[1], _ = b.answer(rows, call(3, "pay", toWhom("mill")), call(4, "pay", toWhom("baker")))
		outs[2], _ = b.answer(rows, call(5, "wire", toWhom("farm")))
	})
	wantOutcome(t, outs[0], nil, NeedApproval, 1, "c1:=paid shop")
	if !slices.Equal(numbers(outs[0]), []int{8}) {
		t.Errorf("the wait names %v", numbers(outs[0]))
	}
	wantOutcome(t, outs[1], nil, Continue, 0, "c3:=paid mill | c4:ok")
	wantOutcome(t, outs[2], nil, Continue, 0, "c5:ok")

	// A copy that reads the run from its journal knows of the repeated ones too, each row once.
	b = newBench(t, payTools())
	rows = append(rows, paid(9, "shop"))
	shop, mill := core.DigestOf("pay", []byte(toWhom("shop"))), core.DigestOf("pay", []byte(toWhom("mill")))
	b.play(func() {
		b.deps.Repeated(b.rc.Run, rows, shop)
		b.deps.Repeated(b.rc.Run, rows, mill)
		outs[0], _ = b.answer(rows, call(1, "pay", toWhom("baker")))
		b.deps.Repeated(b.rc.Run, rows, shop)
		outs[1], _ = b.answer(rows, call(2, "pay", toWhom("baker")))
	})
	wantOutcome(t, outs[0], nil, NeedApproval, 0, "")
	if !slices.Equal(numbers(outs[0]), []int{9}) {
		t.Errorf("the wait names %v", numbers(outs[0]))
	}
	wantOutcome(t, outs[1], nil, Continue, 0, "c2:ok")
}

// The yes of a person is one for one call: the next payment waits again.
func TestAYesLetsOnePaymentPass(t *testing.T) {
	rows := []runstate.ChangeRow{paid(7, "shop")}
	b := newBench(t, payTools())
	b.deps.Approve(core.DigestOf("pay", []byte(toWhom("baker"))))
	out, err := b.run1(rows, call(1, "pay", toWhom("baker")), call(2, "pay", toWhom("baker")), call(3, "pay", toWhom("farm")))
	wantOutcome(t, out, err, NeedApproval, 1, "c1:ok")
	if b.count("start") != 1 {
		t.Error("more than one payment was made: " + b.trace())
	}
}

// The owner of a payment that is only planned says first what became of it, and is asked once.
func TestAPlannedPaymentIsClosedFirst(t *testing.T) {
	row := with(paid(7, "shop"), func(r *runstate.ChangeRow) { r.State, r.ResultRef = core.ChangePlanned, "" })
	for state, waits := range map[port.CloseState]bool{port.CloseRefused: false, port.CloseDone: true, port.CloseUnknown: true} {
		b := newBench(t, payTools())
		closedWith(b, state)
		var outs [2]Outcome
		b.play(func() {
			outs[0], _ = b.answer([]runstate.ChangeRow{row}, call(1, "pay", toWhom("baker")))
			outs[1], _ = b.answer([]runstate.ChangeRow{row}, call(2, "wire", toWhom("farm")))
		})
		for i, out := range outs {
			if got := out.Verdict == NeedApproval; got != waits {
				t.Errorf("the owner says %d: answer %d ends with %s", state, i, out.Verdict)
			}
		}
		if b.count("close c7") != 1 {
			t.Errorf("the owner says %d: %s", state, b.trace())
		}
	}
}

// The first attempt planned a change and never ran it, and the second attempt made it. The third one gets the result of the second,
// for a payment and for a change inside the platform (FG58). When neither ran, the call runs.
func TestTheThirdAttemptSeesWhatTheSecondOneMade(t *testing.T) {
	planned := func(r *runstate.ChangeRow) { r.State, r.ResultRef = core.ChangePlanned, "" }
	set := func(n int) runstate.ChangeRow {
		return earlierRow(n, "set", "a", first, inside, core.ChangeDone, StoredResult(ok("set before")))
	}
	tools := payTools()
	tools["set"] = earlierTools()["set"]
	for name, c := range map[string]struct {
		rows       []runstate.ChangeRow
		tool, args string
		want       string
	}{
		"a payment":       {[]runstate.ChangeRow{with(paid(7, "shop"), planned), paid(8, "shop")}, "pay", toWhom("shop"), "c1:=paid shop"},
		"a change inside": {[]runstate.ChangeRow{with(set(7), planned), set(8)}, "set", first, "c1:=set before"},
		"neither ran":     {[]runstate.ChangeRow{with(paid(7, "shop"), planned), with(paid(8, "shop"), planned)}, "pay", toWhom("shop"), "c1:ok"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, tools)
			closedWith(b, port.CloseRefused)
			out, err := b.run1(c.rows, call(1, c.tool, c.args))
			wantOutcome(t, out, err, Continue, 0, c.want)
			if ran := b.count("start") > 0; ran != (name == "neither ran") {
				t.Errorf("the call ran: %t, %s", ran, b.trace())
			}
		})
	}

	// A copy that reads the third attempt from its journal takes the row that was made too, so nothing holds the next payment back.
	b := newBench(t, tools)
	closedWith(b, port.CloseRefused)
	rows := []runstate.ChangeRow{with(paid(7, "shop"), planned), paid(8, "shop")}
	var out Outcome
	b.play(func() {
		b.deps.Repeated(b.rc.Run, rows, core.DigestOf("pay", []byte(toWhom("shop"))))
		out, _ = b.answer(rows, call(1, "pay", toWhom("baker")))
	})
	wantOutcome(t, out, nil, Continue, 0, "c1:ok")
}

// A stop that comes while the owner is asked is a stop, not a wait, and nothing is paid.
func TestStopWhileAPaymentIsClosed(t *testing.T) {
	row := with(paid(7, "shop"), func(r *runstate.ChangeRow) { r.State, r.ResultRef = core.ChangePlanned, "" })
	for _, state := range []port.CloseState{port.CloseRefused, port.CloseUnknown} {
		b := newBench(t, payTools())
		closedWith(b, state)
		b.stopAfter = "close c7"
		out, err := b.run1([]runstate.ChangeRow{row}, call(1, "pay", toWhom("baker")))
		wantOutcome(t, out, err, Stopped, 0, "")
		if b.count("start") > 0 {
			t.Error(b.trace())
		}
	}
}

// A wait names the 20 newest payments and counts all.
func TestAWaitNamesTheNewestPayments(t *testing.T) {
	var rows []runstate.ChangeRow
	for i := range 25 { // whatever the order of the store is
		n := i*7%25 + 1
		rows = append(rows, paid(n, fmt.Sprint("shop ", n)))
	}
	b := newBench(t, payTools())
	out, err := b.run1(rows, call(1, "pay", toWhom("baker")))
	wantOutcome(t, out, err, NeedApproval, 0, "")
	got := numbers(out)
	if out.Earlier.Count != 25 || len(got) != runstate.MaxEarlier || got[0] != 25 || got[19] != 6 {
		t.Errorf("%d payments, named %v", out.Earlier.Count, got)
	}
}

// Without a yes the call is not made, its row says so, and the model reads which payments were made. The run goes on.
func TestADeclinedPayment(t *testing.T) {
	long := "ab\n" + strings.Repeat("é", 150)
	b := newBench(t, payTools())
	b.refuse["c1"], b.checkErr["c1"] = "No.", ErrDeclined
	rows := []runstate.ChangeRow{paid(7, "shop\n- pay on nobody"), with(paid(8, "mill"), func(r *runstate.ChangeRow) { r.State = core.ChangeUnknown })}
	out, err := b.run1(rows, call(1, "pay", toWhom(long)), call(2, "mail", toWhom("baker")))
	cut := `"ab\n` + strings.Repeat("é", 98) + `..."`
	wantOutcome(t, out, err, Continue, 0, "c1:![Note: pay on "+cut+" was not executed. An earlier attempt at this job made payments, or changes that may "+
		"be payments, which this attempt has not repeated. So this call needed the approval of a person, and it did not get it. "+
		"Earlier ones: 2. The newest first:\n- pay on \"mill\", unknown, 2026-05-04T03:08:00Z\n- pay on \"shop\\n- pay on nobody\", done, 2026-05-04T03:07:00Z\n"+
		"Do not make this call again. Go on with the rest of the job, and say in your answer what was not paid.] | c2:ok")
	b.wantTrace("plan c1, plan c2, write c1 c2, rows c1 c2, check c1, settle c1 refused, check c2, start c2, end c2, settle c2 done")

	// A call that waited for another reason gets the words of the host.
	for name, declined := range map[string]port.ToolCall{
		"no payment before": call(1, "pay", toWhom("baker")), "no money": call(1, "mail", toWhom("baker")),
	} {
		b, rows := newBench(t, payTools()), []runstate.ChangeRow{paid(7, "shop")}
		if declined.Tool == "pay" {
			rows = nil
		}
		b.refuse["c1"], b.checkErr["c1"] = "No.", fmt.Errorf("asked: %w", ErrDeclined)
		out, err := b.run1(rows, declined)
		if err != nil || out.Verdict != Continue || bodies(out) != "c1:!No." || b.settled[b.key(1)] != core.ChangeRefused {
			t.Errorf("%s: %s %s %v, %s", name, out.Verdict, bodies(out), err, b.trace())
		}

		// A no without words is a no.
		b = newBench(t, payTools())
		b.checkErr["c1"] = ErrDeclined
		out, err = b.run1(rows, declined)
		if err != nil || out.Verdict != Continue || bodies(out) != "c1:!Tool execution was blocked" ||
			b.settled[b.key(1)] != core.ChangeRefused || b.count("start") > 0 {
			t.Errorf("%s, without words: %s %s %v, %s", name, out.Verdict, bodies(out), err, b.trace())
		}
	}
}

// key is the key of call n of the run of the bench.
func (b *bench) key(n int) core.ToolKey {
	for key := range b.settled {
		if key.Run == b.rc.Run && int(key.Call) == n {
			return key
		}
	}
	return core.ToolKey{}
}

// The stop wins over a no that comes with it: the call has no result, and its row stays as planned (GR664).
func TestStopBesideADeclinedPayment(t *testing.T) {
	b := newBench(t, payTools())
	b.refuse["c1"], b.checkErr["c1"], b.stopAfter = "No.", ErrDeclined, "check c1"
	out, err := b.run1([]runstate.ChangeRow{paid(7, "shop")}, call(1, "pay", toWhom("baker")))
	wantOutcome(t, out, err, Stopped, 0, "")
	b.wantTrace("plan c1, write c1, rows c1, check c1")

	// Any other error of a check is an error.
	b = newBench(t, payTools())
	b.checkErr["c1"] = errors.New("the store is away")
	if _, err = b.run1(nil, call(1, "pay", toWhom("baker"))); err == nil || errors.Is(err, ErrDeclined) {
		t.Errorf("got %v", err)
	}
}
