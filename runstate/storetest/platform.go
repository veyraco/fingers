package storetest

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// What a run has read limits its order for ever: the next attempt and whoever places a sub-job read it there (FG51). It is
// written with the change that may place the sub-job, with a park and with the end, and nothing takes it away.
func testFlagsOfARunStayWithItsOrder(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(f, r)
	want := func(when string, private bool, hosts ...string) {
		t.Helper()
		if got := w.orderRow(o).Flags; got.PrivateRead != private || !slices.Equal(got.Hosts, hosts) {
			t.Errorf("%s: the order has the flags %+v, want %t and %q", when, got, private, hosts)
		}
	}
	plan := []runstate.ChangePlan{change(o, r, f.Epoch, 1, 1, core.ScopeInside)}
	_, err := w.st.PlanChanges(ctx, f, org, plan, runstate.Flags{Hosts: []string{"b.example", "a.example"}})
	w.must(err)
	want("a change", false, "a.example", "b.example")
	_, err = w.st.PlanChanges(ctx, f, org, plan, runstate.Flags{PrivateRead: true, Hosts: []string{"b.example"}})
	w.must(err)
	want("the same change again", true, "a.example", "b.example")

	park := parkInput(o, r)
	park.Flags = runstate.Flags{Hosts: []string{"c.example"}}
	w.must(w.st.Park(ctx, f, park))
	want("a park", true, "a.example", "b.example", "c.example")
	w.must(w.db.ResumeRun(org, r, nil))
	w.begin(f, r)
	_, err = w.st.EndRun(ctx, f, runstate.EndInput{
		Org: org, Run: r, Order: o, Outcome: core.OutcomeFailed, OrderState: core.OrderQueued, Flags: runstate.Flags{Hosts: []string{"d.example"}},
	})
	w.must(err)
	want("an end", true, "a.example", "b.example", "c.example", "d.example")
}

// The failure of an attempt stands on the order once, however often its end is written (FG16).
func testFailureIsNotedOnce(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	end := func(r core.RunID, failure string, times int) {
		w.begin(f, r)
		for range times {
			_, err := w.st.EndRun(ctx, f, runstate.EndInput{
				Org: org, Run: r, Order: o, Outcome: core.OutcomeFailed, OrderState: core.OrderQueued, FailureFingerprint: failure,
			})
			w.must(err)
		}
	}
	end(w.place(o, 1), "too long", 3)
	end(w.place(o, 2), "", 1)
	end(w.place(o, 3), "bad request", 2)
	if got := w.orderRow(o).Failures; !slices.Equal(got, []string{"too long", "bad request"}) {
		t.Errorf("the order has the failures %q", got)
	}
}

// A parent that waits for sub-jobs is woken when the last one is over, whichever comes first: the end of the sub-job or the
// park of the parent (FG49).
func testParentWaitsForAllItsSubJobs(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	parent := w.order(1)
	r := w.place(parent, 1)
	w.begin(f, r)
	for n := uint64(2); n <= 3; n++ {
		w.must(w.db.AddOrder(runstate.OrderRow{
			Org: org, ID: numbered[core.OrderID](n), State: core.OrderQueued, AttemptsAllowed: 1, ParentOrder: parent, ParentRun: r, RootOrder: parent, Depth: 1,
		}))
	}
	closeSub := func(n uint64) { w.must(w.db.MoveOrder(org, numbered[core.OrderID](n), core.OrderCancelled)) }
	wakes := func(want bool) {
		t.Helper()
		if woke, err := w.db.WakeParent(org, parent); err != nil || woke != want {
			t.Errorf("WakeParent = %t, %v; want %t", woke, err, want)
		}
	}
	in := parkInput(parent, r)
	in.Reason = core.ParkSubJob

	closeSub(2)
	wakes(false) // it runs, and one is open
	w.must(w.st.Park(ctx, f, in))
	if due := w.runRow(r).DueAt; !due.IsZero() {
		t.Errorf("the parent is due at %v while a sub-job is open", due)
	}
	wakes(false)
	closeSub(3)
	wakes(true)
	wakes(false) // a repeat
	if due := w.runRow(r).DueAt; !due.Equal(w.db.Now()) {
		t.Errorf("the parent is due at %v, want now", due)
	}

	// All sub-jobs were over before the parent parked: nobody wakes it later, so the park does.
	w.must(w.db.ResumeRun(org, r, nil))
	w.begin(f, r)
	w.clock.advance(time.Second)
	wakes(false)
	w.must(w.st.Park(ctx, f, in))
	if due := w.runRow(r).DueAt; !due.Equal(w.db.Now()) {
		t.Errorf("the parent is due at %v, want now", due)
	}

	// A run that waits for a person is not woken by a sub-job.
	w.must(w.db.ResumeRun(org, r, nil))
	w.begin(f, r)
	w.must(w.st.Park(ctx, f, parkInput(parent, r)))
	wakes(false)
}

// A person says what became of an unknown change (FG33). The answer counts once, only while the run waits for it, only
// within the organization, and never for a command of a sandbox.
func testPersonDecidesAnUnknownChange(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(f, r)
	plans := make([]runstate.ChangePlan, 4)
	for i := range plans {
		plans[i] = change(o, r, f.Epoch, 1, uint16(i+1), core.ScopeInside)
	}
	const first, second, sandboxed, planned = 0, 1, 2, 3
	plans[sandboxed].Sandbox = true
	_, err := w.st.PlanChanges(ctx, f, org, plans, runstate.Flags{})
	w.must(err)
	for _, p := range plans[:planned] {
		w.must(w.st.SettleChange(ctx, f, org, p.Key, core.ChangeUnknown, ""))
	}
	refused := func(why string, key core.ToolKey, by core.OrgID, result string, want error) {
		t.Helper()
		before, err := w.st.ChangesOfOrder(ctx, org, o)
		w.must(err)
		if err := w.db.DecideChange(by, key, true, result); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", why, err, want)
		}
		after, err := w.st.ChangesOfOrder(ctx, org, o)
		w.must(err)
		if !reflect.DeepEqual(before, after) {
			t.Errorf("%s: the rows changed: %+v", why, after)
		}
	}
	refused("the run goes on working", plans[first].Key, org, "made", runstate.ErrState)
	in := parkInput(o, r)
	in.Reason = core.ParkApproval
	w.must(w.st.Park(ctx, f, in))
	refused("the run waits for something else", plans[first].Key, org, "made", runstate.ErrState)
	w.must(w.db.ResumeRun(org, r, nil))
	w.begin(f, r)
	in.Reason = core.ParkChangeUnknown
	w.must(w.st.Park(ctx, f, in))

	refused("another organization", plans[first].Key, core.OrgID{0xb2}, "made", runstate.ErrNotFound)
	refused("a command of a sandbox", plans[sandboxed].Key, org, "made", runstate.ErrInput)
	refused("a change that is not unknown", plans[planned].Key, org, "made", runstate.ErrState)
	refused("a change without its result", plans[first].Key, org, "", runstate.ErrInput)

	w.must(w.db.DecideChange(org, plans[first].Key, true, "made"))
	if due := w.runRow(r).DueAt; !due.IsZero() {
		t.Errorf("the run is due at %v although a change is still unknown", due)
	}
	w.must(w.db.DecideChange(org, plans[second].Key, false, ""))
	if due := w.runRow(r).DueAt; !due.Equal(w.db.Now()) {
		t.Errorf("the run is due at %v, want now", due)
	}
	refused("a change that is decided", plans[first].Key, org, "made", runstate.ErrState)
	rows, err := w.st.ChangesOfOrder(ctx, org, o)
	w.must(err)
	if rows[first].State != core.ChangeDone || rows[first].ResultRef != "made" || rows[second].State != core.ChangeRefused || rows[sandboxed].State != core.ChangeUnknown {
		t.Errorf("the rows are %+v", rows)
	}
	if !rows[first].ByPerson || !rows[second].ByPerson || rows[sandboxed].ByPerson || rows[planned].ByPerson {
		t.Errorf("the rows do not say which changes a person decided: %+v", rows)
	}
	w.must(w.st.SettleChange(ctx, f, org, plans[planned].Key, core.ChangeRefused, ""))
	rows, err = w.st.ChangesOfOrder(ctx, org, o)
	w.must(err)
	if rows[planned].State != core.ChangeRefused || rows[planned].ByPerson {
		t.Errorf("a refusal of the engine looks like the answer of a person: %+v", rows[planned])
	}
	if !rows[sandboxed].Sandbox || rows[first].Sandbox {
		t.Errorf("the rows do not say which call works in the sandbox: %+v", rows)
	}
}

// Run reads a run in any state, also one that has ended and one of another copy's shard, and never one of another
// organization.
func testRunIsReadInEveryState(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	read := func(want core.RunState) {
		t.Helper()
		kept, found := w.db.Run(org, r)
		if row, err := w.st.Run(ctx, org, r); err != nil || !found || row.State != want || !reflect.DeepEqual(row, kept) {
			t.Errorf("Run = %+v, %v; want a run that is %s, the row %+v (found: %t)", row, err, want, kept, found)
		}
	}
	read(core.RunPlaced)
	w.begin(f, r)
	_, err := w.st.EndRun(ctx, f, doneInput(o, r))
	w.must(err)
	read(core.RunEnded)
	if _, err := w.st.Run(ctx, core.OrgID{0xb2}, r); !errors.Is(err, runstate.ErrNotFound) {
		t.Errorf("another organization read the run: %v", err)
	}
}

// A change that was made and whose result is lost waits for a person too (FG33). The answer "go on" leaves the row done and
// without a result, the run wakes when nothing is left to answer, and one answer is taken. An owner that knows the result
// again before the person answers ends the question.
func testPersonGoesOnWithoutALostResult(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	f := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(f, r)
	const lost, known, unknown = 0, 1, 2
	plans := make([]runstate.ChangePlan, 3)
	for i := range plans {
		plans[i] = change(o, r, f.Epoch, 1, uint16(i+1), core.ScopeInside)
	}
	_, err := w.st.PlanChanges(ctx, f, org, plans, runstate.Flags{})
	w.must(err)
	rows := func() []runstate.ChangeRow {
		t.Helper()
		out, err := w.st.ChangesOfOrder(ctx, org, o)
		w.must(err)
		return out
	}
	if err := w.st.MarkResultLost(ctx, f, org, plans[lost].Key); !errors.Is(err, runstate.ErrState) {
		t.Errorf("the result of a change that was not made is lost: %v", err)
	}
	for _, p := range plans[:unknown] {
		w.must(w.st.SettleChange(ctx, f, org, p.Key, core.ChangeDone, ""))
		w.must(w.st.MarkResultLost(ctx, f, org, p.Key))
		w.must(w.st.MarkResultLost(ctx, f, org, p.Key)) // a repeat changes nothing
	}
	w.must(w.st.SettleChange(ctx, f, org, plans[unknown].Key, core.ChangeUnknown, ""))
	in := parkInput(o, r)
	in.Reason = core.ParkChangeUnknown
	w.must(w.st.Park(ctx, f, in))

	// The owner of the tool answers first: nobody is asked about this row any more.
	w.must(w.db.ResumeRun(org, r, nil))
	w.begin(f, r)
	w.must(w.st.SettleChange(ctx, f, org, plans[known].Key, core.ChangeDone, ""))
	w.must(w.st.Park(ctx, f, in))
	if err := w.db.DecideChange(org, plans[known].Key, true, ""); !errors.Is(err, runstate.ErrState) {
		t.Errorf("a person answers after the owner: %v", err)
	}

	w.must(w.db.DecideChange(org, plans[unknown].Key, false, ""))
	if due := w.runRow(r).DueAt; !due.IsZero() {
		t.Errorf("the run is due at %v although a result is still lost", due)
	}
	w.must(w.db.DecideChange(org, plans[lost].Key, true, ""))
	if due := w.runRow(r).DueAt; !due.Equal(w.db.Now()) {
		t.Errorf("the run is due at %v, want now", due)
	}
	if err := w.db.DecideChange(org, plans[lost].Key, true, ""); !errors.Is(err, runstate.ErrState) {
		t.Errorf("a second answer: %v", err)
	}
	got := rows()[lost]
	if got.State != core.ChangeDone || !got.ResultLost || !got.ByPerson || got.ResultRef != "" || got.SettledAt.IsZero() {
		t.Errorf("the row of the answer is %+v", got)
	}
}
