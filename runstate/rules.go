package runstate

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
)

// This file holds the rules of the run store as pure functions: which moves a run, an
// order and a change may make, when a fence holds, when held time begins and ends, and
// which inputs are refused. Every store follows them, so that a store on a database and
// runstate/mem answer the same call in the same way. docs/architecture/ownership.md goes
// through the statements one by one.

// PrimaryGrace is how long ClaimShards gives nothing after the store changed its place
// (FG29). It is not shorter than a lease: a holder whose last renewal was lost with the
// old place has time to renew at the new one before anybody takes its shards.
const PrimaryGrace = 10 * time.Second

// ErrNotFound is returned when the organization has no order, run or change with this id,
// or the installation has no such shard.
var ErrNotFound = errors.New("runstate: not found")

// ErrInput is wrapped by every refusal of an input that is wrong by itself, whatever the
// store holds. The caller has a fault; a repeat gives the same answer.
var ErrInput = errors.New("runstate: refused input")

// ErrState is wrapped by every refusal of a step that the present state does not allow,
// for example parking a run that has ended. Nothing was written.
var ErrState = errors.New("runstate: the state does not allow this step")

// ShardRow is who holds one run shard, and who held it before (FG29). The epoch only rises;
// it stays when the shard becomes free. Claimed and Released are the only ways it changes.
type ShardRow struct {
	Shard   core.RunShard
	Holder  core.CopyID // zero when the shard is free
	Epoch   core.Epoch
	TakenAt time.Time // zero when the shard is free

	Previous      core.CopyID // the last holder that died or gave the shard away; zero when there was none
	PreviousEpoch core.Epoch  // the epoch it held the shard under
	ReleasedAt    time.Time   // when it gave the shard away; zero when the shard was taken from it
}

// Claimed returns the row after a copy claimed the shard at the store's time now (FG29).
// Whoever released a free shard stays named, with the time of the release. When the shard
// still has a holder, its lease is over: it becomes the holder before, and it released
// nothing.
func (s ShardRow) Claimed(by core.CopyID, now time.Time) ShardRow {
	if !s.Holder.IsZero() {
		s.Previous, s.PreviousEpoch, s.ReleasedAt = s.Holder, s.Epoch, time.Time{}
	}
	s.Holder, s.TakenAt = by, now
	s.Epoch++
	return s
}

// Released returns the row after its holder gave the shard away at the store's time now
// (FG29).
func (s ShardRow) Released(now time.Time) ShardRow {
	s.Previous, s.PreviousEpoch, s.ReleasedAt = s.Holder, s.Epoch, now
	s.Holder, s.TakenAt = core.CopyID{}, time.Time{}
	return s
}

// Grant returns the grant the holder of the shard has (FG29): ClaimShards and ShardsOf give
// the same one.
func (s ShardRow) Grant() ShardGrant {
	return ShardGrant{
		Shard:         s.Shard,
		Epoch:         s.Epoch,
		Previous:      s.Previous,
		PreviousEpoch: s.PreviousEpoch,
		TakenAt:       s.TakenAt,
		ReleasedAt:    s.ReleasedAt,
	}
}

// Takeover reports whether the shard was taken from a copy whose lease was over (FG29,
// FG30). When it is false, the copy before gave the shard away at ReleasedAt, or nobody ever
// held it.
func (g ShardGrant) Takeover() bool { return !g.Previous.IsZero() && g.ReleasedAt.IsZero() }

// HeldBy reports whether the fence holds: the shard is the fence's shard and is held by
// its copy under its epoch (FG29, FG33). A free shard is held by nobody, also not by a
// fence that names no copy.
func (s ShardRow) HeldBy(f core.Fence) bool {
	return !s.Holder.IsZero() && s.Shard == f.Shard && s.Holder == f.Copy && s.Epoch == f.Epoch
}

// LeaseOver reports whether a lease that ends at until is over at the store's time now
// (FG29). A lease that does not exist has a zero end and is over.
func LeaseOver(until, now time.Time) bool { return !now.Before(until) }

// IntervalRow is one stretch of time in which a run held its place (FG41, FG42). A run
// that is placed or running has one open interval, or none while it waits for its turn
// among the runs that are taken up alone (Store.PauseInterval); a parked or ended run has
// none. Both ends are times of the store's clock.
type IntervalRow struct {
	Attempt        int16
	Segment        int16 // from 1 within the attempt
	StartedAt      time.Time
	EndedAt        time.Time        // zero while open
	Cause          core.IntervalEnd // zero while open
	SandboxSeconds int64            // noted beside the held time and never a part of it
	Copy           core.CopyID      // the copy that held the shard when the interval began
}

// Open reports whether the run still holds its place in this interval.
func (iv IntervalRow) Open() bool { return iv.EndedAt.IsZero() }

// Held returns the length of a closed interval; an open one counts as zero until it is
// closed (FG45).
func (iv IntervalRow) Held() time.Duration {
	if iv.Open() {
		return 0
	}
	return max(iv.EndedAt.Sub(iv.StartedAt), 0)
}

// WholeSeconds turns held time into the seconds the store reports. Lengths are added
// first and cut to whole seconds once, at the end: cutting each interval would lose up to
// a second for every time a run parked.
func WholeSeconds(held time.Duration) int64 { return int64(held / time.Second) }

// IntervalEndAt returns where an interval closed at the store's time now ends. It is never
// before its start, also when the store's clock was set back.
func IntervalEndAt(started, now time.Time) time.Time {
	if now.Before(started) {
		return started
	}
	return now
}

// CrashEndAt returns where the interval of a dead copy ends: at its last sign of life,
// but not before the interval began and not after now (FG42). The sign of life may be the
// time of a journal entry, which a copy's own clock wrote; the store does not trust it
// beyond these bounds.
func CrashEndAt(started, lastSign, now time.Time) time.Time {
	end := IntervalEndAt(started, now)
	if lastSign.Before(end) {
		end = lastSign
	}
	return IntervalEndAt(started, end)
}

// CrashClosed reports whether the open interval began under the present holder of the
// shard: it belongs to that copy and began when the copy took the shard or later. Then
// CrashInterval has nothing to close, and a repeat after a lost answer changes nothing
// (FG42). The copy alone does not decide it: a copy can give a shard away and take it back
// from a copy that died, and then the open interval is still its own old one. Both times
// are the store's. The dead copy's last sign of life does not decide it either: it can be
// older than the interval, or come from a clock that runs ahead.
func CrashClosed(open IntervalRow, shard ShardRow) bool {
	return open.Copy == shard.Holder && !open.StartedAt.Before(shard.TakenAt)
}

// NeedsHolder reports whether RunsOfShard returns the run: it is placed or running, it is
// parked and due, or it is parked and has a signal nobody applied (FG50, FP5). An ended
// run needs nobody, also when a signal reached it too late.
func NeedsHolder(r RunRow, now time.Time) bool {
	switch r.State {
	case core.RunPlaced, core.RunRunning:
		return true
	case core.RunParked:
		due := !r.DueAt.IsZero() && !now.Before(r.DueAt)
		return due || r.SignalSeq > r.SignalApplied
	}
	return false
}

// RunMayMove reports whether a run may go from one state to the other (FG28, FG50). A
// parked run ends without a place (FP5); to work again it is placed again. A placed run is
// begun before it can park or end.
func RunMayMove(from, to core.RunState) bool {
	switch from {
	case core.RunPlaced:
		return to == core.RunRunning || to == core.RunEnded // ended: stopped before anybody began it
	case core.RunRunning:
		return to == core.RunParked || to == core.RunEnded
	case core.RunParked:
		return to == core.RunPlaced || to == core.RunEnded
	}
	return false
}

// RunMayPark reports whether a run in the state from may park for the reason why (Store.Park). Parking is a move of
// RunMayMove, with one exception (FG29): a placed run whose job handle cannot be opened parks with
// core.ParkHandleUnavailable, because it cannot be begun.
func RunMayPark(from core.RunState, why core.ParkReason) bool {
	return RunMayMove(from, core.RunParked) || from == core.RunPlaced && why == core.ParkHandleUnavailable
}

// OrderMayMove reports whether an order may go from one state to the other (FG11, RC80).
// It covers the whole life of an order, also the moves a platform makes outside the engine.
//
//   - Done is final: it is reached once and never left.
//   - Not finished and cancelled are left only when the order is opened again for another
//     attempt (RC78).
//   - Running to not released is the way back of RC80. That it happens once per order is
//     kept by whoever releases orders.
//   - Waiting for proof to queued is a refused draft that is done again in the same order
//     (RC86).
func OrderMayMove(from, to core.OrderState) bool {
	switch from {
	case core.OrderNotReleased:
		return to == core.OrderQueued || to == core.OrderNotFinished || to == core.OrderCancelled
	case core.OrderQueued:
		return to == core.OrderRunning || to == core.OrderNotFinished || to == core.OrderCancelled
	case core.OrderRunning:
		return to != core.OrderRunning && to >= core.OrderNotReleased && to <= core.OrderCancelled
	case core.OrderParked:
		return to == core.OrderQueued || to == core.OrderRunning ||
			to == core.OrderNotFinished || to == core.OrderCancelled
	case core.OrderWaitingForProof:
		return to == core.OrderQueued || to == core.OrderDone ||
			to == core.OrderNotFinished || to == core.OrderCancelled
	case core.OrderNotFinished, core.OrderCancelled:
		return to == core.OrderQueued
	}
	return false
}

// Join returns the flags with those of other added (FG51). Nothing is ever taken away, and each host stands once, sorted, so
// that every store keeps the same list. The result shares no memory with the two.
func (f Flags) Join(other Flags) Flags {
	hosts := slices.Concat(f.Hosts, other.Hosts)
	slices.Sort(hosts)
	return Flags{PrivateRead: f.PrivateRead || other.PrivateRead, Hosts: slices.Compact(hosts)}
}

// Holds reports whether joining other would change nothing (FG51).
func (f Flags) Holds(other Flags) bool {
	if other.PrivateRead && !f.PrivateRead {
		return false
	}
	return !slices.ContainsFunc(other.Hosts, func(host string) bool { return !slices.Contains(f.Hosts, host) })
}

// CheckPlace refuses an order that would leave its job tree unknown (FG49, FG58). Every store and every platform asks it before
// it takes an order in, with the order above and the run that placed it as the store has them, in the same step:
//
//   - a sub-job names the run that placed it, and that is a run of the order above;
//   - that run has not ended (ErrPlacerEnded): its end took its open sub-jobs along, and another attempt can work already;
//   - a sub-job belongs to the tree of the order above;
//   - an order that is no sub-job names no run.
//
// parent and placer are not looked at for an order that is no sub-job. A row that was not found is given as the zero row.
func CheckPlace(o OrderRow, parent OrderRow, placer RunRow) error {
	switch {
	case o.ParentOrder.IsZero() && !o.ParentRun.IsZero():
		return refused("an order that is no sub-job was placed by no run")
	case o.ParentOrder.IsZero():
		return nil
	case o.ParentRun.IsZero():
		return refused("a sub-job names the run that placed it")
	case placer.Org != o.Org || placer.ID != o.ParentRun || placer.Order != o.ParentOrder:
		return refused("the run that placed a sub-job is a run of the order above it")
	case parent.Org != o.Org || parent.ID != o.ParentOrder || parent.RootOrder != o.RootOrder:
		return refused("a sub-job belongs to the job tree of the order above it")
	case placer.State == core.RunEnded:
		return fmt.Errorf("%w, so it places no sub-job any more", ErrPlacerEnded)
	}
	return nil
}

// ErrPlacerEnded is returned when a sub-job would begin to be open after the run that placed it has ended: when it is taken in
// (CheckPlace) and when it is opened again (CheckMove). It wraps ErrState. The run never comes back, so a repeat gets the same answer.
var ErrPlacerEnded = fmt.Errorf("%w: the run that placed the sub-job has ended", ErrState)

// CheckMove refuses a move of an order that comes from outside the engine (FG11, RC78): one that OrderMayMove does not allow, and a
// closed sub-job that is opened again after the run that placed it has ended (ErrPlacerEnded, FG49, FG58). Such a sub-job would
// work beside a later attempt of the order above, which can have placed the same work anew. The person opens the order above
// again, or gives the work anew, and the refusal says so.
//
// placer is the run that placed the order, read in the step that writes the move. It is not looked at for an order that is no sub-job.
// When it was not found it is the zero row, and the sub-job stays closed: nobody knows whether that run has ended.
func CheckMove(o OrderRow, placer RunRow, to core.OrderState) error {
	if !OrderMayMove(o.State, to) {
		return fmt.Errorf("%w: an order goes from %s to %s", ErrState, o.State, to)
	}
	if o.ParentOrder.IsZero() || !o.State.Closed() || to.Closed() {
		return nil
	}
	if o.ParentRun.IsZero() || placer.Org != o.Org || placer.ID != o.ParentRun || placer.State == core.RunEnded {
		return fmt.Errorf("%w: open the order above it again, or give the work anew", ErrPlacerEnded)
	}
	return nil
}

// LineOf returns the line of a run of an order (FG58). order gives the orders above; it is asked only for one that is not the
// root order, so for a sub-job of the root order nothing more is read. The line is empty when an order above is not found
// (ErrNotFound), when the run that placed one is not known, and when the way is too long or does not end at the root order. Every
// other error is returned.
func LineOf(run core.RunID, of OrderRow, order func(core.OrderID) (OrderRow, error)) (core.RunLine, error) {
	line := core.RunLine{{Order: of.ID, Run: run}}
	for at := of; at.ID != of.RootOrder; {
		if at.ParentOrder.IsZero() || at.ParentRun.IsZero() || len(line) == core.MaxRunLine {
			return nil, nil
		}
		line = append(line, core.PlacedRun{Order: at.ParentOrder, Run: at.ParentRun})
		if at.ParentOrder == of.RootOrder {
			break
		}
		var err error
		switch at, err = order(at.ParentOrder); {
		case errors.Is(err, ErrNotFound):
			return nil, nil
		case err != nil:
			return nil, err
		}
	}
	return line, nil
}

// MayBePayment reports whether the change counts as a payment that went out (FG58): it was made outside and not by a command of
// the sandbox, it moves money or nobody knows that it does not, and nobody said that it was never made. A row that is still
// planned counts, because its call can be on its way.
func (c ChangeRow) MayBePayment() bool {
	return c.Scope == core.ScopeOutside && !c.Sandbox && c.Money.Moves() && c.State != core.ChangeRefused
}

// KeepsWaiting reports whether an order holds a parent back that is parked with core.ParkSubJob: it is a sub-job of the
// parent and not closed (FG49).
func KeepsWaiting(parent core.OrderID, o OrderRow) bool {
	return !parent.IsZero() && o.ParentOrder == parent && !o.State.Closed()
}

// Along is what the end of a run does with one order (FG49, FG58).
type Along uint8

// What becomes of an order when a run ends.
const (
	// AlongNot leaves the order as it is.
	AlongNot Along = 0
	// AlongCancel closes the order as cancelled at once: nobody works on it.
	AlongCancel Along = 1
	// AlongStop sends the run of the order a stop. The run ends as stopped, and an order that is open closes as cancelled then
	// (CloseWith).
	AlongStop Along = 2
)

// TakenAlong says what the end of a run takes with it (FG49, FG58): every open order that this run placed, whatever the outcome
// of the run was. newest is the newest run of the order o, or the zero row when it never had one.
//
// An order that was closed from outside while its run worked is closed, but its run goes on until it is stopped. So AlongStop
// is the answer for it too, until that run has ended. The order itself stays as it was closed.
//
// It is asked in a step after the end, never in the end itself, as WakeParent is. That step sets OrderRow.PlacerEnded on every
// open order it takes along. A sweep repeats it for the orders whose placing run has ended, so nothing is lost when a process
// dies between the end and the step, or between the mark and the stop. The end of a run that was stopped so is an end like
// every other, and the rule holds for the orders that it placed.
//
// A run that is parked has not ended, and neither has one whose shard changes hands. A superseded run has.
func TakenAlong(ended RunRow, o OrderRow, newest RunRow) Along {
	switch {
	case ended.State != core.RunEnded || ended.ID.IsZero():
		return AlongNot
	case o.Org != ended.Org || o.ParentRun != ended.ID:
		return AlongNot
	case works(newest):
		return AlongStop
	case o.State.Closed():
		return AlongNot
	}
	return AlongCancel
}

// works reports whether the newest run of an order has not ended. The zero row stands for an order that never had a run.
func works(newest RunRow) bool { return !newest.ID.IsZero() && newest.State != core.RunEnded }

// ErrOpenBelow is returned when an order gets no place because an order below it is still open, or closed while its run has not ended
// (HoldsPlaceBack). It wraps ErrState. The order stays in the queue and is asked for again after OpenBelowRetry.
var ErrOpenBelow = fmt.Errorf("%w: an order below it is still open, or its run has not ended", ErrState)

// OpenBelowRetry is how long an order waits in the queue before it asks for a place again, after ErrOpenBelow. It is a guess.
const OpenBelowRetry = 5 * time.Second

// HoldsPlaceBack reports whether o gets no place because the order other is open or its run has not ended (FG49, FG58): for a
// root order every other order of its job tree, for a sub-job every order whose parent it is. newest is the newest run of other, or
// the zero row when it never had one: an order that was closed from outside can still have a run that works. Whoever gives places
// asks it for each of these orders, in the step that writes the run.
//
// So a later attempt starts only after everything that an earlier one placed has ended. It then sees all payments of
// the earlier one, and no two attempts of an order work at the same moment. The rule does not lean on TakenAlong, which only
// makes the wait short. It does not ask which attempt it is either: below the first one nothing is open.
//
// A sub-job waits only for the orders right below it. So for a sub-job "everything that an earlier one placed has ended" holds only
// while whoever takes orders in keeps the depth limit of RC77; CheckPlace does not look at Depth.
func HoldsPlaceBack(o, other OrderRow, newest RunRow) bool {
	if other.Org != o.Org || other.ID == o.ID || other.State.Closed() && !works(newest) {
		return false
	}
	if o.ParentOrder.IsZero() {
		return other.RootOrder == o.ID
	}
	return other.ParentOrder == o.ID
}

// CancelledWithPlacer reports whether the order was cancelled because the run that placed it ended (FG49, FG58). It has
// no result, so a later attempt that makes the same call places a new sub-job. An order that ended by itself, and one that a
// person cancelled, keep their result.
func (o OrderRow) CancelledWithPlacer() bool { return o.PlacerEnded && o.State == core.OrderCancelled }

// CheckStop refuses a request to close that breaks a rule by itself.
func CheckStop(in StopInput) error {
	switch {
	case in.Org.IsZero() || in.Order.IsZero():
		return refused("a request to close names its organization and order")
	case in.Opening < 1:
		return refused("a request to close names the opening of the order")
	case in.Cause == "":
		return refused("a request to close has a cause")
	}
	return nil
}

// ClosesAtOnce reports whether a request to close an order that has no run that lives closes it in the same step, as
// cancelled. Work that is finished is not thrown away: an order that is done or waits for proof stays in its state. The
// one that waits for proof keeps the request (AfterMove).
func (o OrderRow) ClosesAtOnce() bool {
	return o.State != core.OrderWaitingForProof && !o.State.Closed() && OrderMayMove(o.State, core.OrderCancelled)
}

// StaysStopped reports whether a move from outside the engine must leave the order as it is: the order is closed, a request
// to close it stands, a program makes the move and the order has no run that lives (works). Such an order keeps its first
// close (OrderAfterEnd), so the platform refuses the move and writes nothing. Only a person opens it again.
func (o OrderRow) StaysStopped(byPerson, works bool) bool {
	return o.State.Closed() && o.CloseCause != "" && !byPerson && !works
}

// AfterMove returns the order after a move from outside the engine, which OrderMayMove allows. byPerson says that a person
// makes the move and not a program; works says that the order has a run that has not ended. The time of the close and the
// due time are the caller's matter.
//
// A closed order that is opened again begins a new opening. Only a person takes a standing request to close away: by
// opening a closed order again, or by sending an order that waits for proof back to work, for this wish is younger. A
// program that moves an open order with a standing request and no run into the queue closes it as not finished, as the
// end of a stopped run does, so no further attempt starts. While a run lives its end does that (CloseWith). A closed order
// that StaysStopped is returned as it is.
func (o OrderRow) AfterMove(to core.OrderState, byPerson, works bool) OrderRow {
	if o.StaysStopped(byPerson, works) {
		return o
	}
	reopens := o.State.Closed() && !to.Closed()
	switch {
	case byPerson && (reopens || o.State == core.OrderWaitingForProof && to == core.OrderQueued):
		o.CloseCause, o.CloseDetail = "", ""
	case to == core.OrderQueued && o.CloseCause != "" && !works:
		to, reopens = core.OrderNotFinished, false
	}
	if reopens {
		o.Opening++
	}
	o.State = to
	return o
}

// CrashEndOf is where CrashInterval ends the open interval of a run in this state: at CrashEndAt, but at its own start
// for a run that is still placed, because nobody has worked in a run that had not begun (FG42).
func CrashEndOf(state core.RunState, started, lastSign, now time.Time) time.Time {
	if state == core.RunPlaced {
		return started
	}
	return CrashEndAt(started, lastSign, now)
}

// RunEndOf is where EndRun and Park end the open interval of a run in this state, at the store's time now: the interval of a
// run that is still placed ends at its own start, as with CrashEndOf and PauseEndOf, because nobody has worked in a run that
// had not begun (FG42). In every other state it ends now.
func RunEndOf(state core.RunState, started, now time.Time) time.Time {
	if state == core.RunPlaced {
		return started
	}
	return now
}

// CloseWith returns the state of the order o whose run ends with an outcome and asks for the state want. It is OrderAfterEnd,
// but an order whose placing run has ended (OrderRow.PlacerEnded) stays open for nobody: it is cancelled where it would go
// on, wait or be tried again, and when its run was stopped. Done stays done, and a run that failed by itself or came to a limit
// leaves it not finished (FG49).
//
// An order with a standing request to close (OrderRow.CloseCause) is not tried again: where it would go back into the
// queue it closes as not finished. Done stays done, and an order that waits for proof stays as it is.
//
// The order of a parked run can be closed by a run that had done its work, finished or waiting for proof: its close entry
// landed, the engine never heard so and parked it, and the end by that entry comes later. That order is parked, or not
// released while the run waits for a new quote (ParkQuote), or queued once the quote is approved. It is closed as if the run
// had not parked. No other move of such an order is added (OrderMayMove).
func (o OrderRow) CloseWith(outcome core.Outcome, want core.OrderState) (core.OrderState, error) {
	now := o.State
	done := outcome == core.OutcomeFinished || outcome == core.OutcomeWaitingForProof
	if done && (now == core.OrderParked || now == core.OrderNotReleased || now == core.OrderQueued) {
		now = core.OrderRunning
	}
	next, err := OrderAfterEnd(now, want)
	if err != nil || o.State.Closed() {
		return next, err
	}
	if !o.PlacerEnded {
		if o.CloseCause != "" && next == core.OrderQueued {
			return core.OrderNotFinished, nil
		}
		return next, nil
	}
	if !next.Closed() || outcome == core.OutcomeStopped {
		return core.OrderCancelled, nil
	}
	return next, nil
}

// OrderAfterEnd returns the state of an order whose run ends and asks for the state want.
// An order that is closed already keeps its first close, so that no order is closed twice
// (FG15): the run still ends, because a run of a closed order must not live on.
func OrderAfterEnd(now, want core.OrderState) (core.OrderState, error) {
	if now.Closed() || now == want {
		return now, nil
	}
	if !OrderMayMove(now, want) {
		return now, fmt.Errorf("%w: an order goes from %s to %s", ErrState, now, want)
	}
	return want, nil
}

// OutcomeAllows reports whether a run with this outcome may leave its order in this state
// (FG11, FG14, FG16). Only a finished run closes an order as done. Another attempt follows
// only a failure or a superseded run: a limit or a stop is not repeated by itself.
func OutcomeAllows(o core.Outcome, s core.OrderState) bool {
	switch o {
	case core.OutcomeFinished:
		return s == core.OrderDone
	case core.OutcomeWaitingForProof:
		return s == core.OrderWaitingForProof
	case core.OutcomeLimit:
		return s == core.OrderNotFinished
	case core.OutcomeStopped:
		return s == core.OrderNotFinished || s == core.OrderCancelled
	case core.OutcomeFailed:
		return s == core.OrderNotFinished || s == core.OrderQueued
	case core.OutcomeSuperseded:
		return s == core.OrderQueued
	}
	return false
}

// ChangeMayMove reports whether a change row may go from one state to the other (FG33,
// FG59). Done and refused are final. An unknown change can still become known.
func ChangeMayMove(from, to core.ChangeState) bool {
	switch from {
	case core.ChangePlanned:
		return to == core.ChangeDone || to == core.ChangeUnknown || to == core.ChangeRefused
	case core.ChangeUnknown:
		return to == core.ChangeDone || to == core.ChangeRefused
	}
	return false
}

// KeepsResult reports whether the reference of a result is stored with the change row: only for a change that was made, and
// only when no owner inside the platform can be asked for the result by key. That is an outside change (FG58) and a command
// of the sandbox, whose result is lost with the sandbox (FG39).
func KeepsResult(s core.Scope, sandbox bool, st core.ChangeState) bool {
	return (sandbox || s == core.ScopeOutside) && st == core.ChangeDone
}

// CheckLease refuses a lease input that no store can write (FG29).
func CheckLease(in LeaseInput) error {
	switch {
	case in.Copy.IsZero():
		return refused("a lease names no engine copy")
	case in.Length <= 0:
		return refused("a lease must have a length")
	}
	return nil
}

// CheckPark refuses a park input that breaks a rule by itself (FG50, RC80).
func CheckPark(in ParkInput) error {
	switch {
	case in.Org.IsZero() || in.Run.IsZero() || in.Order.IsZero():
		return refused("a park names its organization, run and order")
	case !in.Reason.Valid():
		return refused("a park names its reason")
	case in.OrderState != core.OrderParked && in.OrderState != core.OrderNotReleased:
		return refused("the order of a parked run is parked or not released")
	case in.DueKind != 0 && in.DueAt.IsZero():
		return refused("a due kind needs a due time")
	case len(in.Earlier.Keys) > MaxEarlier || in.Earlier.Count < len(in.Earlier.Keys):
		return refused("a park names at most 20 earlier changes, and counts all of them")
	}
	return nil
}

const (
	// MaxTries is the number at which a run is not taken up again (estimate, as the repeats of FG47).
	MaxTries int16 = 5
	// AloneFrom is the number from which a run is taken up after all others, alone among such runs.
	AloneFrom int16 = 2
	// GoOnTries is what the number is set to when a person says that a run which parked for ParkNoProgress goes on: it
	// gets three more tries, each of them alone.
	GoOnTries = AloneFrom
)

// CountedTry is the rule of Store.CountTry: tries is the number of the row, counted the epoch under which the store added
// last, now that of the fence. It returns the number and epoch to keep, and whether the run is spent.
func CountedTry(tries int16, counted, now core.Epoch) (next int16, under core.Epoch, spent bool) {
	switch {
	case counted == now:
		return tries, counted, false
	case tries >= MaxTries:
		return tries, counted, true
	}
	return tries + 1, now, false
}

// PauseEndOf is PausedAt for a run in this state: the interval of a run that is still placed ends at its own start,
// because nobody has worked in a run that had not begun, and waiting for a sandbox is never charged (FG42).
func PauseEndOf(state core.RunState, open IntervalRow, shard ShardRow, endedAt, now time.Time) (time.Time, core.IntervalEnd) {
	end, cause := PausedAt(open, shard, endedAt, now)
	if state == core.RunPlaced {
		end = open.StartedAt
	}
	return end, cause
}

// PausedAt is the rule of Store.PauseInterval: where the open interval of a run ends and why, at the store's time now.
func PausedAt(open IntervalRow, shard ShardRow, endedAt, now time.Time) (time.Time, core.IntervalEnd) {
	if endedAt.IsZero() || CrashClosed(open, shard) {
		return IntervalEndAt(open.StartedAt, now), core.IntervalParked
	}
	return CrashEndAt(open.StartedAt, endedAt, now), core.IntervalCrash
}

// CheckGoOn refuses the answer "go on" about a run that does not wait for it: only a run that is parked with
// core.ParkNoProgress does. After the first answer it does not wait any more, so a second one is refused.
func CheckGoOn(run RunRow) error {
	if run.State != core.RunParked || run.ParkReason != core.ParkNoProgress {
		return fmt.Errorf("%w: the run does not wait for an answer about its takeovers", ErrState)
	}
	return nil
}

// CheckDecision refuses the answer of a person about a change that does not fit the change (FG33). There are two questions.
// Of a change whose row is unknown a person says whether it was made; one that was made has a result. Of a change that was
// made and whose result is lost (ChangeRow.ResultLost) the only answer is "go on without it": made is true and there is no
// result, because the engine tells the model what is known. It is never turned into not made, which would let the call run
// again (FG59). Nobody can answer for a command in a sandbox. Every other row is decided already, which is no fault of the
// person: somebody else was faster, or the owner answered after all. And the run has to wait for such an answer.
func CheckDecision(run RunRow, change ChangeRow, made bool, result string) error {
	lost := change.State == core.ChangeDone && change.ResultLost && !change.ByPerson
	switch {
	case change.Sandbox:
		return refused("nobody can say what became of a command in a sandbox")
	case change.State != core.ChangeUnknown && !lost:
		return fmt.Errorf("%w: the change is already decided, it is %s", ErrState, change.State)
	case run.State != core.RunParked || run.ParkReason != core.ParkChangeUnknown:
		return fmt.Errorf("%w: the run does not wait for an answer about a change", ErrState)
	case lost && !made:
		return refused("the change was made; a person can only say that the run goes on without its result")
	case lost && result != "":
		return refused("a result that is lost is not given by a person")
	case !lost && made && result == "":
		return refused("a change that was made has a result")
	}
	return nil
}

// Undecided reports whether a person still has to answer about the change (FG33): nobody knows whether it was made, or it
// was made and its result is lost. A command of a sandbox is never asked about.
func Undecided(c ChangeRow) bool {
	return !c.Sandbox && (c.State == core.ChangeUnknown || c.State == core.ChangeDone && c.ResultLost && !c.ByPerson)
}

// CheckEnd refuses an end input that breaks a rule by itself (FG11 to FG16): the outcome
// does not fit the order's state, an order is done without evidence or has evidence without
// being done, or the next due action is half given or given for a closed order.
func CheckEnd(in EndInput) error {
	switch {
	case in.Org.IsZero() || in.Run.IsZero() || in.Order.IsZero():
		return refused("an end names its organization, run and order")
	case !OutcomeAllows(in.Outcome, in.OrderState):
		return refused("the outcome of the run does not fit the state of its order")
	case in.OrderState == core.OrderDone && !json.Valid(in.Evidence):
		return refused("an order is done only with evidence, as JSON")
	case in.OrderState != core.OrderDone && len(in.Evidence) != 0:
		return refused("evidence belongs to an order that is done")
	case (in.DueKind != 0) == in.DueAt.IsZero():
		return refused("the next due action of an order has a time and a kind")
	case in.OrderState.Closed() && in.DueKind != 0:
		return refused("a closed order has no due action")
	}
	return nil
}

// CheckCrash refuses a crash input that breaks a rule by itself (FG42). The copy that is
// named may be the caller: a copy can take back a shard that it gave away, and then the
// interval left open is its own (CrashClosed).
func CheckCrash(_ core.Fence, in CrashInput) error {
	switch {
	case in.Org.IsZero() || in.Run.IsZero():
		return refused("a crash names its organization and run")
	case in.DeadCopy.IsZero():
		return refused("a crash names the copy that held the shard before")
	case in.EndedAt.IsZero():
		return refused("a crash names the last sign of life")
	}
	return nil
}

// CheckPlans refuses a list of change plans that breaks a rule by itself (FG32, FG33). The
// plans of one step belong to one run of the organization, name each key once, change
// something, and carry no epoch that comes after the caller's. An older epoch is allowed:
// a takeover goes on with the recorded key (FG59).
func CheckPlans(f core.Fence, org core.OrgID, plans []ChangePlan) error {
	for i := range plans {
		p := &plans[i]
		switch {
		case org.IsZero() || p.Key.Org != org:
			return refused("a change belongs to another organization")
		case p.Key.Run.IsZero() || p.Key.Run != plans[0].Key.Run:
			return refused("the changes of one step belong to one run")
		case p.Key.Turn == 0 || p.Key.Call == 0:
			return refused("a tool key counts turns and calls from 1")
		case p.Key.Epoch > f.Epoch:
			return refused("a tool key comes from an epoch that has not begun")
		case p.Tool == "":
			return refused("a change names its tool")
		case p.Digest.IsZero():
			return refused("a change carries the digest of its call")
		case p.Scope != core.ScopeInside && p.Scope != core.ScopeOutside:
			return refused("a change is inside or outside")
		case !p.Effect.Valid() || !p.Effect.Changes():
			return refused("a call that changes nothing has no change row")
		}
		for j := range plans[:i] {
			if plans[j].Key == p.Key {
				return refused("a key is planned twice in one step")
			}
		}
	}
	return nil
}

// CheckSettle refuses an end state that is none (FG33).
func CheckSettle(st core.ChangeState) error {
	if !ChangeMayMove(core.ChangePlanned, st) {
		return refused("a change is settled as done, unknown or refused")
	}
	return nil
}

// refused returns an error that wraps ErrInput.
func refused(why string) error { return fmt.Errorf("%w: %s", ErrInput, why) }
