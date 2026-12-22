# Proposal FX-21-1: ask the store which shards a copy holds

**Status: proposed, not applied.** Contract file touched: `runstate/api.go`. Written by FX-21; nothing in this pull
request changes `runstate`.

## What is missing

An engine copy must ask the store what it holds in three cases: at its start (for the number of run shards, and in case
its id was used before), after its lease was over for a while, and after a claim whose answer was lost.
`runstate.Store` has only `HolderOf`, which answers for one shard. So `shard.Keeper` asks once for every shard of the
installation, and it finds the number of shards by asking until it gets `ErrNotFound`. This has two costs:

- **Time.** The copy has no proof of its lease until the last answer is there. With 1,024 shards and 1 ms for a
  statement that is about a second in which its runs stand still.
- **A fact is lost.** When a claim was carried out and its answer was lost, the store knows the new epoch but no longer
  the copy that held the shard before. The keeper passes a grant without `Previous` and `TakenAt`, and the engine has to
  find the dead copy through the open interval of each run. When a copy finds shards at its start and gives them back,
  the next holder does not even see that there was a crash.

## The change

One method, beside `HolderOf`:

```go
// ShardsOf returns the shards a copy holds, each with the grant it was claimed with, and the
// number of run shards of the installation (FG29).
ShardsOf(ctx context.Context, copy core.CopyID) (held []ShardGrant, shards uint16, err error)
```

The row of a shard keeps two more fields that `ClaimShards` writes: the holder before, and that holder's last epoch.
`ReleaseShard` leaves them, so that a shard given back before its takeover was finished can still be recognised.

## Why not another way

- A list of holders for all shards (`Holders`) would answer the first cost but not the second.
- An idempotency key for `ClaimShards` would let the copy repeat a claim and get the first answer. It needs a table of
  answers, and it does not help after a lapse.

## Who is affected

| Place | Change |
| --- | --- |
| `runstate/api.go`, `runstate/rules.go` | The method; two fields of `ShardRow` |
| `runstate/mem` | The method, and the two fields in `ClaimShards` |
| A store on a database | One read by holder, and two columns. No further write: the claim writes that row already |
| `shard` | `checkShards` becomes one call, and `Previous` is known in every grant |
| `engine/recovery` | The special case of a grant without `TakenAt` goes away |

## If it is refused

Everything works as it is built. The second of standstill after a lapse stays, and the engine must treat a grant without
`TakenAt` as a takeover.
