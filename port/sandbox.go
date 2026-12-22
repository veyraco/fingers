package port

import (
	"context"

	"github.com/veyraco/fingers/core"
)

// SandboxBroker gives runs their sandboxes (FG2, FG38 to FG40, S-071, FG51). A sandbox
// is opened only when a run calls a sandbox tool for the first time, belongs to one run
// and is never given to another. docs/architecture/sandbox.md has the rules the other
// side must keep.
type SandboxBroker interface {
	// Bind gives the run a sandbox; restoreFrom names saved files to start from, or
	// is empty.
	Bind(ctx context.Context, rc RunContext, restoreFrom string) (SandboxRef, error)
	// Exec runs one sandbox tool. The same key returns the same command's result,
	// also when the engine copy changed while the command ran.
	Exec(ctx context.Context, sb SandboxRef, key core.ToolKey, p ToolPlan) (ToolResult, error)
	// Save stores the changed files, or all files when all is set, and returns the
	// checkpoint reference (FG39).
	Save(ctx context.Context, sb SandboxRef, all bool) (checkpoint string, err error)
	// SetFlags gives the broker a copy of the run's "private data was read" flag
	// and host list (FG51).
	SetFlags(ctx context.Context, sb SandboxRef, private bool, hosts []string) error
	// Release gives the sandbox back and returns the seconds it was open.
	Release(ctx context.Context, sb SandboxRef) (sandboxSeconds int32, err error)
}

// SandboxRef names the sandbox bound to one run (FG38, U15). What lets traffic reach the
// sandbox is kept on the other side.
type SandboxRef struct {
	Org      core.OrgID
	Run      core.RunID
	ID       string // the broker's id of the sandbox
	Restored bool   // the sandbox started from saved files
}
