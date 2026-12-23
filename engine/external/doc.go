// Package external runs jobs whose loop is the SDK of a provider (FG8, RC82). The loop runs at a worker outside the
// engine; Server is the engine's hook for it (engine.ExternalLoopServer).
//
// The worker asks and the run answers: tool calls, batches of the mirrored session, the end of the loop. Whoever brings a
// request leaves it in the mailbox of the run and waits; the run's own task takes one after another. So the run keeps its
// single writer (FG7). What this package keeps may be lost with the copy: external-loop.md has the list, with the reasons.
//
// Invariants:
//
//   - A start stands in the journal before the worker hears of it. The place of its entry is its id.
//   - Only requests of the last start in the journal are served. A loop of any other start ends without a report.
//   - No loop is started to find out whether one runs. A call that another holder began runs only when a request of the last
//     loop has come.
//   - A call with an id that already has a result gets that result and runs nothing.
//   - Every stored batch knows every result before it, except those of the calls that it names. One that came beside a call
//     and does not name it counts as lost.
//   - A loop is started again in the same run only when the mirrored entries know every change of the run. Otherwise the
//     attempt ends, and the change rows protect the next one (FG58).
//   - After a lost batch no call starts any more.
//   - Once the loop has been told to stop, for whatever reason, no call starts any more until a new loop runs.
//   - The end of a loop is taken once, and acknowledged when the journal shows what it led to.
//   - Session entries are opaque: they are stored and given back in their order, and never read.
//
// docs/architecture/external-loop.md has the rules that the worker must keep.
package external
