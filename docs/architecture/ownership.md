# Ownership and takeover

**Status: contract only.** `core.ShardOf`, `core.Fence` and the interface `runstate.Store` exist; no store and no lease
loop does. Decisions: FG28 to FG30, FG33, FG42, FG48.

## Shards

Every run belongs to one run shard: `core.ShardOf(run id, number of shards)`. The number of shards is fixed when an
installation is created. An engine copy holds whole shards and is the only writer of their runs.

## Leases and epochs

A copy shows that it is alive by renewing its lease with the store's clock. When a lease is over, another copy may
claim the shards, and the claim raises the epoch of each. A copy measures its own lease on the steady clock, which
goes on while the machine sleeps, and stops its runs before the lease is over.

## The fence

`core.Fence` names shard, copy and epoch. Every write to the run store carries it and changes nothing under an old
epoch ([CONTRIBUTING.md](../../CONTRIBUTING.md), fencing rule). The journal's fence is the epoch rule
([journal.md](journal.md)); a changing tool call is fenced by its row and its key
([tools-and-changes.md](tools-and-changes.md)).

## Takeover

The next holder reads the journal of each run, closes the open tool keys at their owners, and asks the model again
where an answer was lost. The held time of the dead copy ends at its last sign of life; the next interval begins with
the new holder.
