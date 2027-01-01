package port

import (
	"context"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
)

// ModelStepper is the model path as the engine sees it: one call is one model step
// (FG7, FG60, RC29, RC74, K7). The hops up to the provider are behind it; the engine
// holds no model key. docs/architecture/model-step.md has the contract the other side
// must meet. No hop repeats a step: the engine alone does (FP2).
type ModelStepper interface {
	// Step sends one request and returns the provider's stream. An error is one of
	// the typed errors of this package wherever the cause is known. A cause from a newer
	// release is an ErrBadRequest: the engine repeats a step whose error says nothing else.
	Step(ctx context.Context, req StepRequest) (StepStream, error)
}

// StepRequest is one model step (FG7, FG18, FG19, FP2, W145). The content is already in
// the provider's format; no hop parses it or encodes it again.
type StepRequest struct {
	Handle    []byte              // the job handle of W145, opaque
	Org       core.OrgID          // the organization the step is counted for
	Run       core.RunID          // sticky key for the first hops
	RootOrder core.OrderID        // sticky key for the last hop (RC29)
	Call      core.CallID         // joins the last hop's call record with the engine's trace (FG53)
	Try       uint8               // 0 for the first try of this call
	Conn      ConnectionRef       // connection id and model alias from the manifest's ordered list
	Family    string              // "openai_chat" | "anthropic_messages" | ...
	MaxOutput uint32              // the last hop may lower it (MT19)
	Options   dialect.StepOptions // the other call options; the last hop writes them into the body
	Content   dialect.Content     // the family's sections, already encoded; relays do not touch them (FG18, FG19)
	Deadline  time.Time
	// Pool is the id of the pool the content was built for, empty when the engine knows of none. The hop sends it as
	// Veyra-Pool. It is a claim of this side: the last hop checks it and answers ErrRouteMoved when it does not hold.
	Pool string
	// Redo says that this step makes good what a machine that the host took back lost. The
	// last hop counts it in no budget. Only the engine may set it.
	Redo bool
}

// StepStream is the answer of one model step (FG31, K7, MT8).
type StepStream interface {
	// Read returns the provider's stream bytes, unchanged. The end of the context that Step was given must also end a Read
	// that waits: a limit on silence ends a call in this way (engine.Idle).
	Read(p []byte) (int, error)
	// Usage returns the count of record. It is valid after Read returned io.EOF or an ErrCut.
	Usage() (Usage, bool)
	// Close cancels the call in flight. The last hop still writes its call record.
	Close() error
}

// Usage is the count of one model step by the last hop: the token numbers of record (K7,
// MT8) and the state of the limits that cover the run (GR101).
type Usage struct {
	Input, CachedInput, CacheWrite, Output uint64
	Estimated                              bool          // the provider sent no usage block (NR13)
	Limits                                 LimitSnapshot // used fractions of the limits, and the stop point in force (GR101)
	AICredits                              AICredits     // what the step used of them, where the last hop knows it (FP2)
}

// AICredits is a number of AI credits as a hop of the model path counted it (FP2, K7). The zero value means that nobody
// said how many. It is for reports and for the journal: what stops a run is LimitSnapshot, never one of these numbers.
type AICredits struct {
	Known bool   // false: Milli says nothing. A step that used none has Known and 0
	Milli uint64 // thousandths of an AI credit
}

// LimitSnapshot is the state of the three limits the last hop counts, as of one
// model step (GR101, MT19). The engine reads it to add the 80% notice and to stop at
// the end of the step (FG45); it holds no budget itself.
type LimitSnapshot struct {
	Money   LimitUse
	Tokens  LimitUse
	Credits LimitUse // credits of the installation
}

// LimitUse is the state of one limit (GR101).
type LimitUse struct {
	Set  bool    // a limit of this kind covers the run
	Used float32 // the used fraction of the limit; 1 is 100%
	Stop float32 // where a running job stops: 1.2, or 1 when the task budget says "stop the job and ask"
}

// Reached reports whether the limit is set and the running job must stop.
func (u LimitUse) Reached() bool { return u.Set && u.Used >= u.Stop }

// LimitKind names one of the limits the last hop counts (GR101, MT19).
type LimitKind uint8

// The limits a model step can run into.
const (
	// LimitMoney is a money limit.
	LimitMoney LimitKind = 1
	// LimitTokens is a token limit.
	LimitTokens LimitKind = 2
	// LimitCredits is a credit limit.
	LimitCredits LimitKind = 3
)

// StepError is what the typed errors of a model step have in common (FG46, RC74). Use errors.As to find one.
type StepError interface {
	error
	// AnswerStarted reports whether any byte of the answer had been delivered when
	// the step failed. Before the first byte nothing was said and nothing is counted
	// twice; after it the partial answer is thrown away (FG31).
	AnswerStarted() bool
}

// ErrBusy says the model path has no room now; RetryAfter is when to ask again
// (NR21, RC74).
type ErrBusy struct {
	RetryAfter time.Duration
	Started    bool
}

// Error implements error.
func (e ErrBusy) Error() string { return "model step: busy, retry after " + e.RetryAfter.String() }

// AnswerStarted implements StepError.
func (e ErrBusy) AnswerStarted() bool { return e.Started }

// ErrProviderDown says the provider did not answer or broke the stream (RC74, U81).
type ErrProviderDown struct {
	Started bool
}

// Error implements error.
func (e ErrProviderDown) Error() string { return "model step: provider down" }

// AnswerStarted implements StepError.
func (e ErrProviderDown) AnswerStarted() bool { return e.Started }

// ErrLimitReached says a money, token or credit limit stopped the call (GR101, MT19).
type ErrLimitReached struct {
	Which   LimitKind
	Started bool
}

// Error implements error.
func (e ErrLimitReached) Error() string { return "model step: limit reached" }

// AnswerStarted implements StepError.
func (e ErrLimitReached) AnswerStarted() bool { return e.Started }

// ErrLeaseUnavailable says the last hop could not ask for the limits; when that lasts,
// the run parks (RC113).
type ErrLeaseUnavailable struct {
	Started bool
}

// Error implements error.
func (e ErrLeaseUnavailable) Error() string { return "model step: budget lease unavailable" }

// AnswerStarted implements StepError.
func (e ErrLeaseUnavailable) AnswerStarted() bool { return e.Started }

// ErrConnectionRemoved says the model connection of the run was removed or paused (AD21). It counts like a provider that
// failed: the engine does not ask this model again and goes on with the next pair of the manifest's list at once. After the
// last one the run parks.
type ErrConnectionRemoved struct {
	Started bool
}

// Error implements error.
func (e ErrConnectionRemoved) Error() string { return "model step: connection removed" }

// AnswerStarted implements StepError.
func (e ErrConnectionRemoved) AnswerStarted() bool { return e.Started }

// ErrProviderOff says the provider is switched off in the model catalogue (GR76).
type ErrProviderOff struct {
	Started bool
}

// Error implements error.
func (e ErrProviderOff) Error() string { return "model step: provider switched off" }

// AnswerStarted implements StepError.
func (e ErrProviderOff) AnswerStarted() bool { return e.Started }

// ErrHandleRejected says a hop refused the job handle (W145).
type ErrHandleRejected struct {
	Started bool
}

// Error implements error.
func (e ErrHandleRejected) Error() string { return "model step: job handle rejected" }

// AnswerStarted implements StepError.
func (e ErrHandleRejected) AnswerStarted() bool { return e.Started }

// ErrBadRequest says the provider refused the request itself; asking again with the
// same bytes cannot help (RC74). Detail is the provider's reason and never holds
// prompt text.
type ErrBadRequest struct {
	Detail  string
	Started bool
}

// Error implements error.
func (e ErrBadRequest) Error() string { return "model step: bad request: " + e.Detail }

// AnswerStarted implements StepError.
func (e ErrBadRequest) AnswerStarted() bool { return e.Started }

// ErrCut says a limit stopped the answer after it had begun, such as the provider's time for one request (GR314, GR670).
//
// The engine does not ask again: the same request would be cut again. A cut answer is not a finished one and not a broken
// one either. What arrived counts like an answer that ended with dialect.StopTimeLimit: its text stays, a call that is
// not whole is dropped, no call of it runs, and the model goes on in the next turn. When the step itself returns this
// error there is no answer at all, and the attempt ends.
type ErrCut struct {
	Started bool
}

// Error implements error.
func (e ErrCut) Error() string { return "model step: the answer was cut" }

// AnswerStarted implements StepError.
func (e ErrCut) AnswerStarted() bool { return e.Started }

// ErrCapReached says the account at the provider has used up what it may use (RC74). A limit of this side, which covers the
// run, is ErrLimitReached.
//
// The run parks at once, and the note tells a person that the account is used up. The engine asks neither this model again
// nor the next pair of the manifest's list: work and cost do not move to another connection without a person.
//
// A question for a summary that gets this error parks the run in the same way, at the first one (FG26). One model is an
// exception: a cheaper one that only writes summaries. The run's own model writes the summary then, and the other one is not
// asked again in this run.
type ErrCapReached struct {
	Started bool
	// Plan says that the account is a plan, which fills again by itself. The run of a job then parks with a time at which
	// it looks again; without it, and without ResetsAt, only a person wakes it.
	Plan bool
	// ResetsAt is when the provider says that the account may be used again; zero: it did not say. The engine does not
	// take a time in the past, or a very far one, as it is.
	ResetsAt time.Time
}

// Error implements error.
func (e ErrCapReached) Error() string { return "model step: the account at the provider is used up" }

// AnswerStarted implements StepError.
func (e ErrCapReached) AnswerStarted() bool { return e.Started }

// ErrAuthFailed says the provider does not take the credential of the connection (RC74). A refused job handle is
// ErrHandleRejected.
//
// The run parks at once, and the note tells a person that the credential has to be put right. No other model is asked, and
// a question for a summary has the same rule and the same exception: see ErrCapReached.
type ErrAuthFailed struct {
	Started bool
}

// Error implements error.
func (e ErrAuthFailed) Error() string { return "model step: the provider does not take the credential" }

// AnswerStarted implements StepError.
func (e ErrAuthFailed) AnswerStarted() bool { return e.Started }

// ErrRenewed says that the credential of the connection was renewed, or has to be, and that the step brought no byte of
// an answer (RC74). The engine sends the step once more, at once and on the same model; the repeat is no further step of
// the run. A second ErrRenewed for the same step, and one after a byte of an answer, is ErrAuthFailed.
type ErrRenewed struct {
	Started bool
}

// Error implements error.
func (e ErrRenewed) Error() string { return "model step: the credential of the connection was renewed" }

// AnswerStarted implements StepError.
func (e ErrRenewed) AnswerStarted() bool { return e.Started }

// ErrUnknownModel says the provider has no model of the name that the connection gives (RC74).
//
// The run parks at once, and the note tells a person that the name of the model has to be put right. No other model is
// asked, and a question for a summary has the same rule and the same exception: see ErrCapReached.
type ErrUnknownModel struct {
	Started bool
}

// Error implements error.
func (e ErrUnknownModel) Error() string { return "model step: the provider does not know the model" }

// AnswerStarted implements StepError.
func (e ErrUnknownModel) AnswerStarted() bool { return e.Started }

// ErrTooLong says the conversation does not fit the model. The engine compacts and asks
// once more (FG26).
type ErrTooLong struct {
	Started bool
}

// Error implements error.
func (e ErrTooLong) Error() string { return "model step: the conversation is too long for the model" }

// AnswerStarted implements StepError.
func (e ErrTooLong) AnswerStarted() bool { return e.Started }

// ErrRouteMoved says the run may no longer use the route its model alias names. With a
// pool record the same model goes on, built again for that pool. Without one the
// engine goes on with the next pair of the manifest's list, as it does between two
// turns (WI35, U81).
type ErrRouteMoved struct {
	Started bool
	// Pool is the pool to build for, nil when the hop named none.
	Pool *PoolRecord
}

// PoolRecord is what the engine needs to build a step again for another pool. It
// names no provider, no address, no model name and no price (NR40).
type PoolRecord struct {
	Pool      string // the id of the pool
	Family    string // the request family of that pool
	Switches  dialect.Switches
	Window    uint32 // the context window in tokens
	MaxOutput uint32 // the largest answer in tokens
	ImagesIn  bool   // the model takes images
}

// Error implements error.
func (e ErrRouteMoved) Error() string { return "model step: route moved" }

// AnswerStarted implements StepError.
func (e ErrRouteMoved) AnswerStarted() bool { return e.Started }
