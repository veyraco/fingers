package port

import "context"

// Rights is the answer of a host about the rights of a run (RC93, GR70). The zero value is RightsNotKnown, and a number
// that has no name here counts as RightsNotKnown: only RightsAllowed lets a model step, a tool call or the entry of a
// compaction go ahead.
type Rights uint8

const (
	// RightsNotKnown says that the host cannot tell now: what it feeds its answers from is blind, or an answer that it
	// asked for did not come. It is no statement about the rights. The engine parks the run with core.ParkServiceDown and
	// a due time, asks nobody, and asks the host again when the run has a place again.
	RightsNotKnown Rights = iota
	// RightsAllowed says that the run's principal still has the rights the run started with.
	RightsAllowed
	// RightsRefused says that it does not: a record or an answer says so. A host never says it because it heard nothing.
	// The engine parks the run with core.ParkNeedsApprovalAgain, which only a person ends. That park ends the yeses to
	// calls that were given before it; the one for RightsNotKnown ends none of them (Yes).
	RightsRefused
)

// Access answers whether a run may still act (RC93, GR70). The host feeds it with rights that were taken away and people
// who left, and answers from memory where it can. The engine asks before each step, and only RightsAllowed lets the run
// go on (Rights).
type Access interface {
	// StillAllowed reports whether the run's principal still has the rights the run
	// started with, and with RightsRefused the reason why it does not. The reason of any other answer is not read.
	//
	// The host may wait inside it, for example while it asks again about a change that may concern the run. No model step and
	// no tool call that the question is about starts before the answer is there, and the copy keeps its lease in the
	// meantime. The engine goes on saving the run's own files into the store of the run: that is no act for a person. A
	// host bounds the wait itself. Several calls for one run can wait at the same time.
	//
	// A host whose bound is over answers RightsNotKnown, never RightsRefused.
	//
	// ctx ends with a stop of the run, with a lost lease and when the shard of the run goes to another copy, as every shard
	// of a program that ends does. The host returns at once then. The engine counts no answer that comes after that.
	StillAllowed(ctx context.Context, rc RunContext) (may Rights, reason string)
}
