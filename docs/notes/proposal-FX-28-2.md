# Proposal FX-28-2: what the sandbox needs from the contract of the engine

**Status: proposed.** Contract file: `engine/api.go`. The first point is built beside the contract, the others are not.

## 1. `Run.Left`

A sandbox is kept for no longer than a tenth of the time that the run has left (FG38). `Run` does not say how much that
is. Asked for:

```go
// Left is the held time that the run may still use. Any task may ask.
Left() time.Duration
```

The actor has the method already; `engine/sandbox` finds it with a type assertion and takes three minutes for a run
without it. It is not in the interface yet because other jobs that are being built at the same time bring their own values
of `Run` in their tests.

## 2. The order at the end of a run

The engine calls `Release` before `Lifecycle.Park` and `Lifecycle.Fail`, but after a `Finish` that ended or parked the run.
By then the end is written: the entry and the row cannot name the last saved files, and the run store takes no seconds of a
sandbox any more, because the interval is closed.

Asked for, in the comment of `Lifecycle.Finish`: before it writes that the run ends or parks, it calls
`SandboxSession.Release`. A second call does nothing, so the engine keeps its own call as the last resort. The life cycle
of the tests in `engine/sandbox/job_test.go` does it; `engine/lifecycle` does not.

## 3. The name of the saved files

`ParkInput`, `EndInput` and the `Park` entry have a field for the checkpoint. The life cycle can get it from
`sandbox.Sessions.Checkpoint(run)` after the release. Asked for: this method in `SandboxSession`, so that `Lifecycle` needs
only the contract, and its use for all three fields.

Only the life cycle of the tests in `engine/sandbox/job_test.go` fills them. `engine/lifecycle` fills none: `Park` sets no
checkpoint in the entry or in `ParkInput`, the end of a run sets none in `EndInput`, and `Settle` copies the one of an
earlier park entry, which is empty too. Until this is ruled and built, the row of a run never names its files. A run that
parks and goes on on another copy, or on the same one after that copy has forgotten it (`forgetFor` in `engine/sandbox`, 10
minutes), starts from an empty sandbox, and the model is not told. When the same copy goes on with it earlier, that copy
still knows the name, and the files are there.

## 4. Runs that recovery parks

`Engine.park` parks a run of another copy without a call to any hook. Its sandbox stays open until the broker gives up on
it. With `Find` of [proposal-FX-28-1.md](proposal-FX-28-1.md) the recovery can release it.

## Who is affected

| Place | Change |
| --- | --- |
| `engine/api.go` | Two methods and one sentence |
| `engine/lifecycle` (FX-25) | Calls `Release` and `Checkpoint` before it writes the end |
| `engine/recovery` (FX-26) | Releases the sandbox of a run that it parks |
| Tests with a `Run` or a `SandboxSession` of their own | The new methods |
