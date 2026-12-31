// Package storetest holds the shared cases of a run store: what runstate.Store and the platform's side of it promise
// (FG33, FG41, FG42). Two stores that promise the same are measured with the same cases.
//
// A store is tested by giving Run a function that makes an empty one:
//
//	func TestStore(t *testing.T) {
//		storetest.Run(t, func(t *testing.T, clock core.Clock, shards uint16) storetest.Harness {
//			db := open(t, clock, shards) // your store: empty, with this many shards, its time read from clock
//			return storetest.Harness{Store: db.Connect(), Platform: db}
//		})
//	}
//
// The maker is called once for every store a case needs, and some cases need many: the random schedules make one for
// each seed. A store that wants to be closed registers that with t.Cleanup. Everything a case waits for, it brings
// about by moving the clock, so the store takes every time from it (leases, due times, held time), keeps
// microseconds and returns every time in UTC (t.UTC()): the cases compare rows with ==, and the same instant in another
// location is another value. Some cases call the store from many goroutines at once.
//
// The cases are subtests of the test that calls Run, so one of them is run alone with go test -run TestStore/CountTry.
package storetest

import (
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// Platform is what a platform does with a store beside the engine's runstate.Store, and what the cases read to check
// it (FG33, FG41). The methods are steps: each one happens as a whole or not at all, and refuses with the errors of
// runstate. A store that offers them under other shapes is wrapped.
type Platform interface {
	// Now is the store's time.
	Now() time.Time

	// AddOrder takes a new order in (FG9): queued or not released, placed by runstate.CheckPlace.
	AddOrder(row runstate.OrderRow) error
	// MoveOrder is a program's move of an order (FG11): runstate.CheckMove and runstate.OrderRow.AfterMove.
	MoveOrder(org core.OrgID, id core.OrderID, to core.OrderState) error
	// MoveOrderByPerson is the same move made by a person.
	MoveOrderByPerson(org core.OrgID, id core.OrderID, to core.OrderState) error
	// StopOrder serves a request to close an order (runstate.StopInput). put stores the stop for a run that lives;
	// when it fails, nothing is written.
	StopOrder(in runstate.StopInput, put func(core.RunID) error) (runstate.StopResult, error)
	// KeepRequest writes a standing request to close into the row of an order, and nothing else. The steps above do
	// not leave a queued order with a request and no run; this is for the case that PlaceRun refuses such a row
	// all the same.
	KeepRequest(org core.OrgID, id core.OrderID, cause string) error

	// PlaceRun gives a queued order a place (FG41).
	PlaceRun(row runstate.RunRow) error
	// ResumeRun gives a parked run a place again (FG41, FG50).
	ResumeRun(org core.OrgID, id core.RunID, jobHandle []byte) error
	// GoOn is a person's "go on" for a run that is parked for lack of progress (runstate.CheckGoOn).
	GoOn(org core.OrgID, id core.RunID, jobHandle []byte) error
	// DecideChange is a person's word about a change whose outcome is unknown or whose result is lost.
	DecideChange(org core.OrgID, key core.ToolKey, made bool, result string) error
	// NoteSignal counts a signal that was stored for a run (FP5).
	NoteSignal(org core.OrgID, id core.RunID) (int32, error)

	// WakeParent wakes a parent that waits for its sub-jobs, when they are all done (FG49).
	WakeParent(org core.OrgID, parent core.OrderID) (bool, error)
	// TakeAlong closes what an ended run leaves open below it, and returns the runs that have not ended yet (FG49).
	TakeAlong(org core.OrgID, id core.RunID) ([]core.RunID, error)
	// LeftBehind returns, sorted, the ended runs that still have an order to take along.
	LeftBehind(org core.OrgID) []core.RunID

	// SetHandleFault makes the job handle of a run one that the store cannot open (runstate.ErrHandle, ErrHandleLost);
	// with nil it opens again. A new handle (ResumeRun) opens.
	SetHandleFault(org core.OrgID, id core.RunID, why error) error
	// ChangePrimary makes the store behave as after a change of its place: for a while no shard is claimed (FG29).
	ChangePrimary()

	// Run returns the row of a run in any state, read on the platform's side; a case holds Store.Run against it.
	Run(org core.OrgID, id core.RunID) (runstate.RunRow, bool)
	// Intervals returns the intervals of held time of a run in their order (FG42).
	Intervals(org core.OrgID, id core.RunID) []runstate.IntervalRow
	// Shards returns who holds what, one row for every shard in the order of the shards.
	Shards() []runstate.ShardRow
}

// Writes counts what a store has written (FG28): the atomic steps that changed an order, a run, an interval or a
// change row, the rows of those steps, and apart from them the steps for leases and shards.
type Writes struct {
	Steps, Rows, Copy int64
}

// Harness is one empty store as the cases use it (FG33). Every time that its Store and its Platform return is in UTC
// (t.UTC()).
type Harness struct {
	// Store is the store as one engine copy sees it.
	Store runstate.Store
	// Platform is the other side of the same store.
	Platform Platform
	// Writes may be nil. A store that counts its writes gives the count here; then a case that says "nothing is
	// written" also sees a write that changes no value. Without it the case compares the rows.
	Writes func() Writes
}

// Maker makes an empty store with the given number of shards that takes its time from clock (FG33).
type Maker func(t *testing.T, clock core.Clock, shards uint16) Harness

// namedCase is one case. The name is that of the subtest.
type namedCase struct {
	name string
	run  func(*testing.T, Maker)
}

// Run runs every shared case against stores that mk makes, each as a subtest of t.
func Run(t *testing.T, mk Maker) {
	for _, c := range []namedCase{
		{"BeginClosesTheIntervalOfAnEarlierHolder", testBeginClosesTheIntervalOfAnEarlierHolder},
		{"BeginKeepsTheIntervalOfTheHolder", testBeginKeepsTheIntervalOfTheHolder},
		{"BeginOfARunningRunLeavesTheIntervalToCrashInterval", testBeginOfARunningRunLeavesTheIntervalToCrashInterval},
		{"NoIntervalOpensWithoutAHolder", testNoIntervalOpensWithoutAHolder},
		{"FencedWritesChangeNothing", testFencedWritesChangeNothing},
		{"CountTry", testCountTry},
		{"ReturnTry", testReturnTry},
		{"PauseInterval", testPauseInterval},
		{"FenceDoesNotCoverARunOfAnotherShard", testFenceDoesNotCoverARunOfAnotherShard},
		{"ClaimTakesFreeAndOverdueShards", testClaimTakesFreeAndOverdueShards},
		{"ReleasedShardGetsAHigherEpoch", testReleasedShardGetsAHigherEpoch},
		{"AShardKeepsWhoHeldItBefore", testAShardKeepsWhoHeldItBefore},
		{"ShardsOfListsWhatACopyHolds", testShardsOfListsWhatACopyHolds},
		{"HolderOfNamesTheHolderOfOneShard", testHolderOfNamesTheHolderOfOneShard},
		{"NobodyTakesOverRightAfterAPrimaryChange", testNobodyTakesOverRightAfterAPrimaryChange},
		{"HeldTimeRunsFromPlaceToPlace", testHeldTimeRunsFromPlaceToPlace},
		{"SpareNotesOnlyGrow", testSpareNotesOnlyGrow},
		{"CrashAfterAHandOverEndsTheIntervalOfAnEarlierCopy", testCrashAfterAHandOverEndsTheIntervalOfAnEarlierCopy},
		{"TheIntervalEndsAtTheReleaseAfterAHandOver", testTheIntervalEndsAtTheReleaseAfterAHandOver},
		{"CrashIsSeenWhenTheLastSignIsOlderThanTheInterval", testCrashIsSeenWhenTheLastSignIsOlderThanTheInterval},
		{"RepeatedCrashChangesNothingWhenTheLastSignRunsAhead", testRepeatedCrashChangesNothingWhenTheLastSignRunsAhead},
		{"SandboxSecondsAddUpBesideTheHeldTime", testSandboxSecondsAddUpBesideTheHeldTime},
		{"SecondEndFindsTheFirst", testSecondEndFindsTheFirst},
		{"AHandleThatDoesNotOpenWritesNothing", testAHandleThatDoesNotOpenWritesNothing},
		{"APlacedRunParksOnlyForItsHandle", testAPlacedRunParksOnlyForItsHandle},
		{"AnEndedRunNeedsNoHandle", testAnEndedRunNeedsNoHandle},
		{"ParkedRunStopsWithoutAPlace", testParkedRunStopsWithoutAPlace},
		{"OrderClosedOutsideStaysAsItWasClosed", testOrderClosedOutsideStaysAsItWasClosed},
		{"NextAttemptCountsOnTheSameOrder", testNextAttemptCountsOnTheSameOrder},
		{"PlanAndSettleChanges", testPlanAndSettleChanges},
		{"SignalsAreAcknowledgedOnlyWhenCounted", testSignalsAreAcknowledgedOnlyWhenCounted},
		{"SweepGoesPageByPage", testSweepGoesPageByPage},
		{"AListCarriesNoJobHandle", testAListCarriesNoJobHandle},
		{"NothingCrossesOrganizations", testNothingCrossesOrganizations},
		{"CallerCannotChangeTheStoreThroughARow", testCallerCannotChangeTheStoreThroughARow},
		{"OnlyOneWinsWhenTasksRace", testOnlyOneWinsWhenTasksRace},
		{"ARowOfTheSandboxTakesItsResultLater", testARowOfTheSandboxTakesItsResultLater},
		{"AJournalThatWasNotListedLeavesAMark", testAJournalThatWasNotListedLeavesAMark},
		{"FlagsOfARunStayWithItsOrder", testFlagsOfARunStayWithItsOrder},
		{"FailureIsNotedOnce", testFailureIsNotedOnce},
		{"ParentWaitsForAllItsSubJobs", testParentWaitsForAllItsSubJobs},
		{"PersonDecidesAnUnknownChange", testPersonDecidesAnUnknownChange},
		{"RunIsReadInEveryState", testRunIsReadInEveryState},
		{"PersonGoesOnWithoutALostResult", testPersonGoesOnWithoutALostResult},
		{"ARequestToCloseStandsOverTheEndOfTheRun", testARequestToCloseStandsOverTheEndOfTheRun},
		{"ARequestToCloseKeepsFinishedWork", testARequestToCloseKeepsFinishedWork},
		{"StopOfAnOrderThatWaitsForProofIsRecorded", testStopOfAnOrderThatWaitsForProofIsRecorded},
		{"OnlyAPersonOpensAStoppedOrderAgain", testOnlyAPersonOpensAStoppedOrderAgain},
		{"StopBetweenTwoAttemptsClosesTheOrder", testStopBetweenTwoAttemptsClosesTheOrder},
		{"StopRepeatedWritesNothing", testStopRepeatedWritesNothing},
		{"StopForAnOlderOpeningChangesNothing", testStopForAnOlderOpeningChangesNothing},
		{"StopWritesNothingWhenTheStopIsNotStored", testStopWritesNothingWhenTheStopIsNotStored},
		{"SendingBackClearsTheRequestOnlyForAPerson", testSendingBackClearsTheRequestOnlyForAPerson},
		{"ACrashBeforeTheBeginHoldsNoTime", testACrashBeforeTheBeginHoldsNoTime},
		{"StopRefusesAHalfRequest", testStopRefusesAHalfRequest},
		{"APauseBeforeTheBeginHoldsNoTime", testAPauseBeforeTheBeginHoldsNoTime},
		{"PaymentsOfTree", testPaymentsOfTree},
		{"ASubJobNamesTheRunThatPlacedIt", testASubJobNamesTheRunThatPlacedIt},
		{"TheEndOfARunTakesItsSubJobsAlong", testTheEndOfARunTakesItsSubJobsAlong},
		{"ASubJobWaitsForWhatIsBelowIt", testASubJobWaitsForWhatIsBelowIt},
		{"TheRunOfASubJobCancelledFromOutside", testTheRunOfASubJobCancelledFromOutside},
		{"NoSubJobOpensAfterItsPlacerHasEnded", testNoSubJobOpensAfterItsPlacerHasEnded},
		{"RandomStepsAgreeWithTheModel", testRandomStepsAgreeWithTheModel},
		{"PlaceRunRefusesAnOrderWithARequestToClose", testPlaceRunRefusesAnOrderWithARequestToClose},
		{"AnEndBeforeTheBeginHoldsNoTime", testAnEndBeforeTheBeginHoldsNoTime},
		{"APauseOfTheHoldersOwnIntervalBeforeTheBeginHoldsNoTime", testAPauseOfTheHoldersOwnIntervalBeforeTheBeginHoldsNoTime},
	} {
		t.Run(c.name, func(t *testing.T) { c.run(t, mk) })
	}
}
