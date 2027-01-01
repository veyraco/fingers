// Package runstate is the engine's side of the state every engine copy shares: leases and
// shards, run rows, change rows and the transitions of a run (FG28, FG29, FG33).
//
// This file is the contract of the package: the Store interface and its row and input
// types. It changes only through a proposal in docs/notes/. runstate/mem is the store in
// memory. A platform brings its own store on a transactional database; what else its
// transactions write, such as events, is its own matter.
//
// Where a value may be missing, the zero value of the field says so: a zero time, an
// empty string, a zero id, a zero number.
//
// Every write of the engine is fenced (CONTRIBUTING.md, fencing rule): it writes nothing
// unless the shard is held by the copy and the epoch in the Fence. A fenced-out write
// returns ErrFenced.
//
// Sources: decisions FG28, FG29, FG33, FG41, FG42 and FG45; FP5; boards 126 and 128.
package runstate

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/veyraco/fingers/core"
)

// ContractVersion is the version of the stored state this code is written for. A store
// keeps the version its data has, and the engine refuses to run on another one (FG3).
const ContractVersion = 1

// ErrFenced is returned when a fenced statement wrote nothing because the shard is
// no longer held by the copy and epoch the caller believes (FG29, FG33). The caller
// stops every actor of that shard before its next write.
var ErrFenced = errors.New("runstate: shard is held by another epoch")

// ErrHandle means that the store cannot open the job handle of a run now. It is the answer of Store.BeginRun and Store.Run,
// and nothing is written with it. The engine tries again for engine.Config.HandleFor and then parks the run by its row with
// core.ParkHandleUnavailable. A store gives it for a handle alone: every error of the store itself stays what it is.
var ErrHandle = errors.New("runstate: the job handle cannot be opened")

// ErrHandleLost means that the job handle of a run will never open. It is also ErrHandle. The engine does not try again.
// A store says so only when it knows; whatever is unclear is ErrHandle.
var ErrHandleLost = fmt.Errorf("%w: it will never open", ErrHandle)

// Store is the shared state as the engine uses it (FG28, FG29, FG33). Every method is one
// atomic step, and every write of a run carries a Fence.
//
// A list carries no job handle: RunsOfShard, and every list of runs that is added to this contract, leaves RunRow.JobHandle
// empty. A handle proves the rights of a run (W145) and a list crosses organizations, so a store does not read or open the
// handles of a list. Whoever needs the handle of a listed run, recovery too, reads the one run with Run or BeginRun.
//
// An ended run may carry no handle: a store need not keep or open it, and Run gives such a run without one and without an
// error. For a run that has not ended and whose handle cannot be opened, Run and BeginRun return ErrHandle or
// ErrHandleLost, and BeginRun writes nothing. Such a run is parked with core.ParkHandleUnavailable, also while it is
// still placed, which no other reason is (RunMayPark). ResumeRun brings it a new handle.
type Store interface {
	// leases and shards (FG29)

	// RenewLease writes the copy's lease with the store's clock and returns the new end of
	// the lease and the store's time.
	RenewLease(ctx context.Context, in LeaseInput) (until, dbNow time.Time, err error)
	// ClaimShards takes up to max shards that are free or whose holder's lease is
	// over, and raises the epoch of each. It gives none for a while after the store itself
	// changed its place, because leases may have been renewed at the old one.
	ClaimShards(ctx context.Context, copy core.CopyID, max int) ([]ShardGrant, error)
	// ReleaseShard gives a shard away in a planned hand-over. The row of the shard keeps who
	// gave it away, under which epoch, and when.
	ReleaseShard(ctx context.Context, f core.Fence) error
	// Leases returns the lease rows of all engine copies.
	Leases(ctx context.Context) ([]Lease, error)
	// ShardsOf returns the shards a copy holds, each with the grant it was claimed with, and the
	// number of run shards of the installation (FG29). The shards are sorted by number. A copy
	// that holds nothing gets an empty list and the number of shards, not an error.
	ShardsOf(ctx context.Context, copy core.CopyID) (held []ShardGrant, shards uint16, err error)
	// HolderOf returns the lease of the copy that holds a shard, and the shard's epoch. It is
	// the read of one shard for Wake: whoever wakes a run finds the address of its copy here.
	// The answer is advice. It can be old when it arrives, and a call to the wrong copy only
	// costs time, so no rule about safety may rest on it.
	HolderOf(ctx context.Context, shard core.RunShard) (Lease, core.Epoch, error)

	// runs of the copy's shards

	// RunsOfShard returns the runs of one held shard that need the holder: placed, running,
	// parked and due, and any with a signal not yet applied (FP5). They follow the cursor;
	// at most limit are returned. Their RunRow.JobHandle is empty.
	RunsOfShard(ctx context.Context, f core.Fence, after RunCursor, limit int) ([]RunRow, error)
	// BeginRun moves a run from placed to running. In that move an open interval that the present holder did not begin since it
	// took the shard (CrashClosed) ends at its own start, with core.IntervalCrash, and one of the holder opens. On a run that
	// is running it closes none (CrashInterval does that); it opens one when none is open (PauseInterval).
	BeginRun(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID) (RunRow, error)
	// Run returns one run in whatever state it is, also one of a shard that the caller does not hold (FG34). Whoever packs
	// the journal of an ended run learns from the row whether the run has ended and what became of its record. The answer
	// is a read: it can be old when it arrives.
	Run(ctx context.Context, org core.OrgID, id core.RunID) (RunRow, error)
	// Order returns one job order.
	Order(ctx context.Context, org core.OrgID, id core.OrderID) (OrderRow, error)
	// SpentSeconds returns the held time of the closed intervals of all attempts of an
	// order (FG45).
	SpentSeconds(ctx context.Context, org core.OrgID, order core.OrderID) (int64, error)
	// AckSignals records that the steer entry for all signals up to seq is in the journal
	// (FP5). A lower number than the recorded one changes nothing.
	AckSignals(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID, seq int32) error

	// changes (FG33, FG58, FG59)

	// PlanChanges writes the change rows of a turn in one step before any of the
	// calls starts. Each outcome is Written | Exists | Fenced. The same step joins flags, which are
	// those of the run, into the order: a call that places a sub-job is a change, and whoever places
	// the sub-job finds the flags of the order up to date (FG51).
	PlanChanges(ctx context.Context, f core.Fence, org core.OrgID, plans []ChangePlan, flags Flags) ([]PlanOutcome, error)
	// SettleChange writes the end state of a change and, where KeepsResult says so, the
	// reference of its result. A repeat of the state changes nothing, except that a command of
	// the sandbox that is done without a result takes the first one that comes: the engine
	// stores it only when the sandbox is lost before the result is in the journal (FG39). A
	// repeat of done also clears ResultLost unless a person has answered (ChangeRow).
	SettleChange(ctx context.Context, f core.Fence, org core.OrgID, key core.ToolKey, st core.ChangeState, resultRef string) error
	// MarkResultLost sets ChangeRow.ResultLost on a row that is done, before the run parks to ask a person about it (FG33).
	// A repeat changes nothing, and neither does a row that a person has answered. A row that is not done, or one of a
	// command of the sandbox, is ErrState; a row that is not there is ErrNotFound. The write is fenced as SettleChange is.
	MarkResultLost(ctx context.Context, f core.Fence, org core.OrgID, key core.ToolKey) error
	// ChangesOfOrder returns every change row of an order, over all its attempts.
	ChangesOfOrder(ctx context.Context, org core.OrgID, order core.OrderID) ([]ChangeRow, error)
	// PaymentsOfTree returns the change rows of a whole job tree that are payments or may be (ChangeRow.MayBePayment), over all
	// orders with this root order and all their attempts, oldest first. Each has the line of its run (LineOf); a row whose run,
	// or an order above it, is not found is returned without a line, never left out. The read sees every row that a call of
	// PlanChanges has written which returned before it. A tree without such a row, and one of another organization, gives an
	// empty list.
	PaymentsOfTree(ctx context.Context, org core.OrgID, root core.OrderID) ([]TreePayment, error)

	// transitions; each is one atomic step (FG15)

	// Park parks a run: run parked, interval closed, order state, due time. With core.ParkSubJob the
	// run waits for all open orders whose parent is its order. The step reads them before it changes
	// its own row; when none is open, the due time of the run is now (FG49). A placed run parks only for
	// core.ParkHandleUnavailable (RunMayPark); its interval ends at its own start, with no held time and the cause
	// core.IntervalParked (RunEndOf). In every other state the interval ends now.
	Park(ctx context.Context, f core.Fence, in ParkInput) error
	// EndRun ends a run: run ended, interval closed, order state and evidence. A repeated end changes
	// nothing, so a failure is noted once. The interval of a run that is still placed (stopped before anybody began it) ends
	// at its own start, with no held time and the cause core.IntervalEnded (RunEndOf); in every other state it ends now.
	EndRun(ctx context.Context, f core.Fence, in EndInput) (EndResult, error)
	// JournalsNotListed returns ended runs with the mark RunRow.JournalNotListed, of all organizations and all shards. They
	// follow the cursor, sorted by organization and run; at most limit are returned. There is hardly ever one, so the store
	// finds them without reading the other rows. The answer is a read: only NoteListed changes a row.
	JournalsNotListed(ctx context.Context, after RunCursor, limit int) ([]NotListed, error)
	// NoteListed takes the mark RunRow.JournalNotListed away, after the journal of the run was listed. A run without the
	// mark stays as it is.
	NoteListed(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID) error
	// CrashInterval closes the interval that the holder before left open, because it died or
	// gave the shard away, and opens the next segment (FG42). A placed or running run without an
	// open interval is a normal state (PauseInterval): then it only opens one. A repeat changes
	// nothing. The interval of a run that is still placed ends at its own start, with no held time:
	// the last sign of life is that of the copy and not of the run, and nobody has worked in a run
	// that had not begun (CrashEndOf).
	CrashInterval(ctx context.Context, f core.Fence, in CrashInput) error
	// PauseInterval closes the open interval and opens none: the run waits for its turn among the runs that are taken up
	// alone, and that time belongs to nobody. The interval of a run that is still placed ends at its own start (PauseEndOf). An interval that the holder before began ends at endedAt, its last renewal,
	// within the bounds of CrashEndAt, with core.IntervalCrash. One that the present holder began, and any one when endedAt
	// is zero, ends now, with core.IntervalParked (PausedAt). CrashInterval and BeginRun open the next one. A placed or
	// running run without an open interval stays as it is; a run in any other state is ErrState.
	PauseInterval(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID, endedAt time.Time) error
	// CountTry adds one to RunRow.Tries before the journal of a run is read where the reading can kill the copy: of a
	// running run after a takeover, of a parked run that a signal is looked at, of an ended run before it is packed. It
	// adds nothing when it has added under the same epoch already, so a repeat after a lost answer changes nothing. A run
	// that stands at MaxTries and was not counted under this epoch is not counted: spent is true and its journal is not to
	// be read. tries is what the row has afterwards. A placed run is ErrState (CountedTry).
	CountTry(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID) (tries int16, spent bool, err error)
	// ReturnTry takes back exactly what CountTry added under this epoch for a reading of a parked or an ended run, once the
	// reading is over and the copy lives. It takes back nothing when CountTry added nothing, when the count was that of a
	// takeover (the run was running), and on a repeat. The next CountTry under the same epoch counts again.
	ReturnTry(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID) error
	// ClearTries sets RunRow.Tries back to 0, after the journal took an entry of real work: an answer of the model, a result
	// of a tool or an answer to a question of a script. A repeat changes nothing.
	ClearTries(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID) error
	// NoteSandboxSeconds adds the time a sandbox was open to the open interval of a run. It adds at most the held time of
	// the run less what is noted already: the call names no sandbox, so a repeat cannot be told apart.
	NoteSandboxSeconds(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID, seconds int32) error
	// NoteSpare writes the record of a run about machines that may be taken back, in one fenced step. It sets SpareUsed
	// whatever the note says, raises FaultSeconds and RedoThrough to those of the note where they are larger, and takes
	// Repeating from the note. FaultSeconds never gets larger than the whole seconds that the run has held its place. So a
	// repeat of the call changes nothing, and no write lowers a number. The run needs an open interval.
	NoteSpare(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID, note SpareRecord) error
	// FaultSeconds returns the sum of SpareRecord.FaultSeconds over all attempts of an order. An order that does not exist
	// is an error, as for SpentSeconds.
	FaultSeconds(ctx context.Context, org core.OrgID, order core.OrderID) (int64, error)
}

// LeaseInput is what an engine copy reports when it renews its lease (FG29, FG48).
type LeaseInput struct {
	Copy           core.CopyID
	Address        string        // where Wake reaches this copy
	Zone           string        // the zone the copy runs in (FG60)
	Length         time.Duration // the lease ends this long after the store's clock (FG29)
	RunsHeld       int32
	MemoryFraction float32 // used share of the memory limit (FG48)
	Draining       bool    // the copy is handing its shards over
}

// Lease is the proof that an engine copy is alive (FG29, FG28). All times are the
// store's clock.
type Lease struct {
	Copy           core.CopyID
	Address        string
	Zone           string
	Until          time.Time
	RenewedAt      time.Time
	StartedAt      time.Time
	RunsHeld       int32
	MemoryFraction float32
	Draining       bool
}

// ShardGrant is one shard a copy took with ClaimShards (FG29). The new epoch is
// higher than every epoch the shard had before. ShardGrant.Takeover tells whether the copy
// before died or gave the shard away.
type ShardGrant struct {
	Shard         core.RunShard
	Epoch         core.Epoch  // the epoch the copy now holds the shard under
	Previous      core.CopyID // the holder before; zero when nobody ever held the shard
	PreviousEpoch core.Epoch  // the epoch Previous held it under
	TakenAt       time.Time   // the store's clock
	ReleasedAt    time.Time   // when Previous gave the shard away, on the store's clock; zero when it did not
}

// RunCursor is the place RunsOfShard goes on from: the last run of the page before
// (T17: keyset pagination). The zero cursor starts at the beginning.
type RunCursor struct {
	Org core.OrgID
	Run core.RunID
}

// RunRow is one run: one attempt of a job order (FG9, FG28).
type RunRow struct {
	ShardID       int16 // the shard a database keeps the organization in (T18)
	Org           core.OrgID
	ID            core.RunID
	Order         core.OrderID
	Attempt       int16
	RunShard      core.RunShard // set once, by admission (FG29); never computed again
	State         core.RunState
	ParkReason    core.ParkReason // zero unless parked
	Outcome       core.Outcome    // zero unless ended
	DueAt         time.Time       // parked: when to look again (FG50)
	Loop          core.LoopKind
	Manifest      []byte // the manifest document, JSON (AD20, RC116)
	ManifestHash  [32]byte
	JobHandle     []byte      // W145, opaque to the engine; Run and BeginRun give it; empty in a list, maybe in an ended run (Store)
	LastEpoch     core.Epoch  // last accepted journal position; written at park and end only
	LastNumber    core.Number // see LastEpoch
	SignalSeq     int32       // raised by whoever stored a signal, after it was stored (FP5)
	SignalApplied int32       // the SignalSeq the holder has applied
	CheckpointRef string      // saved sandbox files (FG39)
	PackedRef     string      // packed run record (FG34)
	CreatedAt     time.Time
	EndedAt       time.Time
	// JournalNotListed says that the run has ended and the journal store refused to list its journal (journal.Store.Close).
	// Only this row leads to that journal then, so a store never deletes a row that has the mark. Only the end of the run
	// sets it, and NoteListed takes it away.
	JournalNotListed bool
	// Tries counts the takeovers and unsurvived readings of the run since it last got further (CountTry, ReturnTry,
	// ClearTries). A store keeps beside it the epoch under which it added the last time, and whether that addition was for
	// a reading that ReturnTry may take back.
	Tries int16
	// SpareRecord is what the run keeps about machines that the host may take back (Store.NoteSpare).
	SpareRecord
}

// SpareRecord is what a run keeps about sandboxes on machines that the host may take back (port.SandboxRef.Spare). The zero
// value is that of a run that never had to leave one (FG39).
type SpareRecord struct {
	// SpareUsed says that the run left such a machine once, or lost one. No sandbox of the run stands on one again. It is
	// never cleared.
	SpareUsed bool
	// FaultSeconds is the time that the run lost through a machine of the platform. It is part of the held time and is taken
	// out of every limit that counts time for the customer. It only grows.
	FaultSeconds int64
	// RedoThrough is the last turn whose model step makes good what was lost (port.StepRequest.Redo); zero: none. It only
	// grows.
	RedoThrough core.Turn
	// Repeating says that commands that were lost are being run again and the files are not stored since. A later holder
	// goes on with it.
	Repeating bool
}

// NotListed names an ended run whose journal no list names (FG34).
type NotListed struct {
	Org      core.OrgID
	Run      core.RunID
	RunShard core.RunShard
}

// Flags is what a run has read, as far as it limits what may leave (FG51, W10). Flags are only added, never taken back.
type Flags struct {
	PrivateRead bool     // private data was read
	Hosts       []string // the outside hosts that were reached
}

// OrderRow is one job order, as far as the engine reads it (FG9 to FG11).
type OrderRow struct {
	ShardID              int16
	Org                  core.OrgID
	ID                   core.OrderID
	IdempotencyKey       string   // FG9
	RequestID            [16]byte // the request it came with; several items share one (S-002)
	WorkflowStep         string
	JobDefinition        string
	JobDefinitionVersion int32 // fixed by the order (FG10, RC116)
	Item                 string
	Kind                 core.OrderKind
	RunKind              core.RunKind
	Priority             core.Priority
	AgentInstallation    [16]byte
	TaskID               [16]byte // the task the order belongs to (GR90, S-047)
	StartedBy            core.StartedBy
	PrincipalRef         []byte // the stored proof of who the order acts for (A1)
	ProofKind            core.ProofKind
	CapActiveSeconds     int32 // held time of all attempts together (FG45)
	LongestRunSeconds    int32 // the longest one run may hold its place (FG45)
	AttemptsAllowed      int16 // FG16
	AttemptsUsed         int16
	State                core.OrderState
	Evidence             []byte       // proof kind, id, digest as JSON (FG13, RC30)
	ParentOrder          core.OrderID // set for a sub-job (FG49)
	// ParentRun is the run that placed a sub-job, a run of ParentOrder (FG58). It is empty for an order that no run placed. Whoever
	// takes the order in has it from the handle of the calling run, never from an argument of the model, and CheckPlace holds it.
	ParentRun core.RunID
	RootOrder core.OrderID
	// PlacerEnded says that the run that placed this sub-job ended while the sub-job was open (FG49, FG58). Only the step after that
	// end sets it (TakenAlong), nothing takes it away, and it survives the close. An open order that has it closes as cancelled when
	// its run ends (CloseWith). A cancelled one that has it was cancelled by that step and not by a person: its result is
	// not handed to a later attempt (OrderRow.CancelledWithPlacer).
	PlacerEnded bool
	// Opening counts the times the order was opened: 1 when it is taken in, one more each time a closed order is opened
	// again. A request to close names the opening it was made for (StopInput).
	Opening int32
	// CloseCause and CloseDetail are the standing request to close the order, in the words of whoever asked; the engine
	// does not read them. An empty cause means that there is none. A request stands until it is served: an order that has
	// it gets no further attempt (CloseWith). Only a person takes it away: by opening the closed order again, or by
	// sending an order that waits for proof back to work (AfterMove).
	CloseCause  string
	CloseDetail string
	Depth       int16 // capped (RC77)
	DeadlineAt  time.Time
	DueAt       time.Time // next due action (FG50)
	DueKind     core.DueKind
	CreatedAt   time.Time
	ClosedAt    time.Time

	// The definition of done that was fixed when the order was placed (FG10, FG12). An order without a check waits for an
	// outside event or for a person, and no check is called; "delivered in time" cannot be placed without one.
	DoneCheck      string // the named check
	DoneParameters []byte // its parameters, JSON
	// SizeZero says that the size of the order is known to be 0. Whoever places the order sets it and never changes it;
	// false, also of a host that does not say it, is an order that may have a size. Only a set-up order that says it and
	// names no check is done without a proof (engine/lifecycle).
	SizeZero bool
	// Failures holds the failure of each attempt that failed, oldest first, as EndInput.FailureFingerprint named it: an
	// attempt that fails like any earlier one of the order is the last (FG16).
	Failures []string
	// AcceptWithinSeconds is after how long a delivered draft is accepted silently (FG14). Zero: never.
	AcceptWithinSeconds int32
	// Flags are those of all attempts and sub-jobs of the order, each host once and sorted. A further attempt starts with
	// them (FG51).
	Flags
}

// StopInput is the request to close an order. Whoever takes such a request in gives it to the one step of its store that
// stops an order (mem.Database.StopOrder, FG11).
type StopInput struct {
	Org     core.OrgID
	Order   core.OrderID
	Opening int32  // OrderRow.Opening as whoever asks saw it; a request for another opening changes nothing
	Cause   string // why the order is to close; never empty
	Detail  string
}

// StopResult is what that step found (FG11). A repeat of a request gives the same answer and writes nothing.
type StopResult struct {
	// Run is the run that lives and has been signalled; zero when the order has none.
	Run core.RunID
	// State is the state of the order after the step.
	State core.OrderState
	// Stale says that the order is at another opening than the request names, and nothing was changed.
	Stale bool
}

// ChangeRow is one changing tool call, written before the call starts (FG33). The rows of an order are also the list "what the
// agent changed" and what a second attempt is compared with (FG58).
type ChangeRow struct {
	ShardID   int16
	Org       core.OrgID
	Key       core.ToolKey
	Order     core.OrderID
	RootOrder core.OrderID
	Run       core.RunID
	Tool      string
	Target    string // what the call changes, as the gateway names it
	Digest    core.Digest
	Scope     core.Scope
	Effect    core.EffectKind
	Sandbox   bool // the call works in the sandbox of its run, and no owner knows its key (FG59)
	State     core.ChangeState
	ResultRef string // short result or object key (KeepsResult; FG58, FG39)
	Epoch     core.Epoch
	CreatedAt time.Time
	SettledAt time.Time
	// ByPerson says that a person decided what became of the change, and State is that answer (FG33). Only the step that writes
	// such an answer sets it, together with the state (CheckDecision); SettleChange never does. So nobody compares clocks to
	// tell a person's "not made" from a refusal of the engine.
	ByPerson bool
	// ResultLost says that the row is done and that the engine found nobody who knows what the change returned: a person is
	// asked whether the run goes on without it (FG33). Only MarkResultLost sets it. A repeat of the state done by
	// SettleChange clears it while no person has answered: the owner knows the result after all. With ByPerson it says that
	// a person answered "go on": the row stays done, and nobody is asked again, the owner of the tool neither.
	ResultLost bool
	// Money says whether the change moves money, as the plan said when the row was written: the tool can be gone when the next
	// attempt asks. A row without the value is not known, which counts as money.
	Money core.Money
}

// TreePayment is one row of PaymentsOfTree (FG58).
type TreePayment struct {
	ChangeRow
	Line core.RunLine // of the run that made the change; empty when it is not known
}

// ChangePlan is one change row to write before its call starts (FG33). Organization
// and run are those of the key.
type ChangePlan struct {
	Key       core.ToolKey
	Order     core.OrderID
	RootOrder core.OrderID
	Tool      string
	Target    string
	Digest    core.Digest
	Scope     core.Scope
	Effect    core.EffectKind
	Sandbox   bool       // see ChangeRow.Sandbox
	Money     core.Money // see ChangeRow.Money
}

// PlanResult is what PlanChanges did with one plan (FG33).
type PlanResult uint8

// The results of PlanChanges.
const (
	// PlanWritten means the row is new: the call may start.
	PlanWritten PlanResult = 1
	// PlanExists means a row with this key was there already: the call was planned
	// before, by this copy or by an earlier holder.
	PlanExists PlanResult = 2
	// PlanFenced means nothing was written because the shard is held by another
	// epoch: the call must not start.
	PlanFenced PlanResult = 3
)

// PlanOutcome is the result of PlanChanges for one plan (FG33), in the order of the
// plans.
type PlanOutcome struct {
	Key    core.ToolKey
	Result PlanResult
	Row    ChangeRow // the row that was there, when Result is PlanExists
}

// ParkInput is the transition "park" (FG50, FG41): run parked, interval closed, order
// state, due time, in one atomic step.
type ParkInput struct {
	Org           core.OrgID
	Run           core.RunID
	Order         core.OrderID
	Reason        core.ParkReason
	OrderState    core.OrderState // the order's state from now on
	DueAt         time.Time       // when to look again; zero = only a wake resumes the run
	DueKind       core.DueKind    // what happens at DueAt; zero with a zero DueAt
	LastEpoch     core.Epoch      // the last accepted journal position
	LastNumber    core.Number
	CheckpointRef string // saved sandbox files, when there are any (FG39)
	Flags                // of the run; the step joins them into the order (FG51)
	// Earlier has the changes of earlier attempts because of which the call at which the run parked waits for a person. With
	// core.ParkEarlierPayment they are payments, which can belong to other orders of the job tree, and with core.ParkApproval
	// other changes of the same order to the same outside target. A row that is still planned went out, and its outcome is not
	// known. Whoever asks the person makes the request from these rows, never from words of the model, and no rule and no agent
	// answers it. Empty for every other wait.
	Earlier EarlierChanges
}

// MaxEarlier is how many changes an EarlierChanges names.
const MaxEarlier = 20

// EarlierChanges names changes of earlier attempts of an order, or of its job tree (FG58).
type EarlierChanges struct {
	Keys  []core.ToolKey // of the change rows, newest first, at most MaxEarlier
	Count int            // how many there are, those without a key here included
}

// Texts returns the keys in their text form, as a journal has them.
func (e EarlierChanges) Texts() []string {
	var out []string
	for _, key := range e.Keys {
		out = append(out, key.String())
	}
	return out
}

// EndInput is the transition "end" (FG11, FG15, FG16): run ended, interval closed, order
// state and evidence, in one atomic step.
type EndInput struct {
	Org           core.OrgID
	Run           core.RunID
	Order         core.OrderID
	Outcome       core.Outcome
	OrderState    core.OrderState // the order's state from now on
	Evidence      []byte          // proof kind, id, digest as JSON; set when the order is done (FG13)
	DueAt         time.Time       // the order's next due action, for example a proof deadline (FG14)
	DueKind       core.DueKind
	LastEpoch     core.Epoch // the last accepted journal position
	LastNumber    core.Number
	CheckpointRef string
	PackedRef     string // the packed run record, when it is written already (FG34)
	// FailureFingerprint is what failed, in a short form that is equal for equal failures (FG16). The step appends it to
	// the failures of the order. Empty: nothing is noted.
	FailureFingerprint string
	// JournalNotListed is written into the row in the same step (RunRow.JournalNotListed). It is set only when the journal
	// store refused the listing, so an end without a failure writes nothing more.
	JournalNotListed bool
	Flags            // of the run; the step joins them into the order (FG51)

	// The fields below are the numbers of the attempt, for reports and for the reader of failures. All of them are counted
	// from the journal and kept in the close entry, so a repeated end hands over the same ones. None of them holds a text of
	// a prompt or of a tool: the only words are the names of models and of tools.

	// Totals is what the attempt did, over every copy that held it. Nil: not known, and then ModelUse and ToolUse say
	// nothing. Not known are an end whose close entry is older than these numbers, an end that did not read the journal and
	// an end of a run whose journal is known to have lost entries.
	Totals *RunTotals
	// ModelUse has one line for each connection and model that the journal names, sorted by both. A call that the journal
	// holds no entry of is in no line: one that broke off before its answer, a compaction that failed altogether, and a
	// call that the SDK of a vendor made on its own.
	ModelUse []ModelLine
	// ToolUse has the calls for each tool, those that code made included, so their sum can be larger than Totals.ToolCalls.
	// At most MaxToolLines lines have a name, sorted by it; one line without a name follows when there are more calls.
	ToolUse []ToolLine
	// Limit is the limit that ended the attempt. Zero with core.OutcomeLimit: not known.
	Limit LimitKind
	// Failure names what ended the attempt with an error. Nil with core.OutcomeFailed: not known.
	Failure *Failure
}

// MaxToolLines is how many tools EndInput.ToolUse names.
const MaxToolLines = 64

// RunTotals counts the turns of an attempt and the calls that the model made in them (FG15).
type RunTotals struct{ Turns, ToolCalls uint32 }

// ModelLine is what one model of one connection was asked for in an attempt (FG15).
type ModelLine struct {
	Connection                                             [16]byte // the id of port.ConnectionRef
	Model                                                  string   // the alias within the connection
	Calls                                                  uint32
	Input, CachedInput, CacheWrite, CacheWriteLong, Output uint64
	// Reasoning is the part of Output spent on reasoning. Nil: none was reported, which is not the same as 0.
	Reasoning *uint64
	// AICreditsMilli is the AI credits of the calls in thousandths. Nil: not known for every call of the line.
	AICreditsMilli *uint64
	// Estimated says that the journal does not hold every count of the line as the provider reported it: a call without
	// numbers, numbers that were estimated, or credits that are known for some calls only.
	Estimated bool
}

// ToolLine counts the calls of one tool. A call through the general tool of the catalogue counts for the tool that ran.
// An empty Name is the line of all other calls: the tools beyond MaxToolLines, the calls of names that are no tool of the
// run, and the calls of real tools that got no plan (bad arguments, a gateway error, an answer that was cut or a run that
// was stopped before planning) (FG15).
type ToolLine struct {
	Name  string
	Calls uint32
}

// LimitKind names the limit that ended an attempt. The numbers are kept in journals and are never used again. 1 to 6 are
// those of engine.Limit (FG45, FG47).
type LimitKind uint8

// The limits of a run.
const (
	LimitKindTurns   LimitKind = 1
	LimitKindTime    LimitKind = 2
	LimitKindTokens  LimitKind = 3
	LimitKindMoney   LimitKind = 4
	LimitKindCredits LimitKind = 5
	LimitKindRepeat  LimitKind = 6
	LimitKindReturns LimitKind = 7 // the proof was still missing after the last return to the model
)

// Failure names an error that ended an attempt, from closed lists (FG16, W63).
type Failure struct {
	Class FailureClass
	Code  FailureCode
	// Tool is the name of the tool that the error came from. Empty: from none. No error that ends an attempt comes from a
	// tool, so the engine leaves it and Object empty.
	Tool   string
	Object ObjectKind
}

// FailureClass is where the cause of a failure lies (FG16). The numbers are kept in journals and are never used again.
type FailureClass uint8

// The classes of failures.
const (
	FailureProvider   FailureClass = 1
	FailureConnection FailureClass = 2
	FailureRequest    FailureClass = 3
	FailureProof      FailureClass = 4
	FailurePlatform   FailureClass = 5
)

// FailureCode is what failed (FG16). The numbers are kept in journals and are never used again.
type FailureCode uint8

// The codes, by class.
const (
	FailureBusy              FailureCode = 1 // provider
	FailureProviderDown      FailureCode = 2
	FailureStream            FailureCode = 3
	FailureCut               FailureCode = 4
	FailureRouteMoved        FailureCode = 5
	FailureLimitReached      FailureCode = 6 // connection
	FailureLeaseUnavailable  FailureCode = 7
	FailureConnectionRemoved FailureCode = 8
	FailureProviderOff       FailureCode = 9
	FailureHandleRejected    FailureCode = 10
	FailureCapReached        FailureCode = 11
	FailureAuthFailed        FailureCode = 12
	FailureUnknownModel      FailureCode = 13
	FailureBadRequest        FailureCode = 14 // request
	FailureTooLong           FailureCode = 15
	FailureCheckFaulty       FailureCode = 16 // proof
	FailureCheckSilent       FailureCode = 17
	FailureSandboxGone       FailureCode = 18 // platform
	FailureOther             FailureCode = 19
)

// ObjectKind is the kind of object that a failed call was about (W63). No kind is named yet.
type ObjectKind uint8

// ObjectNone says that no object was involved.
const ObjectNone ObjectKind = 0

// EndResult is what the transition "end" wrote (FG41, FG45).
type EndResult struct {
	EndedAt         time.Time // the store's clock: the place was given back
	IntervalSeconds int64     // the length of the interval this transition closed
	SpentSeconds    int64     // closed intervals of all attempts of the order, this one included (FG45)
	AttemptsUsed    int16     // attempts the order has used, this one included (FG16)
}

// CrashInput is the transition after an engine copy died or gave the shard away (FG42):
// the interval it left open is closed where its work ended, and the next segment opens for
// the new holder at the store's clock. The gap between them counts for nobody.
type CrashInput struct {
	Org core.OrgID
	Run core.RunID
	// DeadCopy is the holder before, ShardGrant.Previous. It is the caller itself when the
	// caller took back a shard that it had given away.
	DeadCopy core.CopyID
	// EndedAt is ShardGrant.ReleasedAt after a hand-over. After a takeover it is the last
	// journal record or the last lease renewal of the dead copy, whichever is later.
	EndedAt time.Time
}
