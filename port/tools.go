package port

import (
	"context"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
)

// ToolGateway is the engine's way to its tools (FG23, FG32, FG59, RC26, RC73, GR58).
// Catalogue and Plan use memory only; Execute and CloseKey reach the owner of the tool,
// which checks the permission again. docs/architecture/tools-and-changes.md has the
// contract an owner must meet.
type ToolGateway interface {
	// Catalogue returns what a run's prompt needs to know about its tools: core set,
	// index, deferred list, general pair, limits per tool.
	Catalogue(ctx context.Context, m ManifestRef) (ToolCatalogue, error)
	// Plan decides one call before anything runs: grant check, effect kind, scope,
	// target, canonical arguments, approval rule (U18).
	Plan(ctx context.Context, rc RunContext, call ToolCall) (ToolPlan, error)
	// Execute runs a planned call under its key. The same key with the same digest
	// returns the first result again and changes nothing.
	Execute(ctx context.Context, rc RunContext, p ToolPlan, key core.ToolKey) (ToolResult, error)
	// CloseKey asks the owner what became of a key and closes it for ever:
	// Done{Result} | Refused | Unknown (FG59).
	CloseKey(ctx context.Context, rc RunContext, tool string, key core.ToolKey) (CloseOutcome, error)
}

// ToolCatalogue is what the gateway tells the prompt builder about the tools of one
// manifest (FG20, RC91, AD25). The engine hard-codes no tool name: the
// general pair is whatever the catalogue names.
type ToolCatalogue struct {
	// Core is the core set: the tools whose definitions always stand in the prompt (AD25).
	Core []ToolDef
	// Index is the text that lists the other granted tools by name, for the model to
	// search in.
	Index []byte
	// Deferred is all other granted definitions, for providers that keep deferred
	// definitions out of the context, within the caps of RC91.
	Deferred []ToolDef
	// Search and Run are the general pair the model uses where deferred definitions
	// are not available: one finds a definition, the other calls a found tool (RC91).
	Search ToolDef
	Run    ToolDef
	// Limits holds the limits of each granted tool by name (TL4).
	Limits map[string]ToolLimit
	// Registry is the digest of the tool registry release the catalogue was built
	// from; it equals the manifest's (AD20).
	Registry [32]byte
}

// ToolLimit is the limits of one tool (TL4, TL18).
type ToolLimit struct {
	MaxResultBytes int           // a longer result is cut by the gateway
	Timeout        time.Duration // how long one call may take
}

// ToolDef is one tool definition as the model sees it (FG20, RC91). It is the type of
// the request-family module, so that the prompt builder passes it on unchanged.
type ToolDef = dialect.ToolDef

// CallOrigin says who asked for a tool call (FG8, TL18).
type CallOrigin uint8

// The origins of a tool call.
const (
	// OriginNotKnown says that nobody knows who asked: a record that was written before the origin was kept. It is not
	// OriginEngineLoop, and a host must not read it as one.
	OriginNotKnown CallOrigin = 0
	// OriginEngineLoop is a call of the engine's own loop.
	OriginEngineLoop CallOrigin = 1
	// OriginSandboxScript is a call made by a script in the sandbox; TL18 caps the calls
	// of one script.
	OriginSandboxScript CallOrigin = 2
	// OriginSDKLoop is reserved for ever: it was a call of the loop of a vendor's SDK. No part of the engine makes one (FG8).
	OriginSDKLoop CallOrigin = 3
	// OriginScript is a question of a script that the tool script__run runs (port.ScriptRunner). It has an ExternalID.
	OriginScript CallOrigin = 4
	// OriginHost is a call of a move of the host's Procedure.
	OriginHost CallOrigin = 5
)

// ToolCall is one tool call the model asked for (FG22, FG32).
type ToolCall struct {
	// Number is the call's number within its turn, in the model's order, from 1. It
	// is the last part of the tool key.
	Number uint16
	// ProviderID is the provider's id of the call; the result names it again.
	ProviderID string
	// Tool is the name the model called. With the general pair it is the pair's "run"
	// tool, and the gateway finds the real tool in the arguments.
	Tool string
	// Arguments is the arguments as the JSON the model wrote.
	Arguments []byte
	Origin    CallOrigin
	// ExternalID is the external_call_id of a call that did not come from the
	// engine's own loop; a repeated request with it returns the first result.
	ExternalID string
}

// ApprovalNeed says what a call waits for before it runs (U18, S-101): nothing, or one
// yes, which a person gives, which the host gives, or which the host gives once both
// have said so. Every wait travels the same path: the run keeps its place for a while,
// then parks, and the call runs once when the yes is there. Only a call that waits because
// of what an earlier attempt did parks the run at once.
type ApprovalNeed uint8

// The rules a plan can carry. Zero is not a rule: a plan that forgot the field is
// refused.
const (
	// ApprovalNone lets the call run.
	ApprovalNone ApprovalNeed = 1
	// ApprovalAskPerson parks the run until a person approves the call.
	ApprovalAskPerson ApprovalNeed = 2
	// ApprovalHostHolds says that the host holds the call for a reason of its own, such
	// as a connection that is away or a limit that is closed. Nothing is sent until the
	// host gives the yes, and nobody is asked to approve anything.
	ApprovalHostHolds ApprovalNeed = 3
	// ApprovalHostHoldsAndAskPerson says both: the host holds the call and a person has
	// to approve it. A call has one yes and the yes carries no reason, so the host gives
	// it only when the person has approved and what it holds the call for is over: a yes
	// of the host never stands for that of a person. For the people of the task this is
	// a call that waits for a person.
	ApprovalHostHoldsAndAskPerson ApprovalNeed = 4
)

// Valid reports whether n is one of the rules above.
func (n ApprovalNeed) Valid() bool { return n >= ApprovalNone && n <= ApprovalHostHoldsAndAskPerson }

// ToolPlan is the gateway's decision about one call, made before anything runs (FG23,
// FG32, U18).
type ToolPlan struct {
	Tool      string
	Effect    core.EffectKind
	Scope     core.Scope
	Target    string       // what the call changes, as the gateway names it
	Canonical []byte       // RFC 8785 arguments
	Digest    core.Digest  // core.DigestOf(Tool, Canonical)
	Approval  ApprovalNeed // what the call waits for before it runs
	Sandbox   bool         // a sandbox tool: goes through SandboxBroker
	// Script marks the tool that runs a script (script__run). The engine runs it itself, through ScriptRunner: the call
	// runs alone and has no change row of its own, because every change that the script makes has one.
	Script   bool
	MaxBytes int // the tool's own result limit (TL lines)
	// Money says whether the call moves money. The owner of the tool says so; a gateway that does not know leaves it zero.
	// Whatever is not core.MoneyNo counts as money: after a payment of an earlier attempt such a call waits for a person.
	Money core.Money
	// Counted says whether the call costs credits or is a call of an app, so that making it a second time would cost or act a
	// second time, also when it only reads. It is not Money: a search that costs credits moves no money and waits for no
	// person. The owner of the tool says so; a gateway that does not know leaves it zero, and whatever is not core.MoneyNo
	// counts as yes.
	Counted core.Money
	// MaxTime is the longest that this one call may take, read by SandboxBroker.Exec only (FG38, FG41). The engine sets it
	// right before it sends the call: the time that the run has left, less the smaller of 60 s and a tenth of the limit
	// that this time comes from, and at least 10 s. Zero means "not said": the run has no limit of time. It is no part of
	// the call: Digest does not cover it, and the same call under the same key with another MaxTime is the same call. A
	// broker takes the smallest of what the call asks for, its own limit and this.
	MaxTime time.Duration
	// Origin says who asked for the call, as ToolCall.Origin did when it was planned (FG8). The engine writes it, whatever
	// the gateway put here, and it stands in the plan also after a restart. It is a fact for records and gives no right: a
	// host never allows more, and asks for nothing less, because of it. OriginNotKnown means that the engine has no record
	// of it. It is no part of the call: Digest does not cover it.
	Origin CallOrigin
}

// ToolStatus is how a tool call ended (FG32, RC26).
type ToolStatus uint8

// Answered reports whether the status says that the call ran and that its result is known, as a success or as a failure
// (FG59). Every other status leaves open what became of the call.
func (s ToolStatus) Answered() bool {
	return s == ToolOK || s == ToolReplayed || s == ToolError
}

// The statuses of a tool result.
const (
	// ToolOK means the call ran.
	ToolOK ToolStatus = 1
	// ToolReplayed means the owner knew the key and digest and returned the first result of a
	// call that succeeded.
	ToolReplayed ToolStatus = 2
	// ToolError means the call failed; the body says why, in words for the model. A repeated
	// call whose first result was a failure gets ToolError again, with the same body.
	ToolError ToolStatus = 3
	// ToolDigestMismatch means the owner knew the key with another digest and refused.
	ToolDigestMismatch ToolStatus = 4
	// ToolKeyClosed means the key was closed before the call arrived (FG59).
	ToolKeyClosed ToolStatus = 5
	// ToolKeyExpired means the key is older than the owner's window (RC26).
	ToolKeyExpired ToolStatus = 6
	// ToolUnknown means an outside system got the call and gave no answer (FG33).
	ToolUnknown ToolStatus = 7
)

// TrustLabel says where the content of a result comes from (FG51).
type TrustLabel uint8

// The labels of a tool result.
const (
	// LabelInside is content from inside the host platform.
	LabelInside TrustLabel = 1
	// LabelOutsideContent is content from outside; the model is told not to take
	// instructions from it.
	LabelOutsideContent TrustLabel = 2
)

// ToolResult is the result of one tool call (FG32, FG51, W10).
type ToolResult struct {
	Status    ToolStatus // OK | Replayed | Error | DigestMismatch | KeyClosed | KeyExpired | Unknown
	Body      []byte     // already cut to MaxBytes by the gateway
	Label     TrustLabel // Inside | OutsideContent (FG51)
	Private   bool       // private data was read (W10)
	Hosts     []string   // the outside hosts the call reached (FG51)
	Truncated bool       // the gateway cut the body
	// Content is text and images in their order, for a result that holds an image
	// (FG34). Body is empty then.
	Content []dialect.ContentPart
	// Details is data beside the text, as JSON: for people and for the run's own policy,
	// never for the model.
	Details []byte
	// EndRun asks the run to end after this batch of calls. It ends when every result of
	// the batch asks for it.
	EndRun bool
	// WaitFor is the order that the run has to wait for before it goes on: the call placed it, and its result comes later
	// (FG49). The engine follows it only when it names an order of the same organization whose parent is the order of this
	// run, and ignores it otherwise. In a result of a sandbox it is ignored always: what runs there cannot park a run.
	WaitFor core.OrderID
	// Replaces is a key that the gateway gives to results of which only the newest is worth its length, for example the
	// views of one browser. Of the results of a run that name one key the newest stays whole, and each older one becomes
	// one line at the next pruning of old results, never before, so that the kept beginning of the prompt stays as it is
	// until then. A result that names a key holds everything that the next request needs of the ones before it: what is
	// only the change since an earlier result names none. Empty: the result replaces nothing. A result that failed
	// replaces nothing either. The key is in the journal, so a run that is taken over knows it; the model never sees it.
	Replaces string
	// Leaving is read from an answer of SandboxBroker.Exec only: the sandbox that ran the call is about to go,
	// because its machine is to be removed, and still works for now. A broker sets it on every answer from that
	// sandbox from then on, so that a copy that takes the run over hears of it too. The engine lets the calls of the
	// step end, stores all files and gives the sandbox back; nothing runs again and no time counts as lost. It is
	// not written to the journal, the model never sees it, and it is ignored in a result of anything else.
	Leaving bool
}

// CloseState is what an owner answers when a key is closed (FG59, RC26).
type CloseState uint8

// The answers to CloseKey.
const (
	// CloseDone means the call was done; the outcome carries its result. See CloseOutcome.Done.
	CloseDone CloseState = 1
	// CloseRefused means the call never ran and the owner now refuses the key for ever. An
	// owner says it only while its memory still covers the key.
	CloseRefused CloseState = 2
	// CloseUnknown means that nobody can say whether the call ran: it went to an outside
	// system that gave no answer, or the key is older than the owner's memory, or the owner
	// cannot tell. The gateway then looks the call up in its activity log, as after
	// ToolKeyExpired: a hit gives the result, without one the answer stays unknown.
	CloseUnknown CloseState = 3
)

// CloseOutcome is the answer to CloseKey: Done{Result} | Refused | Unknown (FG59).
type CloseOutcome struct {
	State  CloseState
	Result ToolResult // set when State is CloseDone
}

// Done reports whether the call was done and its result is known (FG59). An owner that says CloseDone with a result of
// another status has not said what became of the call: that answer is unknown. Whoever reads an answer to CloseKey asks
// here and compares no numbers.
func (o CloseOutcome) Done() bool { return o.State == CloseDone && o.Result.Status.Answered() }
