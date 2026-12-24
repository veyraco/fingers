package local

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// ErrNoSandbox means that a call names a sandbox that never was the one of its run. One that was given back is
// port.ErrSandboxGone.
var ErrNoSandbox = errors.New("local: this is not the sandbox of the run")

// sandboxID is the id of the one sandbox there is.
const sandboxID = "local"

// broker gives one run the folder of a tool host as its sandbox.
type broker struct {
	runner runner

	mu      sync.Mutex
	run     port.SandboxRef // the run the folder belongs to; it never changes to another
	open    bool
	opened  time.Time
	seconds int32 // of the last release, which a repeat gets again
}

// NewSandboxBroker returns a broker whose only sandbox is the folder of th (FG38), for a program that tries
// the sandbox path of the engine on one machine. A call goes the same way as through NewToolGateway and
// its keys are honoured alike, but the two do not know each other's keys: a run uses one of them.
//
// It isolates nothing. A command reaches what the user of this machine reaches, also the network, so the
// flags of the run have nobody to stop it. The files are the user's own and stay where they are:
// Save has nothing to store and returns no checkpoint, and Bind refuses to restore one.
func NewSandboxBroker(th *ToolHost) port.SandboxBroker { return &broker{runner: newRunner(th)} }

// Bind implements port.SandboxBroker. Binding the same run again gives the same sandbox.
func (b *broker) Bind(ctx context.Context, rc port.RunContext, restoreFrom string) (port.SandboxRef, error) {
	if err := ctx.Err(); err != nil {
		return port.SandboxRef{}, err
	}
	if restoreFrom != "" {
		return port.SandboxRef{}, errors.New("local: there are no saved files to start from")
	}
	if rc.Run.IsZero() {
		return port.SandboxRef{}, fmt.Errorf("%w: the run has no id", ErrNoSandbox)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	ref := port.SandboxRef{Org: rc.Org, Run: rc.Run, ID: sandboxID}
	if b.run != (port.SandboxRef{}) && b.run != ref {
		return port.SandboxRef{}, fmt.Errorf("%w: it belongs to another run", ErrNoSandbox)
	}
	if !b.open {
		b.run, b.open, b.opened = ref, true, time.Now()
	}
	return ref, nil
}

// Find implements port.SandboxBroker. No files are ever saved here, so it names none.
func (b *broker) Find(ctx context.Context, rc port.RunContext) (port.SandboxState, error) {
	if err := ctx.Err(); err != nil {
		return port.SandboxState{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if rc.Run.IsZero() || b.run.Org != rc.Org || b.run.Run != rc.Run {
		return port.SandboxState{}, nil
	}
	return port.SandboxState{Last: b.run, Open: b.open}, nil
}

// check refuses a sandbox that is not the open one.
func (b *broker) check(ctx context.Context, sb port.SandboxRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case sb == (port.SandboxRef{}) || sb != b.run:
		return ErrNoSandbox
	case !b.open:
		return port.ErrSandboxGone
	}
	return nil
}

// Exec implements port.SandboxBroker.
func (b *broker) Exec(ctx context.Context, sb port.SandboxRef, key core.ToolKey, p port.ToolPlan) (port.ToolResult, error) {
	if err := b.check(ctx, sb); err != nil {
		return port.ToolResult{}, err
	}
	if err := checkKey(sb.Org, sb.Run, key); err != nil {
		return port.ToolResult{}, err
	}
	return b.runner.run(ctx, key, p)
}

// Save implements port.SandboxBroker. The files are on the disk of the user already.
func (b *broker) Save(ctx context.Context, sb port.SandboxRef, _ bool) (string, error) {
	return "", b.check(ctx, sb)
}

// SetFlags implements port.SandboxBroker. Nothing here acts on the flags.
func (b *broker) SetFlags(ctx context.Context, sb port.SandboxRef, _ bool, _ []string) error {
	return b.check(ctx, sb)
}

// Release implements port.SandboxBroker. The host goes on; whoever started it ends it. The same run can
// bind the folder again. A repeat gets the seconds of the first answer, so that a lost answer costs nothing.
func (b *broker) Release(ctx context.Context, sb port.SandboxRef) (int32, error) {
	// Only a release closes the folder, so a sandbox of the run that is gone is one that was given back.
	if err := b.check(ctx, sb); err != nil && !errors.Is(err, port.ErrSandboxGone) {
		return 0, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.open {
		return 0, port.ErrSandboxGone // PROOF
	}
	if b.open {
		b.open = false
		b.seconds = int32(min(time.Since(b.opened)/time.Second, math.MaxInt32))
	}
	return b.seconds, nil
}
