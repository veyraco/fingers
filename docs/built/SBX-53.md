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
| Leaving and that release run in a task of their own, so a stop or a loss ends the wait | `engine/spare.go` (`actor.aside`) |
| `port.SpareSandboxBroker`: a broker says that it has such machines at all | `port/sandbox.go` |
| A broker can be told to say `Spare` | `fake/sandbox.go` |
| A sandbox bound without `mayStartAgain` is never spare | `conformance/kits/sandbox` |

What the engine does is in [sandbox.md](../architecture/sandbox.md).

## Decisions

- That a run has acted outside is read from its change rows, which are written after the machine was left. No new field
  of the run store was needed.
- Every copy that takes a run over counts an older sandbox as possible, whether or not the run has a row of a command:
  a tool that only reads opens one and writes no row.
- A wait for leaving that was given up gives no row and no act. The broker call goes on and keeps the turn of the
  sandbox until it is over. A sandbox whose files were not stored is not released then.
- A release that the broker does not confirm refuses the call. A call that does not run is better than an act from a
  machine that may still be running the sandbox.
- A broker says with `MayGiveSpare` that it has such machines. Without that a copy that takes a run over would have to ask
  every broker before the first act outside. With it, a broker without them sees the calls it saw before, and the schedules
  of the simulator are the same. A host that wraps its broker has to pass the method on, else no run gets such a machine.

## How it is tested

`engine/sandbox/spare_test.go` runs whole runs in the simulator and checks the order of save, release, row and act, a
save that always fails, a sandbox that is lost before the act, a takeover after an act and one after a read, a wait for a
person, and a stop while the broker hangs.
`engine/spare_test.go` has the table of `mayStartAgain`. The kit of brokers has a broker that says `Spare` when it may
not.

Seen failing in CI: in run 52894960111 the sandbox did not leave before an act, and `TestRunLeavesBeforeAnActOutside`
and `TestActWaitsForAMachineThatStays` failed with the row and the act before the save.

The schedules of the simulator were compared by a test that was taken out again: for each scenario one number over
`World.Fingerprint` of seeds 1 to 200. The 17 numbers of run 52893430442 (the code before this change) and of run
52896882395 (with it) are the same.

In run 52903824595 each of these tests failed with the behaviour that it must catch put back by a switch:
`TestNextCopyLeavesASandboxThatWasOnlyRead`, `TestStopWhileTheMachineIsLeft` (both cases),
`TestNoHoldWhileAPersonIsAsked` and `TestNoMachineThatMayBeTakenAfterAnAct`. The same run gave the 17 numbers of run
52893430442 again.

## Not covered

- A sandbox that was taken back while commands mattered: making its commands again, `Redo` on the model steps, and a
  stored mark that keeps a run off such machines after it was taken or moved, without an act outside.
- A tool that acts outside and is called by a script inside a command, while that sandbox stands on a machine that may be
  taken back: the run waits to leave the machine until no command runs, and the command waits for the answer to the call.
  The two wait for each other until the time of the command ends. No test covers this case.
- After three failed saves, the files written since the last save are lost.
- When a broker stops saying `MayGiveSpare` while sandboxes on such machines are open, a copy that takes a run over does
  not ask for them before an act.
- The new header needs a release of the `dialect` module before the host can use it.
