package port

import (
	"context"
	"time"

	"github.com/veyraco/fingers/core"
)

// Updates writes the entries people read on a task: what the agent started and what
// came of it (S-047, RC87, GR90). They are separate from step records, capped per
// run and task, and not written for eval, playground and trial runs.
type Updates interface {
	// Write adds or updates one entry: a start and a result entry per step and item.
	Write(ctx context.Context, rc RunContext, e UpdateEntry) error
}

// UpdatePhase says what an Updates entry reports (S-047).
type UpdatePhase uint8

// The phases of an Updates entry.
const (
	// UpdateStart reports that a step began to touch an item.
	UpdateStart UpdatePhase = 1
	// UpdateResult reports what came of it; it counts in the badge.
	UpdateResult UpdatePhase = 2
	// UpdateRequest asks a person for something; it counts in the badge.
	UpdateRequest UpdatePhase = 3
	// UpdateSummary folds the steps past the cap into one entry.
	UpdateSummary UpdatePhase = 4
	// UpdateHostHolds says that the run keeps its place and waits for the host, which holds
	// the call (S-101). It stands in the place of UpdateRequest when only the yes of the
	// host is waited for. Nobody is asked for anything, so it does not count in the badge.
	//
	// It holds for one stretch: from when it was written until the run parks or gets its
	// place again. After that the call can need a person too, so an older entry says nothing.
	UpdateHostHolds UpdatePhase = 5
)

// UpdateEntry is one entry in a task's Updates (S-047, RC87). It carries run, step
// and item ids, one entry per item touched.
type UpdateEntry struct {
	Task   [16]byte    // the task whose Updates get the entry
	Step   core.Turn   // the step the entry belongs to; a retry shows under the same step
	Number uint16      // the tool call within the step, from 1; 0 for the step itself
	Item   string      // the id of the item touched, as its owner names it
	Phase  UpdatePhase // what the entry reports
	Tool   string      // the tool that touched the item
	Text   string      // one short line for people; never a tool result
	At     time.Time   // when it happened; wall clock, for display
}
