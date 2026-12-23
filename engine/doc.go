// Package engine is the turn loop: one task per run that asks the model, runs the tools of its answer, writes both to
// the journal and goes on until the job is done, parked, stopped or lost (FG1, FG7, FG21).
//
// The files, in the order of a turn:
//
//	api.go      the contract: Deps, Run, Hooks, and the events of the loop
//	engine.go   the engine of one copy: the runs of its shards, Wake, Sweep, Drain, and shard.Owner
//	loop.go     the control flow of a run, the same for a job and for a conversation; no port is called here
//	read.go     one answer of the model out of its stream
//	calls.go    the tool calls of one answer, around toolcall.Run
//	halt.go     the one place that says that a run must not go on
//	actor.go    one run of a job: how it starts, what the loop asks of it, how it ends
//	check.go    step 1: signals, fence, access, emergency stop, limits, notices
//	step.go     steps 2 to 4: the request, the tries and the waits between them
//	write.go    the writes: journal entries, state, and what is done when they fail
//	external.go what a run gives the server of an external loop, and where the requests of its worker come in
//	convert.go  blocks of the conversation as journal messages and back
//	records.go  step records, times, Updates entries and live frames
//	hooks.go    what stands in for a hook that nobody gave
//
// internal/unanswered has the one rule about a change row whose answer is not in the journal, for actor.go and for recovery.
//
// docs/architecture/turn.md draws the state machine and states the invariants.
package engine
