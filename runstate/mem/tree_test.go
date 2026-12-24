package mem_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// sub takes in a sub-job that a run placed.
func (w *world) sub(n uint64, parent core.OrderID, placer core.RunID) core.OrderID {
	w.t.Helper()
	id := numbered[core.OrderID](n)
	w.must(w.db.AddOrder(runstate.OrderRow{
		Org: org, ID: id, State: core.OrderQueued, AttemptsAllowed: 2, ParentOrder: parent, ParentRun: placer, Depth: w.orderRow(parent).Depth + 1,
	}))
	return id
}

// The payments of a job tree come from all its orders and attempts, each with the line of its run, and nothing else comes with
// them (FG58).
func TestPaymentsOfTree(t *testing.T) {
	w := newWorld(t, 1)
	f := w.take(copyA)
	root := w.order(1)
	first := w.place(root, 1)
	child := w.sub(2, root, first)
	childRun := w.place(child, 2)
	below := w.sub(3, child, childRun)
	belowRun := w.place(below, 3)
	other := w.order(4)
	otherRun := w.place(other, 4)
	if got := w.orderRow(below); got.RootOrder != root || got.ParentRun != childRun {
		t.Errorf("the sub-job belongs to the tree of %s and was placed by %s", got.RootOrder, got.ParentRun)
	}

	turn := core.Turn(0)
	pay := func(o core.OrderID, r core.RunID, adjust func(*runstate.ChangePlan)) core.ToolKey {
		t.Helper()
		turn++
		p := change(o, r, f.Epoch, turn, 1, core.ScopeOutside)
		p.RootOrder, p.Money = w.orderRow(o).RootOrder, core.MoneyYes
		if adjust != nil {
			adjust(&p)
		}
		_, err := w.st.PlanChanges(ctx, f, org, []runstate.ChangePlan{p}, runstate.Flags{})
		w.must(err)
		return p.Key
	}
	for _, r := range []core.RunID{first, childRun, belowRun, otherRun} {
		w.begin(f, r)
	}
	want := []core.ToolKey{
		pay(below, belowRun, nil),
		pay(root, first, func(p *runstate.ChangePlan) { p.Money = 0 }),
		pay(child, childRun, nil),
	}
	pay(other, otherRun, nil)
	pay(child, childRun, func(p *runstate.ChangePlan) { p.Money = core.MoneyNo })
	pay(child, childRun, func(p *runstate.ChangePlan) { p.Scope = core.ScopeInside })
	never := pay(child, childRun, nil)
	w.must(w.st.SettleChange(ctx, f, org, never, core.ChangeRefused, ""))

	atRoot := core.PlacedRun{Order: root, Run: first}
	atChild := core.PlacedRun{Order: child, Run: childRun}
	lines := []core.RunLine{{{Order: below, Run: belowRun}, atChild, atRoot}, {atRoot}, {atChild, atRoot}}
	rows, err := w.st.PaymentsOfTree(ctx, org, root)
	w.must(err)
	if len(rows) != len(want) {
		t.Fatalf("the tree has %d payments, want %d: %+v", len(rows), len(want), rows)
	}
	for i, row := range rows {
		if row.Key != want[i] || !slices.Equal(row.Line, lines[i]) {
			t.Errorf("payment %d is %s of the line %v, want %s of %v", i, row.Key, row.Line, want[i], lines[i])
		}
	}

	for name, read := range map[string]func() ([]runstate.TreePayment, error){
		"another organization": func() ([]runstate.TreePayment, error) {
			return w.st.PaymentsOfTree(ctx, numbered[core.OrgID](77), root)
		},
		"an order that is no root": func() ([]runstate.TreePayment, error) { return w.st.PaymentsOfTree(ctx, org, child) },
	} {
		if rows, err := read(); err != nil || len(rows) != 0 {
			t.Errorf("%s: %+v, %v", name, rows, err)
		}
	}
}

// A sub-job whose placing run is not known, or is not one of the order above, is not taken in (FG49, FG58).
func TestASubJobNamesTheRunThatPlacedIt(t *testing.T) {
	w := newWorld(t, 1)
	parent, other := w.order(1), w.order(2)
	r, stranger := w.place(parent, 1), w.place(other, 2)
	sub := runstate.OrderRow{Org: org, ID: numbered[core.OrderID](3), State: core.OrderQueued, AttemptsAllowed: 1, ParentOrder: parent, Depth: 1}
	for name, placer := range map[string]core.RunID{
		"no run": {}, "a run of another order": stranger, "a run that is not there": numbered[core.RunID](9),
	} {
		sub.ParentRun = placer
		if err := w.db.AddOrder(sub); !errors.Is(err, runstate.ErrInput) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := w.st.Order(ctx, org, sub.ID); !errors.Is(err, runstate.ErrNotFound) {
			t.Errorf("%s: the order is there, %v", name, err)
		}
	}
	sub.ParentRun = r
	w.must(w.db.AddOrder(sub))
}
