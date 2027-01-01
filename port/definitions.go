package port

import (
	"context"

	"github.com/veyraco/fingers/dialect"
)

// StableParts is the stable part of a request for one manifest: ordered byte parts
// with hashes, in the order of FG17 (FG18, AD15, AD16).
type StableParts = dialect.StableParts

// ModelRecord is the catalogue record of one (connection, model) pair: family,
// window, compaction threshold, deferred tools, tool cap, cache marks (GR76, S-099).
type ModelRecord = dialect.ModelRecord

// Definitions is the definition reader: agent definitions, text layers and the model
// catalogue, all held in the engine's own memory (AD15 to AD21, RC116, GR76). No
// method leaves the process.
//
// Parts and Model say why they cannot answer with ErrAway or ErrUnreadable, returned by value and possibly wrapped. A run
// does not fail for either one: it parks, and its attempt is not used up. Every other error is an error of the run, as
// that of any port is. An implementation that gives up on its own source after a time limit returns ErrAway.
type Definitions interface {
	// Parts returns the ordered byte parts with hashes, in the order of FG17.
	Parts(ctx context.Context, m ManifestRef) (StableParts, error)
	// Model returns the catalogue record: family, window, compaction threshold,
	// deferred tools, tool cap, cache marks. It is the record as the run with this manifest sees it: what one run reads
	// depends on no other run.
	Model(ctx context.Context, m ManifestRef, c ConnectionRef) (ModelRecord, error)
	// Stopped reports an emergency stop that names the manifest's agent, job
	// definition or provider, and says which (AD21, RC122).
	Stopped(m ManifestRef) (bool, string)
}

// ErrAway says the source of the definitions does not answer (AD15). It may answer again in a while.
//
// The engine asks again for as long as it tries a journal entry (engine.Config.JournalFor). Then the run parks with
// core.ParkServiceDown and a due time, at which the host gives it a place again.
type ErrAway struct {
	Cause error // what was met, when there is something to say
}

// Error implements error.
func (e ErrAway) Error() string { return withCause("definitions: the source does not answer", e.Cause) }

// Unwrap returns the cause.
func (e ErrAway) Unwrap() error { return e.Cause }

// ErrUnreadable says the definition that was asked for cannot be had (AD15): its version or digest does not match, or the
// record is gone. Asking again does not help. An implementation never answers with another text or record instead.
//
// The engine does not ask again and does not go on to another pair of the manifest. The run parks with
// core.ParkDefinitionUnreadable and no due time: a person looks, and the host may let it go on after the source was
// repaired.
type ErrUnreadable struct {
	Cause error // what was met, when there is something to say
}

// Error implements error.
func (e ErrUnreadable) Error() string {
	return withCause("definitions: the definition cannot be read", e.Cause)
}

// Unwrap returns the cause.
func (e ErrUnreadable) Unwrap() error { return e.Cause }

func withCause(text string, cause error) string {
	if cause == nil {
		return text
	}
	return text + ": " + cause.Error()
}
