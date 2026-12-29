package storetest

import (
	"errors"
	"reflect"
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
func testPaymentsOfTree(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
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
func testASubJobNamesTheRunThatPlacedIt(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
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

// ends closes an attempt.
func (w *world) ends(f core.Fence, o core.OrderID, r core.RunID, outcome core.Outcome, to core.OrderState) {
	w.t.Helper()
	in := doneInput(o, r)
	in.Outcome, in.OrderState = outcome, to
	if outcome != core.OutcomeFinished {
		in.Evidence = nil
	}
	_, err := w.st.EndRun(ctx, f, in)
	w.must(err)
}

// along runs the step after the end of a run and wants these runs to be stopped.
func (w *world) along(r core.RunID, stops ...core.RunID) {
	w.t.Helper()
	got, err := w.db.TakeAlong(org, r)
	w.must(err)
	if !slices.Equal(got, stops) {
		w.t.Errorf("the runs to stop are %v, want %v", got, stops)
	}
}

// The end of a run takes the open sub-jobs along that the run placed: one that nobody works on is cancelled at once, a run is stopped
// and its order is cancelled when it ends. Its own sub-jobs go the same way. Until all of them are closed the next attempt gets no
// place (FG49, FG58).
func testTheEndOfARunTakesItsSubJobsAlong(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	root := w.order(1)
	first := w.place(root, 1)
	w.begin(f, first)
	queued, working, done := w.sub(2, root, first), w.sub(3, root, first), w.sub(4, root, first)
	workingRun, doneRun := w.place(working, 3), w.place(done, 4)
	w.begin(f, workingRun)
	w.begin(f, doneRun)
	w.ends(f, done, doneRun, core.OutcomeFinished, core.OrderDone)
	below := w.sub(5, working, workingRun)
	belowRun := w.place(below, 5)
	w.begin(f, belowRun)

	state := func(o core.OrderID, want core.OrderState, with bool) {
		t.Helper()
		if row := w.orderRow(o); row.State != want || row.CancelledWithPlacer() != with || row.State.Closed() == row.ClosedAt.IsZero() {
			t.Errorf("the order is %s, closed at %v, cancelled with its placer %v; want %s and %v", row.State, row.ClosedAt, row.CancelledWithPlacer(), want, with)
		}
	}
	again := runstate.RunRow{Org: org, ID: numbered[core.RunID](6), Order: root, Loop: core.LoopEngine, Manifest: []byte(`{"format":1}`)}
	refused := func(when string) {
		t.Helper()
		if err := w.db.PlaceRun(again); !errors.Is(err, runstate.ErrOpenBelow) {
			t.Errorf("%s the next attempt got the answer %v, want ErrOpenBelow", when, err)
		}
		if row := w.orderRow(root); row.State != core.OrderQueued || row.AttemptsUsed != 1 {
			t.Errorf("%s the order is %s after %d attempts, want it in the queue after 1", when, row.State, row.AttemptsUsed)
		}
	}

	w.along(first) // it has not ended
	state(queued, core.OrderQueued, false)
	w.ends(f, root, first, core.OutcomeFailed, core.OrderQueued)
	refused("before the step")
	if left := w.db.LeftBehind(org); !slices.Equal(left, []core.RunID{first}) {
		t.Errorf("the sweep finds %v, want the first run", left)
	}
	w.along(first, workingRun)
	state(queued, core.OrderCancelled, true)
	state(working, core.OrderRunning, false)
	state(done, core.OrderDone, false)
	state(below, core.OrderRunning, false)
	w.along(first, workingRun) // the stop could have been lost
	refused("while a sub-job runs")

	w.ends(f, working, workingRun, core.OutcomeStopped, core.OrderNotFinished)
	state(working, core.OrderCancelled, true)
	w.along(first)
	refused("while an order two levels below runs")
	if left := w.db.LeftBehind(org); !slices.Equal(left, []core.RunID{workingRun}) {
		t.Errorf("the sweep finds %v, want the run of the sub-job", left)
	}
	w.along(workingRun, belowRun)
	w.ends(f, below, belowRun, core.OutcomeFailed, core.OrderQueued)
	state(below, core.OrderCancelled, true)
	if left := w.db.LeftBehind(org); len(left) != 0 {
		t.Errorf("the sweep still finds %v", left)
	}
	w.must(w.db.PlaceRun(again))
	if _, err := w.db.TakeAlong(numbered[core.OrgID](77), first); !errors.Is(err, runstate.ErrNotFound) {
		t.Errorf("another organization: %v", err)
	}
}

// A sub-job waits for the orders right below it too, and one that a person cancelled has no mark (FG49, FG58).
func testASubJobWaitsForWhatIsBelowIt(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	root := w.order(1)
	first := w.place(root, 1)
	child, beside := w.sub(2, root, first), w.sub(3, root, first)
	childRun := w.place(child, 2)
	w.begin(f, childRun)
	below := w.sub(4, child, childRun)
	w.ends(f, child, childRun, core.OutcomeFailed, core.OrderQueued)
	next := runstate.RunRow{Org: org, ID: numbered[core.RunID](5), Order: child, Loop: core.LoopEngine, Manifest: []byte(`{"format":1}`)}
	if err := w.db.PlaceRun(next); !errors.Is(err, runstate.ErrOpenBelow) {
		t.Errorf("the next attempt got the answer %v, want ErrOpenBelow", err)
	}
	w.must(w.db.MoveOrder(org, below, core.OrderCancelled))
	if w.orderRow(below).CancelledWithPlacer() {
		t.Error("an order that a person cancelled counts as cancelled with its placer")
	}
	w.must(w.db.PlaceRun(next))
	if s := w.orderRow(beside).State; s != core.OrderQueued {
		t.Errorf("the sub-job beside it is %s", s)
	}
}

// A sub-job that a person cancelled while its run works or is parked is closed, but that run goes on. The next attempt waits until it
// has ended, and the end of the placing run stops it. The order stays as the person closed it (FG49, FG58).
func testTheRunOfASubJobCancelledFromOutside(t *testing.T, mk Maker) {
	for _, parked := range []bool{false, true} {
		w := newWorld(t, mk, 1)
		f := w.take(copyA)
		root := w.order(1)
		first := w.place(root, 1)
		w.begin(f, first)
		child := w.sub(2, root, first)
		childRun := w.place(child, 2)
		w.begin(f, childRun)
		if parked {
			w.must(w.st.Park(ctx, f, parkInput(child, childRun)))
		}
		w.must(w.db.MoveOrder(org, child, core.OrderCancelled))
		closed := w.orderRow(child)

		next := runstate.RunRow{Org: org, ID: numbered[core.RunID](3), Order: root, Loop: core.LoopEngine, Manifest: []byte(`{"format":1}`)}
		waits := func(when string) {
			t.Helper()
			if err := w.db.PlaceRun(next); !errors.Is(err, runstate.ErrOpenBelow) {
				t.Errorf("parked %v, %s: the next attempt got the answer %v, want ErrOpenBelow", parked, when, err)
			}
			if left := w.db.LeftBehind(org); !slices.Equal(left, []core.RunID{first}) {
				t.Errorf("parked %v, %s: the sweep finds %v, want the first run", parked, when, left)
			}
			if got := w.orderRow(child); !reflect.DeepEqual(got, closed) {
				t.Errorf("parked %v, %s: the cancelled order became %+v", parked, when, got)
			}
		}
		w.along(first) // it has not ended
		w.ends(f, root, first, core.OutcomeFailed, core.OrderQueued)
		waits("before the step")
		w.along(first, childRun)
		waits("after the step")
		w.along(first, childRun) // the stop could have been lost

		w.ends(f, child, childRun, core.OutcomeStopped, core.OrderNotFinished)
		if got := w.orderRow(child); got.State != core.OrderCancelled || got.CancelledWithPlacer() {
			t.Errorf("parked %v: the order is %s, cancelled with its placer %v; a person cancelled it", parked, got.State, got.CancelledWithPlacer())
		}
		w.along(first)
		if left := w.db.LeftBehind(org); len(left) != 0 {
			t.Errorf("parked %v: the sweep still finds %v", parked, left)
		}
		w.must(w.db.PlaceRun(next))
	}
}

// Nothing opens a sub-job after the run that placed it has ended: it is neither taken in nor opened again, also not beside
// the second attempt. The order above can be opened again (FG49, FG58, RC78).
func testNoSubJobOpensAfterItsPlacerHasEnded(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	root := w.order(1)
	first := w.place(root, 1)
	w.begin(f, first)
	early := w.sub(2, root, first)
	w.must(w.db.MoveOrder(org, early, core.OrderCancelled))
	w.must(w.db.MoveOrder(org, early, core.OrderQueued)) // the run that placed it works
	w.must(w.db.MoveOrder(org, early, core.OrderCancelled))

	late := runstate.OrderRow{
		Org: org, ID: numbered[core.OrderID](3), State: core.OrderQueued, AttemptsAllowed: 1, ParentOrder: root, ParentRun: first, Depth: 1,
	}
	refused := func(when string) {
		t.Helper()
		if err := w.db.AddOrder(late); !errors.Is(err, runstate.ErrPlacerEnded) {
			t.Errorf("%s a late sub-job got the answer %v, want ErrPlacerEnded", when, err)
		}
		if _, err := w.st.Order(ctx, org, late.ID); !errors.Is(err, runstate.ErrNotFound) {
			t.Errorf("%s the late sub-job is there, %v", when, err)
		}
		if err := w.db.MoveOrder(org, early, core.OrderQueued); !errors.Is(err, runstate.ErrPlacerEnded) {
			t.Errorf("%s the opened sub-job got the answer %v, want ErrPlacerEnded", when, err)
		}
		if row := w.orderRow(early); row.State != core.OrderCancelled || row.ClosedAt.IsZero() {
			t.Errorf("%s the sub-job is %s", when, row.State)
		}
	}
	w.ends(f, root, first, core.OutcomeFailed, core.OrderNotFinished)
	refused("after the end")
	w.must(w.db.MoveOrder(org, root, core.OrderQueued))
	second := w.place(root, 4)
	refused("beside the second attempt")
	late.ParentRun = second
	w.must(w.db.AddOrder(late))
}
