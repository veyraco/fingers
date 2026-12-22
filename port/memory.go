package port

import "context"

// MemoryCore reads the memory core of a run: the facts the agent starts with (FG25,
// RC16, RC73). It is read once, with a time limit; when memory is late the job goes
// on without the core and the model is told.
type MemoryCore interface {
	// Read returns the memory core as text for the prompt.
	Read(ctx context.Context, rc RunContext) (core []byte, err error)
}
