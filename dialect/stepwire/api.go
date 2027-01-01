// Package stepwire is the wire form of one model step between the engine and the hops
// in front of the provider (FP2; FG7, FG53, FG60). A step is an HTTP/2 request:
//
//	POST /model/v1/step
//	Veyra-...            what the step is, as headers (Request)
//	body                 the content sections, one after another; Veyra-Sections names
//	                     them and gives their lengths in bytes
//
// The answer is status 200 with the provider's stream, unchanged, and the trailer
// Veyra-Usage. An error before the first byte of the answer is an HTTP status with the
// header Veyra-Error; an error after it is the trailer Veyra-Error.
//
// Only the engine repeats a step. A hop never does: it returns the error at once.
//
// Both sides compile against this package, so there is one definition of every name.
// The exported names are a contract and change only through a proposal in docs/notes/.
package stepwire

import (
	"errors"
	"net/http"
	"time"

	"github.com/veyraco/fingers/dialect"
)

// Method and Path address a model step.
const (
	Method = http.MethodPost
	Path   = "/model/v1/step"
)

// The names of the headers and trailers.
const (
	HeaderJobHandle  = "Veyra-Job-Handle" // proof of the run's rights, opaque to the engine
	HeaderRun        = "Veyra-Run"        // the run id, the sticky key of the first hops (FG60)
	HeaderRootOrder  = "Veyra-Root-Order" // the root order id, the sticky key of the last hop (RC29)
	HeaderCall       = "Veyra-Call"       // the id of the model call
	HeaderTry        = "Veyra-Try"        // 0 for the first try of a call; call and try name one record
	HeaderConnection = "Veyra-Connection" // the model connection
	HeaderModel      = "Veyra-Model"      // the model alias within the connection; it may name a route
	HeaderFamily     = "Veyra-Family"     // the request family of the sections
	HeaderClass      = "Veyra-Class"      // the class of the call: a claim that the last hop checks
	HeaderMaxOutput  = "Veyra-Max-Output" // the largest answer in tokens; a hop may lower it (MT19)
	HeaderOptions    = "Veyra-Options"    // the other call options, as JSON (dialect.StepOptions)
	HeaderSections   = "Veyra-Sections"   // names and byte lengths of the sections, in order
	// HeaderPool is the id of the pool for which the body was built. It is a claim from the sandbox side that
	// the last hop checks. It is there only when the caller knows a pool.
	HeaderPool = "Veyra-Pool"
	// HeaderRedo is there, with the value 1, only when the step makes good what a machine that the host took back lost.
	// The last hop takes it from the engine only, never from a sandbox.
	HeaderRedo = "Veyra-Redo"
	// HeaderOutputSchema is the form of the answer (dialect.StepOptions.OutputSchema): base64url without padding of the
	// JSON without spaces between its parts. It is there only when the step asks for a form.
	HeaderOutputSchema = "Veyra-Output-Schema"

	TrailerUsage = "Veyra-Usage" // the token counts of record and the state of the limits
	ErrorField   = "Veyra-Error" // header before the first byte of the answer, trailer after it
)

// ClassRun is the class of every call of a run, whatever the run's priority (RC88, NR19).
const ClassRun = "run"

// ErrBadStep is wrapped by every error about a header, a trailer or a body that does not
// have the form of this package.
var ErrBadStep = errors.New("stepwire: not a model step")

// Request is what the headers of a model step say (FP2, FG53, W145).
type Request struct {
	JobHandle  []byte
	Run        [16]byte
	RootOrder  [16]byte
	Call       [16]byte
	Try        uint8
	Connection [16]byte
	Model      string
	Family     string
	Class      string
	MaxOutput  uint32
	Options    dialect.StepOptions
	Sections   []SectionLength
	// Pool is the pool for which the sections were built, empty when the caller knows none (Veyra-Pool).
	Pool string
	// Redo says that the step makes good what a machine that the host took back lost (Veyra-Redo).
	Redo bool
}

// SectionLength is the name of one content section and its length in bytes (FP2).
type SectionLength struct {
	Name  string
	Bytes int64
}

// Usage is the count of record of one model step (K7, MT8) and the state of the limits
// that cover the run (GR101).
type Usage struct {
	Input       uint64 `json:"input"`
	CachedInput uint64 `json:"cached_input"`
	CacheWrite  uint64 `json:"cache_write"`
	Output      uint64 `json:"output"`
	// Estimated says that the provider sent no counts (NR13).
	Estimated bool   `json:"estimated,omitempty"`
	Limits    Limits `json:"limits"`
	// AICreditsMilli is the AI credits that this step used so far, in thousandths. Nil means that the hop does not
	// know them; 0 means that the step used none.
	AICreditsMilli *uint64 `json:"ai_credits_milli,omitempty"`
}

// Limits is the state of the limits as of one model step (GR101). A limit that does not
// cover the run is nil.
type Limits struct {
	Money   *Limit `json:"money,omitempty"`
	Tokens  *Limit `json:"tokens,omitempty"`
	Credits *Limit `json:"credits,omitempty"`
}

// Limit is the state of one limit (GR101): fractions, where 1 is the whole limit.
type Limit struct {
	Used float32 `json:"used"`
	Stop float32 `json:"stop"` // where a running job stops
}

// Code names the reason a model step failed (RC74; FG46).
type Code string

// The codes. A code never changes its meaning.
const (
	// CodeBusy means there is no room now; RetryAfter says when to ask again (NR21).
	CodeBusy Code = "busy"
	// CodeProviderDown means the provider did not answer or broke the stream (U81).
	CodeProviderDown Code = "provider_down"
	// CodeLimitReached means a limit stopped the call; Limit names it (GR101).
	CodeLimitReached Code = "limit_reached"
	// CodeLeaseUnavailable means the limits could not be asked (RC113).
	CodeLeaseUnavailable Code = "lease_unavailable"
	// CodeConnectionRemoved means the connection no longer exists (AD21).
	CodeConnectionRemoved Code = "connection_removed"
	// CodeProviderOff means the provider is switched off in the catalogue (GR76).
	CodeProviderOff Code = "provider_off"
	// CodeHandleRejected means the job handle was refused (W145).
	CodeHandleRejected Code = "handle_rejected"
	// CodeBadRequest means the provider refused the request itself.
	CodeBadRequest Code = "bad_request"
	// CodeTooLong means the conversation does not fit the model (FG26).
	CodeTooLong Code = "too_long"
	// CodeRouteMoved means the run may no longer use this route. With a pool record (Error.Pool): the same model, built
	// again for that pool. Without: the next model of the list, as between two turns (WI35).
	CodeRouteMoved Code = "route_moved"
	// CodeCut means a limit stopped the answer after it had begun, such as the provider's time for one request. It is an
	// end like dialect.StopTimeLimit and no broken stream: the text that arrived counts, a tool call that is not whole
	// does not, and the same request would be cut again. AnswerStarted is true (GR314).
	CodeCut Code = "cut"
	// CodeCapReached means the account at the provider has used up what it may use. A limit of this side, which covers
	// the run, is CodeLimitReached.
	CodeCapReached Code = "cap_reached"
	// CodeAuthFailed means the provider does not take the credential of the connection. The proof of the run's rights is
	// another matter: CodeHandleRejected.
	CodeAuthFailed Code = "auth_failed"
	// CodeUnknownModel means the provider has no model of the name that the connection gives.
	CodeUnknownModel Code = "unknown_model"
	// CodeRenewed means the credential of the connection was renewed, or has to be, and the step brought no byte of an
	// answer: send it once more. The caller that gets it a second time for one step takes it as CodeAuthFailed.
	CodeRenewed Code = "renewed"
)

// The names of the limits in Error.Limit (GR101).
const (
	LimitMoney   = "money"
	LimitTokens  = "tokens"
	LimitCredits = "credits"
)

// Error is a failed model step (RC74, FG31).
type Error struct {
	Code Code
	// AnswerStarted says whether a byte of the answer had been delivered. The engine
	// withdraws such an answer before it asks the step again.
	AnswerStarted bool
	// RetryAfter is when to ask again, for CodeBusy; whole milliseconds.
	RetryAfter time.Duration
	// Limit is the limit that was reached, for CodeLimitReached.
	Limit string
	// Detail is for logs: printable ASCII, at most MaxDetailBytes. It holds no text of
	// the conversation and names no provider.
	Detail string
	// Plan says that the used up account of CodeCapReached is a plan, which fills again by itself. Only with that code.
	Plan bool
	// ResetsAt is when the provider says that the account of CodeCapReached may be used again, whole milliseconds; zero
	// means that it did not say. A hop never invents one. Only with that code.
	ResetsAt time.Time
	// Pool is the pool to build for, only with CodeRouteMoved; nil means that there is none. It travels only
	// while the whole field Veyra-Error stays within MaxPoolErrorBytes.
	Pool *PoolRecord
}

// PoolRecord is what a caller needs to build a step again for another pool. It names no provider, no address,
// no model name and no price (NR40), and nothing may be added that does.
type PoolRecord struct {
	Pool      string // the id of the pool: the next Veyra-Pool
	Family    string // the request family of that pool
	Switches  dialect.Switches
	Window    uint32 // the context window in tokens
	MaxOutput uint32 // the largest answer in tokens
	ImagesIn  bool   // the model takes images
}

// MaxPoolErrorBytes is the longest value of Veyra-Error that carries a pool record.
const MaxPoolErrorBytes = 2048

// MaxDetailBytes is the longest Detail that travels; the rest is cut.
const MaxDetailBytes = 256

// Error implements error.
func (e *Error) Error() string {
	if e.Detail == "" {
		return "model step: " + string(e.Code)
	}
	return "model step: " + string(e.Code) + ": " + e.Detail
}

// MayRepeat reports whether the same request may be sent again after a wait (RC74, GR309): nothing of the answer arrived,
// and the reason passes with time. A code that this release does not know gives false, because a request that is sent
// again without need is paid twice.
//
// False does not always mean that the run is over: after CodeRenewed the caller sends the step once more, and never a
// second time, after CodeTooLong the caller asks with a shorter conversation, and
// after CodeRouteMoved with the body built for the pool of the record, or else with the next model of its list.
func (e *Error) MayRepeat() bool {
	if e.AnswerStarted {
		return false
	}
	switch e.Code {
	case CodeBusy, CodeProviderDown, CodeLeaseUnavailable:
		return true
	}
	return false
}

// Status returns the HTTP status that goes with the code before the first byte of an
// answer. The code decides, not the status: several codes share one.
func (e *Error) Status() int {
	switch e.Code {
	case CodeBusy:
		return http.StatusTooManyRequests
	case CodeProviderDown:
		return http.StatusBadGateway
	case CodeLeaseUnavailable:
		return http.StatusServiceUnavailable
	case CodeConnectionRemoved:
		return http.StatusGone
	case CodeLimitReached, CodeProviderOff:
		return http.StatusForbidden
	case CodeHandleRejected:
		return http.StatusUnauthorized
	case CodeBadRequest:
		return http.StatusBadRequest
	case CodeTooLong:
		return http.StatusRequestEntityTooLarge
	case CodeRouteMoved:
		return http.StatusConflict
	case CodeCut:
		return http.StatusUnprocessableEntity
	case CodeCapReached:
		return http.StatusPaymentRequired
	case CodeAuthFailed:
		return http.StatusFailedDependency
	case CodeUnknownModel:
		return http.StatusNotFound
	case CodeRenewed:
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}
