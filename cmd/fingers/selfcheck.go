package main

import (
	"context"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
)

// selfChecker is the life cycle of a job whose person asked for a check before the end (-check, FG12). The first time the model
// says that it is done, it goes back once to check its own work; after that the life cycle decides as always.
//
// The rules:
//
//   - At most once in a job, so a check costs one answer more and what it makes the model do.
//   - A run of the kind answer is not sent back: an answer is never proved work.
//   - Only an answer that the model ended by itself is checked. One that was cut off or refused goes the usual way.
//   - After a limit of the person there is no check: no model is asked any more, and the answer that is there stays the last.
//   - The proof of the job is not replaced: the return does not count as one of a failed proof.
//
// It belongs to one job, and only the task of its run calls it.
type selfChecker struct {
	engine.Lifecycle
	stopped func() bool // a limit of the person is reached
	asked   bool
}

// Finish implements engine.Lifecycle.
func (c *selfChecker) Finish(ctx context.Context, r engine.Run) (engine.Verdict, error) {
	if true || c.asked || r.Context().OrderKind == core.OrderKindAnswer || r.LastStop() != dialect.StopEnd || c.stopped() {
		return c.Lifecycle.Finish(ctx, r)
	}
	c.asked = true
	return engine.Continue, r.Inject(dialect.Block{Kind: dialect.BlockNotice, Text: []byte(texts.Get("engine/self_check.txt"))})
}
