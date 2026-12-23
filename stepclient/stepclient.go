// Package stepclient is the engine's end of the step wire (FP2, RC74): it turns what dialect/stepwire read into the
// values of port. Every implementation of port.ModelStepper that speaks the step wire uses it, so a code means the same
// to the engine whoever carries the bytes.
//
// It has no state and sends nothing. The HTTP call belongs to the platform that runs the engine.
package stepclient

import (
	"github.com/veyraco/fingers/dialect/stepwire"
	"github.com/veyraco/fingers/port"
)

// Error returns the error of port for a failed step.
func Error(e *stepwire.Error) error {
	started := e.AnswerStarted
	switch e.Code {
	case stepwire.CodeBusy:
		return port.ErrBusy{RetryAfter: e.RetryAfter, Started: started}
	case stepwire.CodeProviderDown:
		return port.ErrProviderDown{Started: started}
	}
	return e
}

// Usage returns the count of port for the trailer of a step.
func Usage(u stepwire.Usage) port.Usage {
	return port.Usage{Input: u.Input, CachedInput: u.CachedInput, CacheWrite: u.CacheWrite, Output: u.Output}
}
