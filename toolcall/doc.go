// Package toolcall turns the tool calls of one answer into results (FG20, FG22, FG23, FG32, FG33, FG47, FG51, FG58,
// GR612, GR615, GR625). docs/architecture/tools-and-changes.md describes the rules; Deps.Run is the whole package.
//
// Invariants:
//
//   - Every call of an answer is planned, in call order, before the answer is journaled, and every changing call has its
//     row before any call starts. A takeover finds each call that can have run by its key.
//   - Reading calls that follow each other run together. A changing call starts after every earlier call of the answer
//     has its result, and nothing runs beside it.
//   - A call runs at most once under its key. When nobody can say whether a change was made, the run stops at that call
//     (UnknownChange); the call is not sent again.
//   - What was validated, digested, journaled and sent is one canonical text. Nothing changes it after the plan (DV-22).
//   - A failure outside a tool reaches the model as a fixed text (DV-15). What went wrong is in ToolResult.Details, which
//     no model reads.
//
// The package keeps no state of its own. What has to last longer than one answer (the row of equal calls, the approvals,
// the earlier changes that were handed out) is in Deps, and is gone with it.
package toolcall
