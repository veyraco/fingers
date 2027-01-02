// Package lifecycle ends, parks and resumes the runs of the engine (FG12 to FG16, FG34, FG49, FG50). It is the hook
// engine.Lifecycle.
//
// The files:
//
//	lifecycle.go    what the package works with; parking and resuming
//	finish.go       the proof step: done, not done yet, the proof comes later, or the check does not answer
//	fail.go         the end of an attempt that is not done, and the decision about another attempt
//	close.go        the close entry and the end of the run; the state write that a dead copy left out
//	pack.go         the record of a closed run, written after the run gave its place back; what the sweeper may drop
//	write.go        how long a call to a store or to a port is tried again
//
// Invariants:
//
//   - The journal entry comes before the state row, when a run parks and when it closes. A copy that dies in between
//     leaves an entry that says what the row must become, and the row is written again from it (Settle). Both writes
//     change nothing the second time.
//   - A run has at most one close entry, and that entry is final: whatever is asked of the run afterwards, only what it
//     holds is written again (RC70). It holds the whole end, so that every repeat writes the same (FG15).
//   - The end of a run is made in this order: the close entry, the journal is listed for the sweeper, the row, the record.
//     The sweeper drops a listed journal only when Ready says that the row shows the end and the record is stored (FG34).
//   - The journal of an ended run is on that list, or the row of the run has a mark that leads a sweep to it (Relist).
//   - No change row of an ended run stays planned (FG33).
//   - What the run had read is given to the order at every park and at the end (FG51).
//   - An order is done only with the id of an evidence that named code returned (FG12, FG13). What the model says about its
//     work is never looked at. Two kinds of order are done with an evidence of no proof, when their answer is whole: an
//     answer, and a set-up order of size 0 that names no check.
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

// Approvals gives the yeses that came while a run was parked (U18, S-101): of people, and of the host for the calls that
// it holds.
type Approvals interface {
	// Approved returns the yeses to calls of the run that were given since it parked last for another reason than
	// core.ParkServiceDown, each with its end. One of them is one yes for one call. They include a yes that was given while
	// the run waited with its place (Engine.Approve), and for a run that never parked so every yes since it began. It
	// returns the same ones when it is asked again before the next such park: the copy that asked first may have died.
	//
	// A park with core.ParkServiceDown, whatever its note, ends no yes of a person: who said yes is not asked twice because a service
	// was away. The host gives such a yes again, also when it may have been used: the engine reads from the journal which ones a
	// call has used. A host that leaves it out is right too: the person is asked again. Its own yes to a call that it held it
	// leaves out after such a park: it costs nobody anything to give it anew, when the call waits for it again.
	//
	// Every other park ends the yeses from before it, a refusal of the rights (core.ParkNeedsApprovalAgain) among them. The host
	// must not return one of those: the engine counts the used ones from that park on, so an old one could pass a second time.
	//
	// A park whose runstate.ParkInput.Earlier names rows is answered only by a person, never by a rule or an agent, whether
	// its reason is core.ParkEarlierPayment or core.ParkApproval.
	Approved(ctx context.Context, rc port.RunContext) ([]port.Yes, error)
}

// Sandbox is the part of engine.SandboxSession that the life cycle uses (FG39): the same value as in engine.Hooks.
type Sandbox interface {
	// Release is that of engine.SandboxSession.
	Release(ctx context.Context, r engine.Run) (checkpoint string, err error)
}

// Deps is what a life cycle works with (FG15). All fields are needed, except the three whose comment says otherwise. The
// definition of done of an order and the failures of its attempts are in the order row.
type Deps struct {
	RT      core.Runtime
	Lease   engine.LeaseView
	State   runstate.Store
	Journal journal.Store
	Sealer  journal.Sealer
	Objects port.Objects
	Proof   port.ProofChecker
	// Sandbox may be nil. Then no run here has a sandbox, and the names of saved files stay as they are.
	Sandbox Sandbox
	// Approvals may be nil. Then a run that waited for a person asks again when it goes on.
	Approvals Approvals
	// HistoryDays gives the days for which an organization keeps the history of its jobs, as the host does for its
	// objects. Ready needs it for a journal that is not read any more. It may be nil: then such a journal stays.
	HistoryDays func(ctx context.Context, org core.OrgID) (int, error)
}

// Lifecycle is the life cycle of the runs of one engine copy (FG12 to FG16, FG50). It keeps nothing about a run that
// works or waits; it only knows which closed runs still have to be packed. It is safe for any number of runs.
type Lifecycle struct {
	d Deps

	mu       sync.Mutex // never held while something waits
	waiting  []journal.Ref
	stats    Stats
	relisted runstate.RunCursor   // the last run that a broken-off Relist came to; the zero cursor after a whole pass
	notRead  map[journal.Ref]bool // the runs that NotRead has counted and whose journal is still there
}

var _ engine.Lifecycle = (*Lifecycle)(nil)

// New returns a life cycle for engine.Hooks.
func New(d Deps) *Lifecycle { return &Lifecycle{d: d} }

// Park implements engine.Lifecycle: the sandbox is given back, then comes the park entry, then the row, the order and the end
// of the held time in one write. Entry and row name the saved files. With core.ParkJournalUnavailable,
// core.ParkNoProgress and core.ParkHandleUnavailable there is no entry, and the row alone names them.
//
// An error that wraps runstate.ErrState means that the order was closed in the meantime. Nobody would wake the run any
// more, so the engine ends it.
func (l *Lifecycle) Park(ctx context.Context, r engine.Run, why core.ParkReason, due time.Time, note string) error {
	rc, saved := r.Context(), l.leave(ctx, r).CheckpointRef
	in := runstate.ParkInput{
		Org: rc.Org, Run: rc.Run, Order: rc.Order, Reason: why, DueAt: due, CheckpointRef: saved, Flags: r.Flags(),
		Earlier: r.Earlier(),
	}
	if why != core.ParkJournalUnavailable && why != core.ParkNoProgress && why != core.ParkHandleUnavailable {
		entry := &journalv1.Park{
			Reason: uint32(why), CheckpointRef: saved, Note: note, Earlier: in.Earlier.Texts(), EarlierCount: uint32(in.Earlier.Count),
		}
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
// files. The row that the run has is the one that was read when it came here. The session counts what went wrong, and the name is
// right all the same: a lost run finds out at its next write, and nothing else keeps it from ending.
func (l *Lifecycle) leave(ctx context.Context, r engine.Run) runstate.RunRow {
	row := r.Row()
	if l.d.Sandbox != nil {
		row.CheckpointRef, _ = l.d.Sandbox.Release(ctx, r)
	}
	return row
}

func (l *Lifecycle) writePark(ctx context.Context, f core.Fence, in runstate.ParkInput) error {
	in.OrderState = core.OrderParked
	if in.Reason == core.ParkQuote { // its order is released again when the new quote is approved (RC80)
		in.OrderState = core.OrderNotReleased
	}
	if !in.DueAt.IsZero() {
		in.DueKind = dueWhileParked(in.Reason)
	}
	return l.write(ctx, f, func(ctx context.Context) error { return l.d.State.Park(ctx, f, in) })
}

// dueWhileParked says what happens at the due time of a parked run (FG50, S-044). For every other reason the time only
// means that somebody looks at the run again.
func dueWhileParked(why core.ParkReason) core.DueKind {
	switch why {
	case core.ParkApproval, core.ParkNeedsApprovalAgain, core.ParkEarlierPayment:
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
	var yeses []port.Yes
	err := l.ask(ctx, r.Fence(), "lifecycle/approvals", func(ctx context.Context) (err error) {
		yeses, err = l.d.Approvals.Approved(ctx, r.Context())
		return err
	})
	if isLost(err) {
		return err
	}
	if err != nil {
		return nil
	}
	if run, ok := r.(engine.YesRun); ok {
		run.ApproveUntil(yeses...)
		return nil
	}
	for _, yes := range yeses {
		if yes.Until.IsZero() { // this run cannot hold the end of a yes: the person is asked again
			r.Approve(yes.Digest)
		}
	}
	return nil
}
