# The external loop

**Status: contract only.** `port.ExternalLoop` and three calls of `EngineService` exist. Decisions: FG8, RC82.

Some model connections can be used only through a vendor's own SDK, which brings its own loop. A worker outside the
engine then runs that loop, with the SDK's tools switched off.

- Every tool call comes back to the engine (`ExternalToolCall`) and goes through the same planning, rows, limits and
  journal as a call of the engine's own loop. A repeated request gets the first result.
- The SDK's session is mirrored into the journal as opaque entries (`MirrorSession`), from which a later attempt goes
  on. When a batch is lost, the attempt ends after the current tool.
- `EndExternalLoop` reports the end; the engine then checks the proof and closes the attempt.

The order of the prompt, the fixed prefix, compaction, broken answers and the neutral transcript are the SDK's matter
on this path. `core.LoopKind` says which loop a run uses.
