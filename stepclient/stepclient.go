// Package stepclient is the engine's end of the step wire (FP2, RC74): it turns what dialect/stepwire read into the
// values of port. Every implementation of port.ModelStepper that speaks the step wire uses it, so a code means the same
// to the engine whoever carries the bytes.
//
// It has no state and sends nothing. The HTTP call belongs to the platform that runs the engine.
package stepclient

import (
	"fmt"

	"github.com/veyraco/fingers/dialect/stepwire"
	"github.com/veyraco/fingers/port"
)

// maxCode is how much of a code that nobody here knows stands in an error. It comes from the network.
const maxCode = 64

// Error returns the error of port for a failed step: always one that says whether the answer had begun (port.StepError).
//
// A code that this release does not know, and a limit that it does not know, become a port.ErrBadRequest. The engine sends
// a step again whose error says nothing else, and such a step failed for good (stepwire.Error.MayRepeat).
func Error(e *stepwire.Error) error {
	started := e.AnswerStarted
	switch e.Code {
	case stepwire.CodeBusy:
		return port.ErrBusy{RetryAfter: e.RetryAfter, Started: started}
	case stepwire.CodeProviderDown:
		return port.ErrProviderDown{Started: started}
	case stepwire.CodeLimitReached:
		if which := limitKind(e.Limit); which != 0 {
			return port.ErrLimitReached{Which: which, Started: started}
		}
	case stepwire.CodeLeaseUnavailable:
		return port.ErrLeaseUnavailable{Started: started}
	case stepwire.CodeConnectionRemoved:
		return port.ErrConnectionRemoved{Started: started}
	case stepwire.CodeProviderOff:
		return port.ErrProviderOff{Started: started}
	case stepwire.CodeHandleRejected:
		return port.ErrHandleRejected{Started: started}
	case stepwire.CodeBadRequest:
		return port.ErrBadRequest{Detail: e.Detail, Started: started}
	case stepwire.CodeTooLong:
		return port.ErrTooLong{Started: started}
	case stepwire.CodeRouteMoved:
		return port.ErrRouteMoved{Started: started, Pool: poolRecord(e.Pool)}
	case stepwire.CodeCut:
		return port.ErrCut{Started: started}
	case stepwire.CodeCapReached:
		return port.ErrCapReached{Started: started}
	case stepwire.CodeAuthFailed:
		return port.ErrAuthFailed{Started: started}
	case stepwire.CodeUnknownModel:
		return port.ErrUnknownModel{Started: started}
	// By its words: the release of dialect that this module requires has no name for it yet.
	case "renewed":
		return port.ErrRenewed{Started: started}
	}
	detail := fmt.Sprintf("this release does not know the code %q", e.Code[:min(len(e.Code), maxCode)])
	if e.Code == stepwire.CodeLimitReached {
		detail = fmt.Sprintf("%s: this release does not know the limit %q", e.Code, e.Limit[:min(len(e.Limit), maxCode)])
	}
	if e.Detail != "" {
		detail += ": " + e.Detail
	}
	return port.ErrBadRequest{Detail: detail, Started: started}
}

// limitKind returns the kind of a limit by its name on the wire, 0 for one that is not known.
func limitKind(name string) port.LimitKind {
	switch name {
	case stepwire.LimitMoney:
		return port.LimitMoney
	case stepwire.LimitTokens:
		return port.LimitTokens
	case stepwire.LimitCredits:
		return port.LimitCredits
	}
	return 0
}

// Usage returns the count of record for the trailer of a step (K7, GR101). AI credits that the hop did not know stay
// unknown; they never become 0.
func Usage(u stepwire.Usage) port.Usage {
	out := port.Usage{
		Input: u.Input, CachedInput: u.CachedInput, CacheWrite: u.CacheWrite, Output: u.Output, Estimated: u.Estimated,
		Limits: port.LimitSnapshot{Money: limitUse(u.Limits.Money), Tokens: limitUse(u.Limits.Tokens), Credits: limitUse(u.Limits.Credits)},
	}
	if u.AICreditsMilli != nil {
		out.AICredits = port.AICredits{Known: true, Milli: *u.AICreditsMilli}
	}
	return out
}

func limitUse(l *stepwire.Limit) port.LimitUse {
	if l == nil {
		return port.LimitUse{}
	}
	return port.LimitUse{Set: true, Used: l.Used, Stop: l.Stop}
}
