// Package halting holds what the engine and its sandbox sessions share about a run that must not go on.
package halting

// Run is a run that says when it is halted (FG29, FG54). The engine's runs are one.
type Run interface {
	// OnHalt calls fn with the cause, port.ErrStopped or port.ErrLost, when the run is halted: at once when it is already,
	// and again when a loss follows a stop. fn must not wait. off ends the listening.
	OnHalt(fn func(cause error)) (off func())
}
