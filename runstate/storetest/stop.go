package storetest

import (
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// failedInput is the end of a run that failed and asks for another attempt.
func failedInput(o core.OrderID, r core.RunID) runstate.EndInput {
	return runstate.EndInput{Org: org, Run: r, Order: o, Outcome: core.OutcomeFailed, OrderState: core.OrderQueued, LastEpoch: 1, LastNumber: 9}
}

// proofInput is the end of a run whose work waits for its proof.
func proofInput(o core.OrderID, r core.RunID) runstate.EndInput {
	in := failedInput(o, r)
	in.Outcome, in.OrderState = core.OutcomeWaitingForProof, core.OrderWaitingForProof
	return in
}

// stops is the way a test stores a stop: it keeps the runs it was asked to store one for.
type stops []core.RunID

func (s *stops) put(run core.RunID) error {
	*s = append(*s, run)
	return nil
}

func stopInput(o core.OrderID, opening int32) runstate.StopInput {
	return runstate.StopInput{Org: org, Order: o, Opening: opening, Cause: "stopped", Detail: "by a person"}
}

func (w *world) stop(o core.OrderID, opening int32, s *stops) runstate.StopResult {
	w.t.Helper()
	res, err := w.db.StopOrder(stopInput(o, opening), s.put)
	w.must(err)
	return res
}

func (w *world) end(f core.Fence, in runstate.EndInput) {
	w.t.Helper()
	_, err := w.st.EndRun(ctx, f, in)
	w.must(err)
}

// noAttempt checks that the order gets no further place.
func (w *world) noAttempt(o core.OrderID) {
	w.t.Helper()
	err := w.db.PlaceRun(runstate.RunRow{Org: org, ID: numbered[core.RunID](99), Order: o, Loop: core.LoopEngine, Manifest: []byte(`{}`)})
	if !errors.Is(err, runstate.ErrState) {
		w.t.Errorf("PlaceRun = %v, want ErrState", err)
	}
}

func (w *world) closedByRequest(o core.OrderID, state core.OrderState) {
	w.t.Helper()
	row := w.orderRow(o)
	if row.State != state || row.CloseCause != "stopped" || row.CloseDetail != "by a person" || row.ClosedAt.IsZero() || row.DueKind != 0 {
		w.t.Errorf("the order is %s with cause %q and detail %q, closed at %v; want %s by the request", row.State, row.CloseCause, row.CloseDetail, row.ClosedAt, state)
	}
}

// A person asks to stop, and the run fails or is superseded before it has read the stop: the order is not tried again.
func testARequestToCloseStandsOverTheEndOfTheRun(t *testing.T, mk Maker) {
	for _, outcome := range []core.Outcome{core.OutcomeFailed, core.OutcomeSuperseded} {
		t.Run(outcome.String(), func(t *testing.T) {
			w := newWorld(t, mk, 1)
			a := w.take(copyA)
			o := w.order(1)
			r := w.place(o, 1)
			w.begin(a, r)
			var s stops
			if res := w.stop(o, 1, &s); res.Run != r || res.State != core.OrderRunning || res.Stale {
				t.Fatalf("StopOrder = %+v, want the run that lives", res)
			}
			if len(s) != 1 || s[0] != r || w.runRow(r).SignalSeq != 1 {
				t.Fatalf("stored %v, signal count %d; want one stop of the run", s, w.runRow(r).SignalSeq)
			}
			in := failedInput(o, r)
			in.Outcome = outcome
			w.end(a, in)
			w.closedByRequest(o, core.OrderNotFinished)
			w.noAttempt(o)
		})
	}
}

// Work that is finished is not thrown away: the end of a run with a standing request leaves done and waiting for proof.
func testARequestToCloseKeepsFinishedWork(t *testing.T, mk Maker) {
	for state, input := range map[core.OrderState]func(core.OrderID, core.RunID) runstate.EndInput{
		core.OrderDone: doneInput, core.OrderWaitingForProof: proofInput,
	} {
		t.Run(state.String(), func(t *testing.T) {
			w := newWorld(t, mk, 1)
			a := w.take(copyA)
			o := w.order(1)
			r := w.place(o, 1)
			w.begin(a, r)
			var s stops
			w.stop(o, 1, &s)
			w.end(a, input(o, r))
			if got := w.orderRow(o).State; got != state {
				t.Fatalf("the order is %s, want %s", got, state)
			}
			before := w.written()
			if res := w.stop(o, 1, &s); res != (runstate.StopResult{State: state}) || w.written() != before {
				t.Errorf("a stop of finished work answers %+v and writes %+v", res, w.written())
			}
		})
	}
}

// The proof under way may still finish an order that waits for it, so the step leaves its state and records the request.
// Sent back by a program it closes without a further attempt; a person who sends it back takes the request away.
func testStopOfAnOrderThatWaitsForProofIsRecorded(t *testing.T, mk Maker) {
	for _, byPerson := range []bool{true, false} {
		t.Run(map[bool]string{true: "a person", false: "a program"}[byPerson], func(t *testing.T) {
			w := newWorld(t, mk, 1)
			a := w.take(copyA)
			o := w.order(1)
			r := w.place(o, 1)
			w.begin(a, r)
			w.end(a, proofInput(o, r))
			var s stops
			if res := w.stop(o, 1, &s); res != (runstate.StopResult{State: core.OrderWaitingForProof}) {
				t.Errorf("StopOrder = %+v", res)
			}
			if row := w.orderRow(o); row.State != core.OrderWaitingForProof || row.CloseCause == "" || len(s) != 0 {
				t.Errorf("the order is %s with cause %q, stored %v; want the request recorded and nothing else", row.State, row.CloseCause, s)
			}
			if byPerson {
				w.must(w.db.MoveOrderByPerson(org, o, core.OrderQueued))
				w.place(o, 2)
				return
			}
			w.must(w.db.MoveOrder(org, o, core.OrderQueued))
			w.closedByRequest(o, core.OrderNotFinished)
			w.noAttempt(o)
		})
	}
}

// Only a person who opens a closed order again takes the request away. A program cannot start another attempt that way.
func testOnlyAPersonOpensAStoppedOrderAgain(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	o := w.order(1)
	var s stops
	w.stop(o, 1, &s)
	closed, before := w.orderRow(o).ClosedAt, w.written()
	w.clock.advance(time.Minute)
	if err := w.db.MoveOrder(org, o, core.OrderQueued); !errors.Is(err, runstate.ErrState) {
		t.Errorf("MoveOrder = %v, want ErrState", err)
	}
	if row := w.orderRow(o); row.State != core.OrderCancelled || !row.ClosedAt.Equal(closed) || row.Opening != 1 || w.written() != before {
		t.Errorf("a program left the order %s at opening %d, closed at %v, writes %+v", row.State, row.Opening, row.ClosedAt, w.written())
	}
	w.noAttempt(o)
	w.must(w.db.MoveOrderByPerson(org, o, core.OrderQueued))
	if row := w.orderRow(o); row.State != core.OrderQueued || row.CloseCause != "" || row.Opening != 2 {
		t.Errorf("a person left the order %s with cause %q at opening %d", row.State, row.CloseCause, row.Opening)
	}
}

// Between two attempts there is no run to signal: the step closes the order itself.
func testStopBetweenTwoAttemptsClosesTheOrder(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	a := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(a, r)
	w.end(a, failedInput(o, r))
	var s stops
	res := w.stop(o, 1, &s)
	if res != (runstate.StopResult{State: core.OrderCancelled}) || len(s) != 0 {
		t.Fatalf("StopOrder = %+v, stored %v; want the order closed and no signal", res, s)
	}
	w.closedByRequest(o, core.OrderCancelled)
	w.noAttempt(o)
	before := w.written()
	if again := w.stop(o, 1, &s); again != res || w.written() != before {
		t.Errorf("a repeat answers %+v after %+v, and writes %+v", again, res, w.written())
	}
}

func testStopRepeatedWritesNothing(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	a := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.begin(a, r)
	var s stops
	res := w.stop(o, 1, &s)
	before := w.written()
	if again := w.stop(o, 1, &s); again != res || w.written() != before || len(s) != 1 || w.runRow(r).SignalSeq != 1 {
		t.Errorf("a repeat answers %+v after %+v, stored %v, signal count %d", again, res, s, w.runRow(r).SignalSeq)
	}
}

// A request names the opening it was made for: a late one never closes an order that was opened again.
func testStopForAnOlderOpeningChangesNothing(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	w.take(copyA)
	o := w.order(1)
	var s stops
	w.stop(o, 1, &s)
	w.must(w.db.MoveOrderByPerson(org, o, core.OrderQueued))
	if row := w.orderRow(o); row.Opening != 2 || row.CloseCause != "" || row.CloseDetail != "" {
		t.Fatalf("opened again, the order is at opening %d with cause %q; want 2 and none", row.Opening, row.CloseCause)
	}
	before := w.written()
	res := w.stop(o, 1, &s)
	if res != (runstate.StopResult{State: core.OrderQueued, Stale: true}) || w.written() != before {
		t.Errorf("StopOrder = %+v, writes %+v; want nothing changed", res, w.written())
	}
	w.place(o, 2)
}

func testStopWritesNothingWhenTheStopIsNotStored(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	before, lost := w.written(), errors.New("no table")
	_, err := w.db.StopOrder(stopInput(o, 1), func(core.RunID) error { return lost })
	if !errors.Is(err, lost) || w.written() != before || w.orderRow(o).CloseCause != "" || w.runRow(r).SignalSeq != 0 {
		t.Errorf("StopOrder = %v, the order has cause %q", err, w.orderRow(o).CloseCause)
	}
}

// A draft that was refused is done again. A person who asks for that is younger than an older request to stop; a program
// that does it is not, so the request closes the order.
func testSendingBackClearsTheRequestOnlyForAPerson(t *testing.T, mk Maker) {
	for _, byPerson := range []bool{true, false} {
		t.Run(map[bool]string{true: "a person", false: "a program"}[byPerson], func(t *testing.T) {
			w := newWorld(t, mk, 1)
			a := w.take(copyA)
			o := w.order(1)
			r := w.place(o, 1)
			w.begin(a, r)
			var s stops
			w.stop(o, 1, &s)
			w.end(a, proofInput(o, r))
			if byPerson {
				w.must(w.db.MoveOrderByPerson(org, o, core.OrderQueued))
				if row := w.orderRow(o); row.State != core.OrderQueued || row.CloseCause != "" || row.CloseDetail != "" || row.Opening != 1 {
					t.Fatalf("the order is %s with cause %q at opening %d", row.State, row.CloseCause, row.Opening)
				}
				w.place(o, 2)
				return
			}
			w.must(w.db.MoveOrder(org, o, core.OrderQueued))
			w.closedByRequest(o, core.OrderNotFinished)
			w.noAttempt(o)
		})
	}
}

// The sign of life is that of the copy and not of the run. A run that was placed and never begun was not worked on, however
// long the copy lived; a running one is paid up to the last sign.
func testACrashBeforeTheBeginHoldsNoTime(t *testing.T, mk Maker) {
	for _, begun := range []bool{false, true} {
		t.Run(map[bool]string{false: "placed", true: "running"}[begun], func(t *testing.T) {
			w := newWorld(t, mk, 1)
			a := w.take(copyA)
			o := w.order(1)
			r := w.place(o, 1)
			if begun {
				w.begin(a, r)
			}
			w.clock.advance(20 * time.Second)
			w.renew(copyA)
			w.clock.advance(20 * time.Second)
			w.renew(copyA)
			sign := w.db.Now()
			w.clock.advance(3 * lease)
			b := w.take(copyB)
			w.must(w.st.CrashInterval(ctx, b, runstate.CrashInput{Org: org, Run: r, DeadCopy: copyA, EndedAt: sign}))
			want := int64(0)
			if begun {
				want = 40
			}
			if got := w.intervals(r)[0]; runstate.WholeSeconds(got.EndedAt.Sub(got.StartedAt)) != want || got.Cause != core.IntervalCrash {
				t.Errorf("the interval of copy A is %+v, want %d s ended by a crash", got, want)
			}
			if spent, err := w.st.SpentSeconds(ctx, org, o); err != nil || spent != want {
				t.Errorf("SpentSeconds = %d, %v; want %d", spent, err, want)
			}
		})
	}
}

func testStopRefusesAHalfRequest(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	o := w.order(1)
	full := stopInput(o, 1)
	for name, breaks := range map[string]func(*runstate.StopInput){
		"no organization": func(in *runstate.StopInput) { in.Org = core.OrgID{} },
		"no order":        func(in *runstate.StopInput) { in.Order = core.OrderID{} },
		"no opening":      func(in *runstate.StopInput) { in.Opening = 0 },
		"no cause":        func(in *runstate.StopInput) { in.Cause = "" },
	} {
		in := full
		breaks(&in)
		if _, err := w.db.StopOrder(in, new(stops).put); !errors.Is(err, runstate.ErrInput) {
			t.Errorf("%s: StopOrder = %v, want ErrInput", name, err)
		}
	}
	if got := w.orderRow(o).State; got != core.OrderQueued {
		t.Errorf("the order is %s", got)
	}
}

// A placed run that waits for its turn among the runs that are taken up alone was never begun: the pause holds no time,
// however long the copy before lived.
func testAPauseBeforeTheBeginHoldsNoTime(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.clock.advance(40 * time.Second)
	w.renew(copyA)
	sign := w.db.Now()
	w.clock.advance(3 * lease)
	b := w.take(copyB)
	w.must(w.st.PauseInterval(ctx, b, org, r, sign))
	if spent, err := w.st.SpentSeconds(ctx, org, o); err != nil || spent != 0 {
		t.Errorf("SpentSeconds = %d, %v; want 0", spent, err)
	}
}

// A request that stands on an order keeps it from a place (FG41), whatever else would let it have one.
func testPlaceRunRefusesAnOrderWithARequestToClose(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	w.take(copyA)
	o := w.order(1)
	w.must(w.db.KeepRequest(org, o, "person"))
	before := w.written()
	err := w.db.PlaceRun(runstate.RunRow{Org: org, ID: numbered[core.RunID](1), Order: o, Loop: core.LoopEngine, Manifest: []byte(`{}`)})
	if !errors.Is(err, runstate.ErrState) {
		t.Errorf("PlaceRun = %v, want ErrState", err)
	}
	if w.written() != before || w.orderRow(o).State != core.OrderQueued {
		t.Errorf("the refused place wrote: %s", w.written())
	}
}

// A stop before the begin ends a placed run: its wait for a place is nobody's time (FG42).
func testAnEndBeforeTheBeginHoldsNoTime(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	a := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.clock.advance(40 * time.Second)
	res, err := w.st.EndRun(ctx, a, runstate.EndInput{Org: org, Run: r, Order: o, Outcome: core.OutcomeStopped, OrderState: core.OrderNotFinished})
	w.must(err)
	if res.IntervalSeconds != 0 || res.SpentSeconds != 0 {
		t.Errorf("EndRun = %+v; want no held time", res)
	}
	w.noTime(o, r, core.IntervalEnded)
}

// The present holder pauses its own interval of a run that it has not begun.
func testAPauseOfTheHoldersOwnIntervalBeforeTheBeginHoldsNoTime(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	a := w.take(copyA)
	o := w.order(1)
	r := w.place(o, 1)
	w.clock.advance(40 * time.Second)
	w.must(w.st.PauseInterval(ctx, a, org, r, time.Time{}))
	w.noTime(o, r, core.IntervalParked)
}

// noTime checks that the run has one closed interval, without held time, and that its order is told none.
func (w *world) noTime(o core.OrderID, r core.RunID, cause core.IntervalEnd) {
	w.t.Helper()
	list := w.db.Intervals(org, r)
	if len(list) != 1 || list[0].Cause != cause || !list[0].EndedAt.Equal(list[0].StartedAt) {
		w.t.Errorf("intervals = %+v; want one of no length with the cause %v", list, cause)
	}
	if spent, err := w.st.SpentSeconds(ctx, org, o); err != nil || spent != 0 {
		w.t.Errorf("SpentSeconds = %d, %v; want 0", spent, err)
	}
}
