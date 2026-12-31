package port

import "context"

// Access answers whether a run may still act (RC93, GR70). The host feeds it with rights that were taken away and people
// who left, and answers from memory where it can. The engine asks before each step and parks the run with
// core.ParkNeedsApprovalAgain when the answer is no.
type Access interface {
	// StillAllowed reports whether the run's principal still has the rights the run
	// started with, and the reason when it does not.
	//
	// The host may wait inside it, for example while it asks again about a change that may concern the run. No model step and
	// no tool call that the question is about starts before the answer is there, and the copy keeps its lease in the
	// meantime. The engine goes on saving the run's own files into the store of the run: that is no act for a person. A
	// host bounds the wait itself. Several calls for one run can wait at the same time.
	//
	// ctx ends with a stop of the run, with a lost lease and when the shard of the run goes to another copy, as every shard
	// of a program that ends does. The host returns at once then. The engine counts no answer that comes after that.
	StillAllowed(ctx context.Context, rc RunContext) (ok bool, reason string)
}
