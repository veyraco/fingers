# Proposal FX-22-2: two facts the journal cannot say

**Status: proposed, not applied.** Contract file touched: `proto/veyra/fingers/journal/v1`. Both fields are new and
optional, so entries that exist stay valid.

## 1. A call that worked in the sandbox

`ToolCall` says the effect, the scope and the target of a call, but not that it ran in the sandbox
(`port.ToolPlan.Sandbox`); `runstate.ChangeRow` does not say it either. When a copy dies in the middle of such a call,
the next holder asks the tool gateway under the key of the call (FG59). The gateway never saw this key, so its answer
means nothing: at best "unknown", which parks the run and asks a person about a change that only touched files of the
sandbox. At worst the gateway closes the key as refused, and the engine writes "not made" for a command that ran.

Asked for: `bool sandbox` in `ToolCall`, next free number. `engine.answerBody` sets it from the plan. Then `reconcile`
and `engine.Recovery` ask the sandbox, or run the call again from the files that were saved last.

Until then: `settleCall` gets the flag from the plan while the run is here, and does not ask the gateway. After a
change of the copy it does not know.

## 2. The usual gap between two requests

`Pieces.Request` takes the usual time between two requests of such a run, and chooses the lifetime of the two stable
cache marks from it (WI36). The choice must be the same after a resume, or the prefix is paid for again. GR673
therefore asks to record the gap at the start of the run. Two things are missing: a field for it, and somebody who
knows it.

Asked for:

- `uint32 gap_seconds` in `StartContext`, 0 for not known.
- The source. The plainest one is the manifest: whoever publishes a job definition knows from its earlier runs how far
  apart requests are. `port.Manifest` would get `GapSeconds`.

Until then the engine passes 0, which means that it is not known, and the marks keep the lifetime that the prefix has.
The memory core and the notice that it was late are recorded.

## Who is affected

| Place | Change |
| --- | --- |
| `proto/veyra/fingers/journal/v1`, `gen/` | Two fields |
| `port/definitions.go` | One field of the manifest |
| `engine/convert.go`, `engine/actor.go`, `engine/step.go` | Write and read them |
| `engine/recovery` (FX-26), `engine/sandbox` (FX-28) | Use the flag |
