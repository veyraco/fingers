package port

import (
	"context"
	"errors"
	"time"

	"github.com/veyraco/fingers/core"
)

// ErrSandboxGone is returned by every method that names a sandbox which no longer exists: it was given back, closed by the
// broker or lost (FG39). Only a repeated Release gets its first answer again. A sandbox of another run is not gone; asking for
// it is another error.
var ErrSandboxGone = errors.New("port: the sandbox is gone")

// ErrNoCapacity says that the broker has no room for a sandbox now (FG38). SandboxBroker.Bind returns it by value,
// possibly wrapped, and only when it opened nothing. The broker gives one answer for one call and keeps no wait of its own:
// the engine asks again by itself, after RetryAfter, until 5 minutes have passed since the first refusal, and then parks the
// run as it does for a service that is away. The time of that wait does not count against the run.
type ErrNoCapacity struct {
	RetryAfter time.Duration // when to ask again; zero: not said
}

// Error implements error.
func (e ErrNoCapacity) Error() string {
	return "port: no room for a sandbox, retry after " + e.RetryAfter.String()
}

// SandboxBroker gives runs their sandboxes (FG2, FG38 to FG40, S-071, FG51). A sandbox
// is opened only when a run calls a sandbox tool for the first time, belongs to one run
// and is never given to another. docs/architecture/sandbox.md has the rules the other
// side must keep.
type SandboxBroker interface {
	// Bind gives the run a sandbox; restoreFrom names saved files to start from, or
	// is empty. Without room for a sandbox it returns ErrNoCapacity. mayStartAgain says that everything the run does in the sandbox since its last
	// save can be done a second time without an effect outside, so the broker may put the sandbox
	// on a machine that the host may take back (SandboxRef.Spare). Only a SpareSandboxBroker is
	// called with it set, and a broker may always ignore it.
	Bind(ctx context.Context, rc RunContext, restoreFrom string, mayStartAgain bool) (SandboxRef, error)
	// Find returns what the broker holds for the run of rc. It opens nothing and changes nothing. It answers for the
	// organization and the run of rc only.
	Find(ctx context.Context, rc RunContext) (SandboxState, error)
	// Exec runs one sandbox tool. The same key returns the same command's result,
	// also when the engine copy changed while the command ran. Another command under a key that was used gets the
	// status ToolDigestMismatch and does not run; a broker makes this answer from the fault of tools/PROTOCOL.md.
	//
	// ToolResult.Details of the tools read, bash, edit, write, grep, find and ls is the object details of
	// toolhost.v1. When the tool host kept the whole output in a file, the object also has the field "full" with the
	// path of that file in the sandbox. While the sandbox is open, its host may limit what these files hold together;
	// the oldest files of finished calls then go first. Save with all set stores only the newest of them, up to a size
	// that the broker sets, may shorten a large one and then says so in the file, and does not fail because of them.
	// So the path is good in the next sandbox only for an output that was stored, and read says when the file is gone.
	//
	// The context says why it ended (context.Cause), and that decides what an adapter may do with the command under the key:
	//
	//   - ErrStopped: a person stopped the run. The adapter may cancel the command.
	//   - ErrLost: this copy lost the run. The adapter must not cancel: the next holder asks with the same key and gets the
	//     result of this command.
	//   - anything else, for example the time limit of the one call: it says nothing about the run, and the command is not
	//     cancelled for it.
	//
	// This holds for a broker that another copy of the engine can ask under the same key. A broker on one machine that
	// no other copy can reach (package local) may end the command whenever the context ends.
	//
	// The cause is the one that came first. A context that ended for a loss never says ErrStopped. A stop that reached this
	// copy before the loss stays a stop: it is stored, and the next holder ends the run as stopped.
	//
	// A sandbox that is about to go says so with ToolResult.Leaving. It has to go on working, and to take Save and
	// Release, for as long as the step that runs in it takes. Once the run has given it back, Bind gives another one.
	// A broker gives no run a sandbox that is leaving and that the run does not have already.
	Exec(ctx context.Context, sb SandboxRef, key core.ToolKey, p ToolPlan) (ToolResult, error)
	// Save stores the changed files, or all files when all is set, and returns the
	// checkpoint reference (FG39). It answers without an error only when the files are stored:
	// a broker or its adapter that has only taken them in returns an error. The engine lets a
	// run act outside only after such an answer.
	//
	// position says up to which call the files hold what the run's sandbox calls did: the turn of the newest call that
	// changes files and has ended, times 65536, plus its number; 0 when there is none. It never goes back. A broker keeps
	// it with the checkpoint and returns it as SandboxState.Position, and does not read into it. It is below 1<<48.
	Save(ctx context.Context, sb SandboxRef, all bool, position uint64) (checkpoint string, err error)
	// SetFlags gives the broker a copy of the run's "private data was read" flag
	// and host list (FG51).
	SetFlags(ctx context.Context, sb SandboxRef, private bool, hosts []string) error
	// Release gives the sandbox back and returns the seconds it was open.
	Release(ctx context.Context, sb SandboxRef) (sandboxSeconds int32, err error)
}

// SpareSandboxBroker is a SandboxBroker that may put sandboxes on machines that the host may take back (FG38). The engine
// calls Bind with mayStartAgain set only on a broker that is one and says so. A broker that is none, also one that wraps one
// and does not pass the method on, is only asked for machines that stay.
type SpareSandboxBroker interface {
	SandboxBroker
	// MayGiveSpare reports whether an answer of this broker can ever have SandboxRef.Spare. It asks nobody.
	MayGiveSpare() bool
}

// SandboxState is what a broker holds for one run (FG39). The model of a run is told that its sandbox was replaced exactly
// when Last names one and it is not open.
type SandboxState struct {
	Last       SandboxRef // the newest sandbox of the run; an empty ID means that it never had one
	Open       bool       // Last still runs, with its files
	Checkpoint string     // the newest saved files of the run; empty = none
	Position   uint64     // what Save was given for Checkpoint; 0 without one
	// Cause says why Last does not run any more. It means nothing while Open is true. An adapter that cannot tell
	// leaves SandboxCauseUnknown, and then nothing is run again.
	Cause SandboxCause
}

// SandboxCause is why a sandbox no longer runs (FG39). Only the commands of a sandbox whose machine was taken away are
// run again, and only their time is not counted.
type SandboxCause uint8

// The causes.
const (
	SandboxCauseUnknown      SandboxCause = iota // not known
	SandboxCauseMachineTaken                     // the host took the machine back, or moved its work
	SandboxCauseOutOfMemory                      // the sandbox used more memory than it may
	SandboxCauseCrashed                          // the sandbox crashed
	SandboxCauseClosed                           // closed by us: given back, or closed by the broker's own rules
)

// SandboxRef names the sandbox bound to one run (FG38, U15). What lets traffic reach the
// sandbox is kept on the other side.
type SandboxRef struct {
	Org      core.OrgID
	Run      core.RunID
	ID       string // the broker's id of the sandbox
	Restored bool   // the sandbox started from saved files
	// Spare says that the sandbox stands on a machine that the host may take back. Before an
	// act outside, and while a person is waited for, the engine saves and gives it back.
	Spare bool
}
