// Package lifecycle ends, parks and resumes the runs of the engine (FG12 to FG16, FG34, FG49, FG50). It is the hook
// engine.Lifecycle.
//
// The files:
//
//	lifecycle.go    what the package works with; parking and resuming
//	finish.go       the proof step: done, not done yet, or the proof comes later
//	fail.go         the end of an attempt that is not done, and the decision about another attempt
//	close.go        the close entry and the end of the run; the state write that a dead copy left out
//	pack.go         the record of a closed run, which is written after the run gave its place back
//	write.go        how long a call to a store or to a port is tried again
//
// Invariants:
//
//   - The journal entry comes before the state row, when a run parks and when it closes. A copy that dies in between
//     leaves an entry that says what the row must become, and the row is written again from it (Settle). Both writes
//     change nothing the second time.
//   - A run has at most one close entry, and that entry is final: whatever is asked of the run afterwards, only the state
//     write of that entry is made again (RC70).
//   - An order is done only with the id of an evidence that named code returned (FG12, FG13). What the model says about its
//     work is never looked at.
//   - The end of a run, the state of its order and the evidence are one write (FG15).
//   - Before the entry of a park or of an end is written, the files of the run are saved and its sandbox is given back
//     (FG39). So the entry and the row name the newest saved files, and the seconds of the sandbox are noted while the run
//     still has its place. What fails there keeps no run from ending.
//   - Nothing that can wait holds the place: the record is packed after the end of the run.
package lifecycle

import (
	"context"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// DoneRules gives the definition of done of an order: the name of the check in code and its parameters (FG10, FG12). The
// order fixed them when it was placed, so the answer for one order never changes.
type DoneRules interface {
	// Rule returns the rule of the order of a run. Its Kind is not used: the order row says which proof is needed.
	Rule(ctx context.Context, rc port.RunContext) (port.DoneRule, error)
}

// Failures remembers why the attempts of an order failed (FG16, W63).
type Failures interface {
	// Seen records the fingerprint of the error that ended this run, and reports whether an earlier attempt of the same
	// order ended with the same one. The same question about the same run gets the same answer.
	Seen(ctx context.Context, rc port.RunContext, fingerprint string) (bool, error)
}

// Approvals gives the answers that people gave while a run was parked (U18, S-101).
type Approvals interface {
	// Approved returns the digests of the calls that a person said yes to since the run parked last. One digest is one yes
	// for one call. That includes a yes that was given while the run waited with its place (Engine.Approve), and for a run
	// that never parked every yes since it began. It returns the same ones when it is asked again before the run parks once
	// more: the copy that asked first may have died.
	Approved(ctx context.Context, rc port.RunContext) ([]core.Digest, error)
}

// Sandbox is what the life cycle needs of the sandbox of a run (FG39). The sessions of engine/sandbox have it.
type Sandbox interface {
	// Release saves the files of the run and gives its sandbox back. It takes a bounded time. A second call for the same end
	// does nothing.
	Release(ctx context.Context, r engine.Run) error
	// Checkpoint returns the name of the newest saved files of the run, empty when it has none.
	Checkpoint(r engine.Run) string
}

// Deps is what a life cycle works with (FG15). All fields are needed, except the three whose comment says otherwise.
type Deps struct {
	RT      core.Runtime
	Lease   engine.LeaseView
	State   runstate.Store
	Journal journal.Store
	Sealer  journal.Sealer
	Objects port.Objects
	Proof   port.ProofChecker
	Rules   DoneRules
	// Sandbox may be nil. Then no run here has a sandbox, and the names of saved files stay as they are.
	Sandbox Sandbox
	// Failures may be nil. Then only the first attempt of an order is followed by another one: nobody can say whether a
	// later one failed for the same reason as the one before it.
	Failures Failures
	// Approvals may be nil. Then a run that waited for a person asks again when it goes on.
	Approvals Approvals
}

// Lifecycle is the life cycle of the runs of one engine copy (FG12 to FG16, FG50). It keeps nothing about a run that
// works or waits; it only knows which closed runs still have to be packed. It is safe for any number of runs.
type Lifecycle struct {
	d Deps

	mu      sync.Mutex // never held while something waits
	waiting []closedRun
	stats   Stats
}

var _ engine.Lifecycle = (*Lifecycle)(nil)

// New returns a life cycle for engine.Hooks.
func New(d Deps) *Lifecycle { return &Lifecycle{d: d} }

// Park implements engine.Lifecycle: the sandbox is given back, then comes the park entry, then the row, the order and the end
// of the held time in one write. Entry and row name the saved files. With core.ParkJournalUnavailable there is no entry, and
// the row alone names them.
//
// An error that wraps runstate.ErrState means that the order was closed in the meantime. Nobody would wake the run any
// more, so the engine ends it.
func (l *Lifecycle) Park(ctx context.Context, r engine.Run, why core.ParkReason, due time.Time, note string) error {
	rc, saved := r.Context(), l.leave(ctx, r).CheckpointRef
	in := runstate.ParkInput{Org: rc.Org, Run: rc.Run, Order: rc.Order, Reason: why, DueAt: due, CheckpointRef: saved}
	if why != core.ParkJournalUnavailable {
		entry := &journalv1.Park{Reason: uint32(why), CheckpointRef: saved, Note: note}
		if !due.IsZero() {
			entry.DueAt = timestamppb.New(due)
		}
		at, err := appendEntry(r, journal.KindPark, entry)
		if err != nil {
			return err
		}
		in.LastEpoch, in.LastNumber = at.Epoch, at.Number
	}
	return l.writePark(ctx, r.Fence(), in)
}

// leave gives the sandbox of the run back, because the run parks or ends here, and returns its row with the name of the saved
// files. The session counts what went wrong: a lost run finds out at its next write, and nothing else keeps it from ending.
func (l *Lifecycle) leave(ctx context.Context, r engine.Run) runstate.RunRow {
	if l.d.Sandbox != nil {
		_ = l.d.Sandbox.Release(ctx, r)
	}
	return l.row(r)
}

// row returns the row of the run with the name of its newest saved files. The row that the run has is the one that was read
// when it came here.
func (l *Lifecycle) row(r engine.Run) runstate.RunRow {
	row := r.Row()
	if l.d.Sandbox != nil {
		row.CheckpointRef = l.d.Sandbox.Checkpoint(r)
	}
	return row
}

func (l *Lifecycle) writePark(ctx context.Context, f core.Fence, in runstate.ParkInput) error {
	in.OrderState = core.OrderParked
	if !in.DueAt.IsZero() {
		in.DueKind = dueWhileParked(in.Reason)
	}
	return l.write(ctx, f, func(ctx context.Context) error { return l.d.State.Park(ctx, f, in) })
}

// dueWhileParked says what happens at the due time of a parked run (FG50, S-044). For every other reason the time only
// means that somebody looks at the run again.
func dueWhileParked(why core.ParkReason) core.DueKind {
	switch why {
	case core.ParkApproval, core.ParkNeedsApprovalAgain:
		return core.DueApprovalDeadline
	case core.ParkAnswer:
		return core.DueReminder
	}
	return 0
}

// Resume implements engine.Lifecycle. The conversation is there already, read from the journal; what is missing is the yes
// of people. When it cannot be read, the run goes on without it and asks again, which is slower and never wrong.
func (l *Lifecycle) Resume(ctx context.Context, r engine.Run) error {
	if l.d.Approvals == nil {
		return nil
	}
	var yes []core.Digest
	err := l.ask(ctx, r.Fence(), "lifecycle/approvals", func(ctx context.Context) (err error) {
		yes, err = l.d.Approvals.Approved(ctx, r.Context())
		return err
	})
	if isLost(err) {
		return err
	}
	if err == nil {
		r.Approve(yes...)
	}
	return nil
}
