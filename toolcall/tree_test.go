package toolcall

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// The run of a bench is run 2 of order 3, which is the root order. Order 4 is another order of its job tree.
var (
	thisAttempt  = core.PlacedRun{Order: core.OrderID{3}, Run: core.RunID{2}}
	otherAttempt = core.PlacedRun{Order: core.OrderID{3}, Run: core.RunID{1}}
)

// ofTree is a payment of order 4 at minute n, which this run of the root order placed. Without one its line is not known.
func ofTree(n int, to string, placer core.PlacedRun) runstate.TreePayment {
	p := runstate.TreePayment{ChangeRow: paid(n, to)}
	p.Order = core.OrderID{4}
	if placer != (core.PlacedRun{}) {
		p.Line = core.RunLine{{Order: p.Order, Run: p.Run}, placer}
	}
	return p
}

// A payment of another order of the job tree holds a payment back when another attempt made it, or when nobody knows which one
// did. The sub-jobs of one attempt hold nothing back.
func TestAPaymentOfTheJobTree(t *testing.T) {
	change := func(p runstate.TreePayment, f func(*runstate.TreePayment)) runstate.TreePayment { f(&p); return p }
	unknown := core.PlacedRun{}
	for _, c := range []struct {
		name  string
		tool  string
		row   runstate.TreePayment
		waits bool
	}{
		{"another attempt placed the sub-job", "pay", ofTree(7, "shop", otherAttempt), true},
		{"the same payment, which is not handed back", "pay", ofTree(7, "baker", otherAttempt), true},
		{"a tool without the mark", "wire", ofTree(7, "shop", otherAttempt), true},
		{"no line", "pay", ofTree(7, "shop", unknown), true},
		{"it is still on its way", "pay", change(ofTree(7, "shop", otherAttempt), func(p *runstate.TreePayment) {
			p.State, p.ResultRef = core.ChangePlanned, ""
		}), true},
		{"nobody knows what became of it", "pay", change(ofTree(7, "shop", otherAttempt), func(p *runstate.TreePayment) {
			p.State = core.ChangeUnknown
		}), true},

		{"this attempt placed the sub-job", "pay", ofTree(7, "shop", thisAttempt), false},
		{"it was refused", "pay", change(ofTree(7, "shop", otherAttempt), func(p *runstate.TreePayment) { p.State = core.ChangeRefused }), false},
		{"it moved no money", "pay", change(ofTree(7, "shop", otherAttempt), func(p *runstate.TreePayment) { p.Money = core.MoneyNo }), false},
		{"the call moves no money", "mail", ofTree(7, "baker", otherAttempt), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t, payTools()) // it cannot ask an owner, so a row of the tree that is closed here ends the test
			b.tree = []runstate.TreePayment{c.row}
			out, err := b.run1(nil, call(1, c.tool, toWhom("baker")))
			if b.count("close") > 0 {
				t.Error("the owner of a payment of another order was asked: " + b.trace())
			}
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

// A run whose own line is not known is taken for another attempt than every other run of the tree.
func TestARunWithoutALineWaits(t *testing.T) {
	b := newBench(t, payTools())
	b.rc.Line, b.tree = nil, []runstate.TreePayment{ofTree(7, "shop", thisAttempt)}
	out, err := b.run1(nil, call(1, "pay", toWhom("baker")))
	wantOutcome(t, out, err, NeedApproval, 0, "")
}

// A repeated payment of the own order stands for itself only: that of the tree is left. And the own payments are not counted a
// second time when the tree has them too.
func TestPaymentsOfTheOrderAndOfTheTree(t *testing.T) {
	var rows []runstate.ChangeRow
	b := newBench(t, payTools())
	for i := range 25 {
		n := i*7%25 + 1
		own := paid(n, fmt.Sprint("shop ", n))
		if own.Order = b.rc.Order; n%2 == 0 {
			b.tree = append(b.tree, ofTree(n, own.Target, otherAttempt))
			continue
		}
		rows = append(rows, own)
		b.tree = append(b.tree, runstate.TreePayment{ChangeRow: own, Line: core.RunLine{{Order: own.Order, Run: own.Run}}})
	}
	out, err := b.run1(rows, call(1, "pay", toWhom("shop 25")), call(2, "pay", toWhom("shop 24")))
	wantOutcome(t, out, err, NeedApproval, 1, "c1:=paid shop 25")
	got := numbers(out)
	if out.Earlier.Count != 24 || len(got) != runstate.MaxEarlier || got[0] != 24 || got[1] != 23 || got[19] != 5 {
		t.Errorf("%d payments, named %v", out.Earlier.Count, got)
	}
}

// The tree is read only for an answer with a call that moves money, once, and after the rows of the answer are written: so of
// two attempts that pay at the same moment at least one sees the other. Without the read nothing is paid.
func TestWhenTheTreeIsRead(t *testing.T) {
	b := newBench(t, payTools())
	b.tree = []runstate.TreePayment{ofTree(7, "shop", thisAttempt)}
	out, err := b.run1(nil, call(1, "mail", toWhom("baker")), call(2, "look", toWhom("baker")), call(3, "book", toWhom("baker")))
	wantOutcome(t, out, err, Continue, 0, "c1:ok | c2:ok | c3:ok")
	if len(b.treeRead) != 0 {
		t.Errorf("the tree was read %d times for an answer without a payment", len(b.treeRead))
	}

	b = newBench(t, payTools())
	b.tree = []runstate.TreePayment{ofTree(7, "shop", thisAttempt)}
	out, err = b.run1(nil, call(1, "pay", toWhom("baker")), call(2, "pay", toWhom("farm")))
	wantOutcome(t, out, err, Continue, 0, "c1:ok | c2:ok")
	if len(b.treeRead) != 1 || !strings.Contains(b.treeRead[0], "rows c1 c2") {
		t.Errorf("the tree was read after %q", b.treeRead)
	}

	away := errors.New("the store is away")
	b = newBench(t, payTools())
	b.treeErr = away
	if _, err = b.run1(nil, call(1, "pay", toWhom("baker"))); !errors.Is(err, away) || b.count("start") > 0 {
		t.Errorf("got %v after %s", err, b.trace())
	}
}
