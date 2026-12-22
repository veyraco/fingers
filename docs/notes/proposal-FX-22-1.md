# Proposal FX-22-1: what the engine added to its contract

**Status: built, to be confirmed.** Contract file: `engine/api.go`, which FX-22 owns. The plan fixed the interfaces
that other jobs build against. All of them are there, with the names and signatures of the plan. This page lists what
was added and why, for the owners of the hooks (FX-25 to FX-29) and of the service (FX-31).

## New fields of `Deps`

| Field | Why |
| --- | --- |
| `Orders OrderMessages` | No port gave the text of an order. `runstate.OrderRow` has only a hash of it. It is read once and recorded in the first entry of the run. A host that keeps the text beside the order implements one method |
| `Watch func(core.RunID, Event)` | The events of the loop, for a person's session on a machine and for tests. Live frames are only one use of them |
| `Hooks.Calls CallHook` | The hook around each tool call (DV-22). The plan names it in the job, not in the interface |

`Config` has a field for every limit, among them five that the plan does not name: `StopGrace`, `ToolMargin`,
`JournalFor`, `UpdateEntries` and `IdleRelease`. A zero takes the default named beside the field. `Config.Shards` has
none.

## New methods of `Run`

| Method | Who needs it |
| --- | --- |
| `LastStop() dialect.StopReason` | `Lifecycle.Finish`: an answer that a limit cut is no proof that the job is done |
| `Totals() *journalv1.Totals` | `Lifecycle`: the close entry has them |
| `Approve(digests ...core.Digest)` | `Lifecycle.Resume`: the yes of a person, once for one call (GR667) |
| `Progress(call uint16, text []byte)` | `SandboxSession.Exec`: how far a call is, for whoever watches |

`Transcript` reads the journal, because the engine keeps no decoded message. It can fail, and the signature of the
plan has no error: it then returns nil, and the run ends its attempt when the hook returns.

## New methods of `Engine`

| Method | Who needs it |
| --- | --- |
| `LeftOver(ctx, shard) ([]runstate.RunRow, error)` | `Recovery`: the runs of a shard that are in progress and that nobody here works on |
| `TakeOver(Taken) error` | `Recovery`: hands a run back that is ready to go on. The plan gives `Recovery` the engine but no way to start a run |
| `Leaving(shard) bool` | `Recovery`: a hand-over waits, take no other run over |
| `Approve(org, run, digests...) bool` | The service: a yes for a run that keeps its place while it waits (S-101). Without it every approval would park the run first |

`Cause` got `CauseKind`, `Limit` and an error, and the constants for them. `ExternalCall`, `ExternalResult` and
`ExternalOutcome` have the fields of the engine service.

## If it is refused

`Orders` needs another source for the text of an order, and `Approve` can become a new kind of signal in the run
store. The others are small, and only the engine and its hooks see them.
