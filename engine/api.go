package engine

// This file is the contract of the package. The parts that the plan fixed change only through a proposal in docs/notes/;
// what this package added to them is named in docs/notes/proposal-FX-22-1.md.

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// ErrNotBuilt is wrapped by what a missing hook answers (GR64). The run is parked, and the note of the park says which
// part is missing.
var ErrNotBuilt = errors.New("engine: not built")

// ErrLost means that the copy does not hold the run any more (FG29). Whoever gets it writes nothing for the run.
var ErrLost = errors.New("engine: the run is held by another copy")

// ErrStopped means that a person stopped the run (FG54).
var ErrStopped = errors.New("engine: the run was stopped")

// ErrNotAllowed means that the run may not act any more: an emergency stop holds it back, or the person it acts for lost the right
// (AD21, RC93). The error that says so also has the reason, and with it the run parks.
var ErrNotAllowed = errors.New("engine: the run may not act any more")

// LeaseView is what a run may know about the lease of its copy (FG29). shard.Keeper implements it.
type LeaseView interface {
	// Valid reports whether the lease can still be proved. While it is false no model call and no change starts.
	Valid() bool
	// Fence returns what every write of a run in the shard carries, and false when the copy does not hold the shard.
	Fence(s core.RunShard) (core.Fence, bool)
}

// OrderMessages gives the text of a job order: what the agent is asked to do this time (FG17, S-002). It is read once,
// when a run starts, and is recorded with the start of the run.
type OrderMessages interface {
	// Message returns the text of the order as text and images, never empty.
	Message(ctx context.Context, rc port.RunContext) ([]dialect.ContentPart, error)
}

// Deps is everything the engine works with (FG1, FP2). All fields are needed, except those whose comment says otherwise.
type Deps struct {
	RT       core.Runtime
	Copy     core.CopyID
	Config   Config
	Lease    LeaseView
	Journal  journal.Store
	Signals  journal.Signals
	Sealer   journal.Sealer
	State    runstate.Store
	Prompt   *prompt.Builder
	Families map[string]dialect.Family
	Model    port.ModelStepper
	Tools    port.ToolGateway
	Defs     port.Definitions
	Memory   port.MemoryCore
	Objects  port.Objects
	Scripts  port.ScriptRunner // runs the code of script__run; nil: the call fails
	Tokens   port.Tokens       // for the hooks; the loop itself calls no owner that needs one
	Access   port.Access
	Live     port.LiveFrames
	Steps    port.StepSink
	Updates  port.Updates
	Hooks    Hooks
	Orders   OrderMessages
	// Watch, when it is set, sees every event of every run. It is called by the task that did what the event tells, so
	// several calls can come at the same moment while reading calls run, and the run waits until it returns. It must not
	// change what the event points to, and must not keep it: the bytes are used again. A panic in it changes nothing.
	Watch func(run core.RunID, e Event)
}

// Config holds the numbers of the engine (FG45 to FG48). A number that is zero takes the default named beside it.
type Config struct {
	RunCap        int            // 8,000: a copy with this many runs starts no other one (FG48)
	MemoryCeiling float64        // 0.70: above this share of its memory limit a copy starts no run (FG48)
	Memory        func() float64 // the used share of the memory limit, read from memory; nil means that it is not known
	IdleRelease   time.Duration  // 60 s: a run that waited longer gives up its conversation when memory is short (FG55)

	Turns         int           // 200: the turns of one run
	NoticeAt      int           // 80: the percent of a limit at which the model is told (FG45)
	HoldLongest   time.Duration // 3 min: the longest wait for a person that keeps the place (S-101)
	HoldPart      int           // 10: and never more than one part in so many of the time that is left (S-101)
	MemoryWait    time.Duration // 300 ms: how long the start waits for the memory core (FG25)
	LiveFrame     time.Duration // 50 ms: the text of this time goes into one live frame (FG24)
	RetryFor      time.Duration // 5 min: how long a model step is tried again, all waits together (RC74)
	StopGrace     time.Duration // 2 s: how long a running tool may still answer after a stop (FG54)
	ToolMargin    time.Duration // 30 s: how long the engine waits past the time limit of a tool
	JournalFor    time.Duration // 30 s: how long a journal entry is tried again
	HandleFor     time.Duration // 60 s (estimate): how long a job handle that does not open is tried (runstate.ErrHandle)
	UpdateEntries int           // 100: the calls of one run that get entries on the task (RC87)
	ScriptCalls   int           // 200: the calls that the scripts of one command in the sandbox may make (TL18)
	Tools         toolcall.Limits
}

// Run is one run as a hook sees it (FG7, FG15). A hook uses it only inside the call it was given to: the run's own task
// waits there. Only Row, Context and Fence never change what they return. Left and Flags may be called by any task.
type Run interface {
	Context() port.RunContext
	Fence() core.Fence
	Row() runstate.RunRow
	Turn() core.Turn
	// Append writes one journal entry behind the last one, and tries again until it is written or the time for it is
	// over. plain is the body before it is sealed (journal.EncodeBody).
	Append(kind journal.Kind, plain []byte) (journal.Pos, error)
	// Transcript reads the conversation from the journal; the engine itself keeps none. It is nil when the journal
	// cannot be read, and the run then parks when the hook returns.
	Transcript() []dialect.Block
	// Pieces is the request of the run. Reset it after a compaction. It is nil before the conversation begins, and when a
	// run that waited has given it up.
	Pieces() *prompt.Pieces
	// Inject adds a notice as the next message. It is recorded with the next journal entry that holds notices.
	Inject(b dialect.Block) error
	// LastUsage is the count of the last answer, and LastStop why that answer ended; zero before the first one.
	LastUsage() port.Usage
	LastStop() dialect.StopReason
	// Totals is what the attempt used up to now, for its close entry.
	Totals() *journalv1.Totals
	// Flags is what the run has read up to now (FG51): whether private data was among it, and the outside hosts that it reached.
	// It is meant for the store at a park and at an end, so that the order has it (FG51). What a call reads is known here once its
	// result is noted. The caller may keep and change the list.
	Flags() runstate.Flags
	// SentBefore says of a command of the sandbox that an older holder of the run planned whether it may have been sent. One
	// that was only planned when the run parked never was (FG59). A run that cannot say counts it as sent. The sandbox asks
	// before it runs the command under its old key.
	SentBefore(key core.ToolKey) bool
	// Earlier has, while the run parks, the changes of earlier attempts because of which its call waits for a person (FG58). A
	// life cycle puts them into the entry and into the row of the park. Empty for every other park.
	Earlier() runstate.EarlierChanges
	// Left is the held time that the run may still use (FG45): the least of what the limits of the order and of one run
	// leave. A sandbox is kept for no more than a part of it (FG38). It is zero for a run that does not go on.
	Left() time.Duration
	Connection() port.ConnectionRef
	// SwitchConnection makes the run go on with another pair of its manifest. It is called between two turns or from
	// ContextControl.OnModelError.
	SwitchConnection(c port.ConnectionRef) error
	// Approve notes a yes to the calls with these digests: of a person, or of the host for a call that it holds (S-101).
	// One digest is one yes for one call (U18).
	Approve(digests ...core.Digest)
	// Progress tells whoever watches how far a tool call of the turn is. It is dropped once the call has ended.
	Progress(call uint16, text []byte)
}

// Verdict says what became of a run (FG15).
type Verdict uint8

// The verdicts.
const (
	Continue Verdict = 0 // the run goes on with the next turn
	Parked   Verdict = 1 // it gave its place back and waits
	Ended    Verdict = 2 // the attempt is over
	Lost     Verdict = 3 // another copy holds it, or will: nothing more is written here
)

// Hooks are the parts of the engine that have packages of their own (FG15, FG26, FG30, FG8). For a member that is nil the
// engine does the least that is right, and parks a run that needs the missing part (ErrNotBuilt).
type Hooks struct {
	Lifecycle Lifecycle
	Recovery  Recovery
	Context   ContextControl
	Sandbox   SandboxSession
	External  ExternalLoopServer
	Calls     CallHook // nil: every call may run and no result is changed
}

// Lifecycle ends, parks and resumes runs (FG12 to FG16, FG50). The engine has written the results it has before it calls
// Park, Finish or Fail, and does nothing for the run after them.
type Lifecycle interface {
	// Park gives the place back: the park entry first, then the fenced write. due is zero when only a wake resumes the
	// run. With core.ParkJournalUnavailable there is no entry, because none can be written, and with core.ParkNoProgress
	// and core.ParkHandleUnavailable there is none either, because the journal of the run is not read.
	Park(ctx context.Context, r Run, why core.ParkReason, due time.Time, note string) error
	// Settle is asked by recovery about a run whose journal ends with a park or a close entry although its row does not say so:
	// the copy before died in between (FG27, FG30). f is the fence of the new holder, and entries are the accepted ones with open
	// bodies. It makes the state write that the last entry stands for, and changes nothing when that write was made after all.
	// settled says that nobody goes on with the run; any other run is taken over. An error that wraps runstate.ErrState means
	// that the order of a parked run was closed: the run then ends as stopped.
	Settle(ctx context.Context, f core.Fence, row runstate.RunRow, entries []journal.Entry) (settled bool, err error)
	// Resume is called when a run goes on whose conversation was read from the journal, before the next step: a parked run
	// that has its place again, and a run that was taken over from another copy. A yes, of a person or of the host, comes
	// in here (Run.Approve). After a takeover a yes counts only as often as its digest is not that of a call that got its
	// result since the run parked last (GR667).
	Resume(ctx context.Context, r Run) error
	// Finish is called when the model says that it is done. Continue sends it back to work, normally after Run.Inject. Before
	// Finish writes that the run ends or parks it gives the sandbox back (SandboxSession.Release), so that what it writes can
	// name the saved files.
	Finish(ctx context.Context, r Run) (Verdict, error)
	// Fail closes the attempt after a limit, a stop or an error, and decides whether there is another attempt (FG16). A
	// parked run that a person stopped comes here too; it has no place.
	Fail(ctx context.Context, r Run, cause Cause) (Verdict, error)
}

// CauseKind says why an attempt ends without being done (FG16, FG45, FG54).
type CauseKind uint8

// The kinds of causes.
const (
	CauseLimit CauseKind = 1
	CauseStop  CauseKind = 2
	CauseError CauseKind = 3
)

// Cause is why an attempt ends without being done (FG16).
type Cause struct {
	Kind  CauseKind
	Limit Limit // with CauseLimit
	Err   error // with CauseError; for records, never for the model or a person
	// Unread means, with CauseStop, that the journal of the run is not to be read or written (core.ParkNoProgress,
	// core.ParkHandleUnavailable): the run ends by its row alone.
	Unread bool
	// Incomplete means that the journal is known to have lost confirmed entries. What is left is not counted, so the end
	// has no numbers (runstate.EndInput.Totals).
	Incomplete bool
}

// Limit names what a run used up (FG45, FG47).
type Limit uint8

// The limits that end a run.
const (
	LimitTurns   Limit = 1
	LimitTime    Limit = 2 // the held time of the order, or the longest run
	LimitTokens  Limit = 3
	LimitMoney   Limit = 4
	LimitCredits Limit = 5
	LimitRepeat  Limit = 6 // the same call with the same result too often in a row
)

// Recovery takes over the runs of a shard that another copy held (FG30, FG42).
type Recovery interface {
	// Adopt is called, in a task of its own, for every shard that the copy gets, with what shard.Owner.Adopt was told. It
	// gets the runs from Engine.LeftOver and hands each of them to Engine.TakeOver, or ends it. Before it calls
	// Engine.LeftOver it ends the held time of the holder before for the runs that only have their place: from that call on,
	// the engine starts them (FG42).
	//
	// ctx ends when the shard is lost; Engine.Leaving says when a planned hand-over waits for it. After an error it is
	// called again, and ten seconds later also when a run in progress was left over: every such run holds its place and
	// nobody works on it.
	Adopt(ctx context.Context, e *Engine, g runstate.ShardGrant, previous *runstate.Lease) error
}

// oneAtATime is what a Recovery can do beside Adopt, as engine/recovery does. A run that stands at runstate.AloneFrom
// takeovers or more and gets its place, after "go on" for one, is not begun before its turn among the runs that are taken
// up alone. Alone does not wait: it calls start once, when the turn comes, and the next such run waits until over reports
// true, or for as long as the Recovery bounds it.
type oneAtATime interface {
	Alone(tries int16, start func() (over func() bool))
}

// ContextControl keeps the conversation inside the window of the model (FG26, S-099, RC74).
type ContextControl interface {
	// BeforeStep is called before every request, when all messages of the turn are there. An error ends or parks the run; for
	// the three errors that met of OnModelError names, it parks with core.ParkModelConnection.
	BeforeStep(ctx context.Context, r ContextRun) error
	// OnModelError is asked when a model step failed before its answer began, and when the conversation is too long
	// (port.ErrTooLong, whatever the provider called it). try counts from 1 within a turn. The engine waits and asks
	// again, unless giveUp. When the conversation is still too long after a compaction in here, the attempt ends. Without a
	// compaction the hook is asked at most three times in a turn, and then the run parks.
	//
	// met is the port.ErrCapReached, port.ErrAuthFailed or port.ErrUnknownModel that the run's own model, or one of its
	// fallbacks, answered to a question of the hook. A person has to look after that connection, so the run parks at once with
	// core.ParkModelConnection, and nothing else that the hook returned counts (WD44). A cheaper model that only writes
	// summaries is not one of them: its refusal is for the report of the hook.
	OnModelError(ctx context.Context, r ContextRun, err error, try int) (wait time.Duration, giveUp bool, met error)
	// Result returns the text for the model in place of result.Body (FG21). It is asked about every call that ran, one after
	// another and before the result is recorded, so the journal and the request have the same text.
	Result(r ContextRun, p toolcall.Planned, result port.ToolResult) (body []byte)
}

// ContextRun is a run as a ContextControl sees it (FG26). The rules of Run hold.
type ContextRun interface {
	Run
	// History reads the conversation from the journal, with what a compaction has to know about it. After an error the
	// run parks or ends when the hook returns, whatever the hook answers.
	History() (History, error)
	// Model is the record of the model that the run asks now.
	Model() dialect.ModelRecord
	// Route is the record of a pair of the manifest as the run would ask it now: that of the catalogue, and the pool
	// behind the pair where one is known.
	Route(ctx context.Context, c port.ConnectionRef) (dialect.ModelRecord, error)
	// Pool is the id of the pool behind a pair, for port.StepRequest; empty when none is known.
	Pool(c port.ConnectionRef) string
	// Moved takes the pool record that a step of the hook's own was answered with (port.ErrRouteMoved). When the pair is
	// the run's, the run is built again for that pool, from the journal. An error means that the record was not taken.
	Moved(c port.ConnectionRef, pool port.PoolRecord) error
	// Compacted writes the entry of a compaction. After an error the run parks or ends when the hook returns, except after
	// journal.ErrTooLarge: then nothing was written and the run goes on as it was.
	Compacted(m *journalv1.Compacted) error
	// Rebuild makes the pieces of the run anew from blocks of a History: after a compaction, or with shorter results. The
	// prefix and the memory core keep their bytes. After an error the run parks or ends when the hook returns.
	Rebuild(blocks []dialect.Block) error
	// Changes returns the change rows of the order, those of earlier attempts among them.
	Changes() ([]runstate.ChangeRow, error)
	// Ready waits, and then returns when the lease of the copy can be proved and the run may still act. A hook calls it before
	// each model step of its own, also before each further try (FG29, AD21). The error is ErrStopped, ErrLost or ErrNotAllowed, as
	// errors.Is tells, and then the hook does nothing more. BeforeStep returns it as it is, and the run parks with its reason;
	// OnModelError asks for another try without a wait, and the engine finds the same reason in front of it.
	Ready(after time.Duration) error
	// Note is a place for what the hook wants to know about the run at its next call. It is empty when the run comes to
	// this copy, and gone with it.
	Note() *any
}

// History is the conversation of a run as its journal has it (FG26, FG27).
type History struct {
	Blocks []dialect.Block
	Turns  []core.Turn // the turn of each block; what came before an answer belongs to the turn of that answer
	// Changing has the calls that changed something or may have. Their results must not be replaced by a note that asks to
	// run the call again.
	Changing map[CallName]bool
	// Replaces has the key of every successful result that names one (port.ToolResult.Replaces): of the results with one
	// key only the newest stays whole.
	Replaces map[CallName]string
	// Compacted is the entry of the last compaction, nil before the first one.
	Compacted *journalv1.Compacted
	// Fresh says that no answer came since that compaction: another one would find nothing new.
	Fresh bool
	// Fixed is the size in bytes of what stands before the blocks: the prefix and the memory core.
	Fixed int
}

// CallName names a call within a run: providers give the ids of calls anew in each answer (FG22).
type CallName struct {
	Turn core.Turn
	ID   string // the provider's id
}

// Backoff is the wait before a try of a model step, from 1 on: it doubles from a second to a minute, and half of it is
// random (RC74). A hook that asks a model itself waits as the engine does.
func Backoff(random io.Reader, try int) time.Duration {
	d := min(time.Second<<min(max(try, 1)-1, 6), time.Minute)
	var b [4]byte
	if _, err := io.ReadFull(random, b[:]); err != nil {
		return d
	}
	return d/2 + time.Duration(uint64(d/2)>>16*uint64(binary.BigEndian.Uint32(b[:]))>>16)
}

// SandboxSession runs the calls that work in the sandbox of a run (FG35 to FG40, S-101).
type SandboxSession interface {
	// Exec runs one call. Reading calls of one answer come at the same moment, each from a task of its own; for them the
	// hook uses Context, Fence, Row, Turn, Left and SentBefore of the run and nothing else.
	Exec(ctx context.Context, r Run, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error)
	// Flags is called after an answer whose calls read private data or reached a new outside host (W10), and with what the
	// journal says whenever a run is taken up, also when that is nothing: the session may have ended its work for the run
	// before, and hears here that the run is back.
	Flags(ctx context.Context, r Run, private bool, hosts []string) error
	EndOfTurn(ctx context.Context, r Run) error
	// Release is called when a run stops working here, whether it had a sandbox or not: before Lifecycle.Park and
	// Lifecycle.Fail, and after a Finish that ended or parked the run. A run that another copy takes over keeps its sandbox.
	//
	// It saves the files of the run and gives its sandbox back, in a bounded time. checkpoint is the name of the newest saved
	// files, empty when there are none; the park entry, the close entry and the row take it (FG39). It is right after an error
	// too: then it can name older files, because the last ones could not be saved. A second call for the same end changes
	// nothing and returns the same name.
	Release(ctx context.Context, r Run) (checkpoint string, err error)
}

// ExternalLoopServer drives a run whose loop is the SDK of a provider (FG8).
type ExternalLoopServer interface {
	// Run drives the whole run. An error is the reason why the run parks or closes, and the engine does that.
	Run(ctx context.Context, r ExternalRun) (Verdict, error)
	ToolCall(ctx context.Context, r ExternalRun, in ExternalCall) (ExternalResult, error)
	Mirror(ctx context.Context, r ExternalRun, in ExternalBatch) (accepted uint64, err error)
	End(ctx context.Context, r ExternalRun, outcome ExternalOutcome) error
}

// ExternalCall is one tool call of the loop of a provider's SDK (FG8). The code that runs in a sandbox does not use it: its
// calls are ScriptToolCall.
type ExternalCall struct {
	Origin    port.CallOrigin
	StartID   string // the start of the loop that makes the call
	ID        string // unique within the run; the same id again returns the first result
	Tool      string
	Arguments []byte // JSON
}

// ScriptToolCall is one tool call of the code that runs in the sandbox, while the command that started the code runs (TL18).
//
// Invariants: Parent is the key of that command, in the organization and the run of the request; a call without it is refused.
// The same ID under the same Parent gets the first result and runs nothing twice. The call is planned, checked, recorded in
// the journal and counted like a call of the model, never waits for a person, and belongs to no loop.
type ScriptToolCall struct {
	ID        string // the id that the code gave
	Tool      string
	Arguments []byte // JSON
	Parent    core.ToolKey
}

// ScriptToolResult is what the code gets for a ScriptToolCall (TL18).
type ScriptToolResult struct {
	Result port.ToolResult
	Stop   bool // the code must end after this call
}

// ScriptRequests is where the tool calls of the code in a sandbox come in (TL18, RC82). Engine implements it, for the engine
// service. It is a way of its own: nothing of it depends on a loop outside the engine.
type ScriptRequests interface {
	// ScriptToolCall returns when the call has its result. ErrNoCommand means that the command does not run here at this
	// moment, and ErrLost that this copy does not hold the run, or may not hold it any more. After both the same request is
	// sent again, here or to the holder of the run, and gets the first result.
	ScriptToolCall(ctx context.Context, org core.OrgID, run core.RunID, in ScriptToolCall) (ScriptToolResult, error)
}

// ScriptRecords is what a Run whose journal can be read answers besides (TL18): which calls the code of a command made. A
// command whose code made a call that changes something or is counted must not be run a second time by the engine:
// journal.MayRepeat over these calls is the one question about that.
type ScriptRecords interface {
	ScriptCalls(command core.ToolKey) ([]journal.ScriptCall, error)
}

// ExternalResult is what the caller of an ExternalCall gets (FG8).
type ExternalResult struct {
	Result port.ToolResult
	Stop   bool // the loop must end after this call
}

// ExternalBatch is one batch of the session of an external loop (FG8).
type ExternalBatch struct {
	StartID       string
	Sequence      uint64   // from 1, without gaps, over all loops of the run
	Entries       [][]byte // stored as they are
	DroppedBefore bool     // a batch was lost, and none was stored since
	OpenCallIDs   []string // the calls whose results the session does not hold yet
}

// ExternalOutcome says how an external loop ended (FG8). The numbers are those of the engine service.
type ExternalOutcome struct {
	StartID   string
	Kind      uint8 // 1 finished, 2 out of turns, 3 stopped, 4 failed
	FinalText string
	Turns     uint32
}

// ErrNoLoop means that no request of an external loop is taken for the run at this moment (FG8): it does not run here, it has
// ended or parked, or the copy is still reading its journal. The worker asks again, and gives its loop up when that lasts
// (docs/architecture/external-loop.md).
var ErrNoLoop = errors.New("engine: no external loop of this run is served here")

// ErrNoCommand is returned for a ScriptToolCall whose command does not run here now.
var ErrNoCommand = errors.New("engine: the command of this script does not run here")

// ErrOldStart means that a request names a start that is over (FG8): a later one stands in the journal, or the loop of this one
// has ended. Its loop ends without a report.
var ErrOldStart = errors.New("engine: this start of the external loop is over")

// ExternalRequests is where the requests of an external loop come in (FG8, RC82). Engine implements it, for the engine service.
//
// Each request names the start of its loop, and only the last start of the journal is served. An older one gets ErrOldStart.
// A later one than this copy knows gets ErrLost: the copy may have lost the run without knowing it yet. After every error but
// ErrOldStart the same request is sent again, here or to the next holder of the run, and gets the first answer: ErrLost means
// that this copy does not hold the run, or may not hold it any more, ErrNoLoop that nobody takes the request at this moment.
type ExternalRequests interface {
	// ExternalToolCall returns when the call has its result.
	ExternalToolCall(ctx context.Context, org core.OrgID, run core.RunID, in ExternalCall) (ExternalResult, error)
	// MirrorSession returns the highest number of a batch that is in the journal. When it is not below that of the batch, the batch
	// is stored. When it is, nothing of the batch is stored and it covers no call, and that is no error: the worker goes on with
	// the batch after that number, or says DroppedBefore when it has that batch no longer.
	MirrorSession(ctx context.Context, org core.OrgID, run core.RunID, in ExternalBatch) (uint64, error)
	// EndExternalLoop tells the run that its loop has ended. It returns when the journal shows what that led to.
	EndExternalLoop(ctx context.Context, org core.OrgID, run core.RunID, outcome ExternalOutcome) error
}

// ExternalRun is a run whose loop runs at a worker outside the engine, as its ExternalLoopServer sees it (FG8). The run's own
// task calls the methods, except Ring, inside ExternalLoopServer.Run.
//
// Their errors are those of the engine's own loop. ExternalLoopServer.Run returns them as they are, and the engine then
// parks or closes the run.
type ExternalRun interface {
	Run

	// LastStart returns the id of the last start in the journal, empty without one, and whether the journal shows that its
	// loop is over: it said its last words, or the run parked. Any other loop may still run, also when another copy started
	// it.
	LastStart() (id string, over bool)
	// NewStart writes the next start into the journal and returns what the loop is started with: its id, the texts of the
	// manifest and the memory core, the tools of the run, the turns that are left, every mirrored entry, and what the model
	// has to be told. For a new session that begins with the order. For one that goes on it is what people and the engine
	// said since the last mirrored batch, or a text of its own when nobody said anything. Calls without a result get one
	// first, so none of them runs any more.
	NewStart(ctx context.Context) (port.ExternalStart, error)
	// Check stands in front of a start of the loop and of its calls: the lease, a hand-over of the shard, an emergency
	// stop, the access of the person, and the limits of the run.
	Check() error
	// Calls runs calls that have no result yet, and returns the results by their ids. A call that another holder began goes
	// on, and runs first. With an error the calls that got a result are still in the map. more is false when every result
	// asks for the end of the run.
	Calls(ctx context.Context, calls []ExternalCall) (results map[string]port.ToolResult, more bool, err error)
	// FirstResult returns the result that the call with this id got, also from another holder, and whether there is one. A
	// notice that the engine had for the model at that moment stands behind it, as in the map of Calls.
	FirstResult(id string) (r port.ToolResult, known bool, err error)

	// Mirrored returns the number of the last mirrored batch in the journal; 0 when there is none.
	Mirrored() uint64
	// Mirror writes the next batch. The session in it has everything that the loop was told up to now, except the results of
	// the open calls; a batch of which that is not sure must not be written, because the journal has no place to say so.
	Mirror(sequence uint64, entries [][]byte, open []string) error
	// Gained reports whether a batch came since the last start.
	Gained() bool
	// Uncovered reports whether a change was made that no mirrored batch covers. A loop that is started again from the
	// mirrored entries does not know of it and would make it a second time, and FG58 protects only another attempt.
	Uncovered() bool

	// Steered reports whether a message of a person waits.
	Steered() bool
	// Steer writes the messages that wait into the journal, and reports whether there were any. NewStart has them from then
	// on. It is called only while no loop runs: a loop that runs would never hear of them.
	Steer(ctx context.Context) (bool, error)

	// LastWords writes the last text of a loop that is done.
	LastWords(ctx context.Context, text string) error
	// Silent reports whether the journal ends with the last text of a loop, and nobody has looked yet whether the job is
	// done.
	Silent() bool
	// Finish asks for the proof that the job is done (Lifecycle.Finish). With Continue the loop goes on, and NewStart has
	// what the life cycle said.
	Finish(ctx context.Context) (Verdict, error)

	// ReachedLimit returns the error that ends the attempt because of a limit.
	ReachedLimit(l Limit) error
	// Wait waits for d, and shorter when come reports true after a Ring. It returns an error when the run was stopped, when
	// it goes to another copy, and when its time is used up.
	Wait(d time.Duration, come func() bool) error
	// Ring makes Wait look again. Any task may call it.
	Ring()
	// Afterwards calls fn when the run has parked or ended here: with nil when the journal says so, and otherwise with
	// ErrLost or ErrNoLoop.
	Afterwards(fn func(err error))
}

// CallHook stands around each tool call (GR615, DV-22). It is the rule of whoever runs the engine, for example an
// approval on the command line.
type CallHook interface {
	// Before is asked when the call would start, after the lease was checked, and again when the call had to wait for a
	// person. It is asked about one call of a run at a time. A refusal that is not nil becomes the result of the call. An
	// error does too, with its text.
	Before(ctx context.Context, r Run, p toolcall.Planned) (*Refusal, error)
	// After may change the result of a call that ran, and nothing else of it. An error becomes the result. Reading calls of
	// one answer come here at the same moment.
	After(ctx context.Context, r Run, p toolcall.Planned, result port.ToolResult) (port.ToolResult, error)
}

// Refusal is the answer of a hook that does not let a call start (GR615).
type Refusal struct {
	Text   string // what the model reads; empty takes the text loop/blocked.txt
	EndRun bool   // asks the run to end when every call of the answer does
	// Declined says that a person answered no, or that nobody answered in time. When the call waited because of payments of an
	// earlier attempt, the model then reads the text engine/earlier_payment.txt, which names them, in place of Text. A call
	// that gets neither a yes nor this refusal waits again: no answer is never a yes.
	Declined bool
}

// WakeReason says why somebody wakes a run (FP10). The numbers are those of the engine service.
type WakeReason uint8

// The reasons.
const (
	WakePlaced WakeReason = 1 // the run got its place
	WakeResume WakeReason = 2 // a parked run got a place again
	WakeSignal WakeReason = 3 // a stop or a steer message was stored
)

// WakeStatus is the answer to a wake (FP10). The numbers are those of the engine service.
type WakeStatus uint8

// The answers.
const (
	WakeAccepted     WakeStatus = 1
	WakeNotHolder    WakeStatus = 2 // the copy does not hold the shard of the run, or gives it away
	WakeDraining     WakeStatus = 3 // the copy gives its shards away and starts no run
	WakeOverCapacity WakeStatus = 4 // the run starts when there is room (FG48)
)

// Taken is a run that Recovery made ready to go on (FG30). The open entry of the new epoch is written before Engine.TakeOver,
// for every run that has an entry.
type Taken struct {
	Row     runstate.RunRow
	Entries []journal.Entry // the accepted chain with open bodies, as journal.Load returns it, and what recovery added
	Last    journal.Pos     // the last of them; both are empty for a run whose first entry was never written
}

// Stats is what an engine reports about itself (FG53). Counters rise for the life of the engine.
type Stats struct {
	Shards   int
	Runs     int // runs the copy holds, those that are only listed included
	Phases   map[string]int
	Draining bool

	Started, Resumed, Parked, Ended, Lost uint64 // runs, by what became of them
	Turns, ModelRetries                   uint64
	ScriptsDiverged                       uint64 // replays of a script that asked other questions than before: a fault in the determinism
	Panics                                uint64 // caught in a run, in a hook, in a port or in Watch: each is a fault in code
	LastPanic                             string // the last one, with its stack
	Dropped                               uint64 // Updates entries that could not be written
	Unsettled                             uint64 // runs whose end could not be written; a sweep takes them up again
	StopsApplied                          uint64
	EarlierPayments                       uint64        // parks with core.ParkEarlierPayment; a run that parks again counts again
	LongestStop                           time.Duration // from reading a stop to the last thing that ran
	HandleParks                           uint64        // parks with core.ParkHandleUnavailable
}

// EventKind names one kind of event of the loop (FG24). The names that String returns are those of the scenarios
// (conformance/FORMAT.md).
type EventKind uint8

// The events, in the order in which a run sends them.
const (
	EventRunStart      EventKind = 1
	EventTurnStart     EventKind = 2
	EventMessageStart  EventKind = 3
	EventMessageUpdate EventKind = 4 // a piece of an answer
	EventMessageEnd    EventKind = 5
	EventToolStart     EventKind = 6
	EventToolUpdate    EventKind = 7
	EventToolEnd       EventKind = 8
	EventTurnEnd       EventKind = 9
	EventRunEnd        EventKind = 10
)

// String returns the name of the event in the scenarios.
func (k EventKind) String() string {
	names := [...]string{
		"agent_start", "turn_start", "message_start", "message_update", "message_end",
		"tool_execution_start", "tool_execution_update", "tool_execution_end", "turn_end", "agent_end",
	}
	if k < EventRunStart || int(k) > len(names) {
		return "event"
	}
	return names[k-1]
}

// Event is one thing that happened in a run (FG24). Which fields are set follows from the kind.
type Event struct {
	Kind EventKind
	Turn core.Turn

	// Message is the id of a message: that of the signal for a steer message, that of the model call for an answer, and
	// "r:" with the id of the call for a result.
	Message string
	// Block is the whole message, at its end; for messages that do not arrive piece by piece also at its start.
	Block *dialect.Block
	Stop  dialect.StopReason // the end of an answer
	Err   string             // why an answer failed

	Part     int // an update: the place of the part in the answer
	PartKind dialect.AnswerKind
	Text     []byte // the text of an update

	Call      string // the provider's id of the call
	Tool      string
	Arguments []byte // the start of a call: as the model wrote them
	Failed    bool   // the end of a call and its result
	EndRun    bool
	Details   []byte        // what the owner of the tool adds for people
	Took      time.Duration // how long the tool ran
	Ran       bool          // it did run

	Calls    []string // the end of a turn: the calls of the answer, in order
	Messages []string // the end of the run: its messages
}
