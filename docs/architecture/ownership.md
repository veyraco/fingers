# Ownership and takeover

**Status: the rules and the store in memory are built; the lease loop and the takeover are not.**
`runstate/rules.go` holds the rules, `runstate/mem` a store in memory that follows them, `runstate/api.go` the interface.
A platform brings its own store on a transactional database. Decisions: FG11, FG15, FG28 to FG30, FG33, FG41, FG42,
FG45, FG48, FG50, FG58, FG59, FP5, RC80.

## Shards

Every run belongs to one run shard: `core.ShardOf(run id, number of shards)`. The number of shards is fixed when an
installation is created. An engine copy holds whole shards and is the only writer of their runs.

## Leases and epochs

A copy shows that it is alive by renewing its lease with the store's clock. When a lease is over, another copy may
claim the shards, and the claim raises the epoch of each. A copy measures its own lease on the steady clock, which
goes on while the machine sleeps, and stops its runs before the lease is over.

- The epoch of a shard only rises. It stays when the shard is given away, so the next holder gets a higher one.
- A copy whose own lease is over claims nothing: what it took could be taken from it at once.
- For a while after the store changed its place nobody claims anything (`runstate.PrimaryGrace`), because a renewal may
  have been lost with the old place. The grace is not shorter than a lease.
- A holder whose lease is over still holds its shards until somebody claims them. When it renews in time, it goes on
  under the same epoch.

## The fence

`core.Fence` names shard, copy and epoch. Every write to the run store carries it and changes nothing under an old
epoch ([CONTRIBUTING.md](../../CONTRIBUTING.md), fencing rule). The journal's fence is the epoch rule
([journal.md](journal.md)); a changing tool call is fenced by its row and its key
([tools-and-changes.md](tools-and-changes.md)).

The fence holds when the shard's holder is the copy and its epoch is the one named. A free shard is held by nobody, also
not by a fence without a copy. A fence for one shard covers no run of another. The fence does not ask whether the lease
is over: until somebody else has claimed the shard, no second writer exists.

The fence protects a run only when the store keeps every claim it has confirmed. A database that fails over to a copy
which lacks the last claim gives the same epoch twice. Keeping confirmed writes through a failover is the duty of
whoever runs the database.

## The statements

Each method of `runstate.Store` is one atomic step. **F** marks a fenced one. A step that is fenced, refused, or a repeat
writes nothing. "Writes" is how often a run makes the step, for a run with six changing calls, two of them outside,
each in a turn of its own.

| Step | F | What it protects | A repeat | Writes |
| --- | --- | --- | --- | --- |
| `RenewLease` | | A lease is measured on one clock, the store's | Renews again | Per copy |
| `ClaimShards` | | One holder per shard; the epoch rises with each claim | Finds nothing left to take | Per copy |
| `ReleaseShard` | F | A copy gives away only what it holds | `ErrFenced` | Per copy |
| `Leases`, `HolderOf` | | Reads. A dead copy's lease stays readable, for its last renewal | | 0 |
| `RunsOfShard` | F | Every run that needs its holder is found, also when a wake-up was lost | | 0 |
| `Order`, `SpentSeconds`, `ChangesOfOrder` | | Reads. An order of another organization is not found | | 0 |
| `BeginRun` | F | Only the holder starts a run, and only a placed one | Returns the run | 1 |
| `AckSignals` | F | The number only rises, and never above the signals that were counted, so no later stop is lost | Nothing | per signal |
| `PlanChanges` | F | No changing call starts without its row; one row per key. All calls of a turn go in one step | `PlanExists` with the first row | 6 |
| `SettleChange` | F | Done and refused are final; the first result stays | Nothing | 2 |
| `Park` | F | Run, interval, order and due time change together; a parked run holds no place | Nothing | per park |
| `EndRun` | F | A run ends once, and its order is closed at most once | The first result | 1 |
| `CrashInterval` | F | The gap until the takeover counts for nobody | Nothing | per crash |
| `NoteSandboxSeconds` | F | Only an open interval takes the note | **Adds again** | per use of a sandbox |

With the order and the first place, which the platform writes, such a run makes 12 steps. The budget is 14 (FG28), and
a test counts it on the store in memory. The 12 steps write 16 rows.

`PlanChanges` under a lost shard returns `ErrFenced` and also the outcome "fenced" for every plan, so that a caller who
looks at only one of them does not start the call.

An outside change is settled with the reference of its result. An inside change needs no second write: its result is
read from the owner by key. When it is settled all the same, the reference is not kept.

## Refusals

| Error | Meaning | The caller |
| --- | --- | --- |
| `ErrFenced` | The shard is held by another epoch | Stops every actor of the shard |
| `ErrInput` | The input breaks a rule whatever the store holds, for example an order that is done without evidence | Has a fault; a repeat gives the same answer |
| `ErrState` | The present state does not allow the step, for example parking a run that has ended | Reads the state again |
| `ErrNotFound` | The organization has no such order, run or change | Has a fault |

The fence is looked at before the run: a copy that lost its shard learns that and nothing else.

## States

A run: placed → running → parked or ended; parked → placed again, or ended. A parked run ends without a place (FP5). A
placed run is begun before it parks or ends.

An order, with the moves a platform makes outside the engine:

| From | To |
| --- | --- |
| Not released | queued, not finished, cancelled |
| Queued | running, not finished, cancelled |
| Running | parked, waiting for proof, done, not finished, cancelled; queued for the next attempt; not released (RC80) |
| Parked | queued, running, not finished, cancelled |
| Waiting for proof | done, not finished, cancelled; queued when a refused draft is done again |
| Done | nothing |
| Not finished, cancelled | queued, when the order is opened again |

- Only a run with the outcome "finished" makes its order done, and only with evidence. Only a failed or superseded run
  sends its order back into the queue; a limit or a stop is not repeated by itself.
- When an order was closed outside while its run worked, the first close stays as it is. The run can still end, and it
  can no longer park.

A change: planned → done, unknown or refused; unknown → done or refused.

## Held time

What counts is described in [limits-and-clock.md](limits-and-clock.md). The store keeps it as intervals: a run that is
placed or running has exactly one open interval, any other run has none.

- An interval that a crash ended stops at the last sign of life, but not before it began and not after the store's
  time. The sign may be the time of a journal entry, which a copy's own clock wrote.
- Lengths are added first and cut to whole seconds once.
- A planned hand-over does not touch the intervals. When the new holder dies too, `CrashInterval` closes the interval
  although an earlier copy began it.

## Takeover

The next holder reads the journal of each run, closes the open tool keys at their owners, and asks the model again
where an answer was lost. The held time of the dead copy ends at its last sign of life; the next interval begins with
the new holder.

A takeover can fall between a journal entry and the step that belongs to it. The new holder then makes the step again.
That is why a repeat of `BeginRun`, `Park`, `EndRun`, `CrashInterval`, `PlanChanges` and `SettleChange` is harmless.

## The store in memory

`mem.New(clock, shards)` makes the store; `Connect(runtime)` gives each engine copy its own view of it. Two points lie
around every step, so that the simulator can stop a copy there:

- `runstate/<Method>`: the copy dies before the step and has written nothing;
- `runstate/<Method>/answer`: the copy dies after the step, has written, and does not know it.

No lock is held at a point. The store's time begins at the wall clock and then follows the steady clock of its own
runtime, so it never goes back. It has the precision of a database, microseconds.

`AddOrder`, `MoveOrder`, `PlaceRun`, `ResumeRun` and `NoteSignal` stand in for the platform around the engine. They
decide nothing: whose turn it is, and whether an order may start again, is not their matter.

## What a store on a database must do the same way

- Use the functions of `runstate/rules.go` for the checks of an input, and write the same conditions into the
  statements for everything that depends on the stored state. A check before the statement does not replace it.
- Take the time from the database at the moment of the statement, not at the start of the transaction.
- Tell "fenced" from "exists already" in `PlanChanges`: an insert that skips a known key returns no row in both cases.
- Return in a repeated `EndRun` what the first one wrote, read back from the rows.
