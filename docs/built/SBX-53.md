# The engine leaves a machine that may be taken back

A sandbox broker may put a sandbox on a machine that the host may take back. This job makes the engine safe for that.

## What was built

| What | Where |
| --- | --- |
| `Bind` takes `mayStartAgain`; `SandboxRef.Spare`; `SandboxState.Position`; `Save` answers only for stored files | `port/sandbox.go` |
| `StepRequest.Redo` and the header `Veyra-Redo` | `port/model.go`, `dialect/stepwire` |
| The inputs of `mayStartAgain`, the optional interface `engine.SpareSandbox` | `engine/spare.go` |
| Save, release, then row and act | `toolcall/plan.go`, `toolcall/execute.go`, `engine/sandbox/spare.go` |
| No time of keeping while a person is waited for | `engine/check.go`, `Sessions.Rest` |
| A broker can be told to say `Spare` | `fake/sandbox.go` |
| A sandbox bound without `mayStartAgain` is never spare | `conformance/kits/sandbox` |

What the engine does is in [sandbox.md](../architecture/sandbox.md).

## Decisions

- That a run has acted outside is read from its change rows, which are written after the machine was left. No new field
  of the run store was needed.
- A release that the broker does not confirm refuses the call. A call that does not run is better than an act from a
  machine that may still be running the sandbox.
- A broker that never says `Spare` sees the calls it saw before, and the schedules of the simulator are the same.

## How it is tested

`engine/sandbox/spare_test.go` runs whole runs in the simulator and checks the order of save, release, row and act, a
save that always fails, a sandbox that is lost before the act, a takeover after an act, and a wait for a person.
`engine/spare_test.go` has the table of `mayStartAgain`. The kit of brokers has a broker that says `Spare` when it may
not.

## Not covered

- A sandbox that was taken back while commands mattered: making its commands again, `Redo` on the model steps, and a
  stored mark that keeps a run off such machines after it was taken or moved, without an act outside.
- A tool that a script inside the sandbox calls through the engine: this repository has no door for that yet.
- After three failed saves, the files written since the last save are lost.
- A copy that takes over a run whose commands left no row (it only read files) does not ask the broker before an act. A
  sandbox that an older copy left holds nothing unsaved then; it is left when a later act finds it.
- The new header needs a release of the `dialect` module before the host can use it.
