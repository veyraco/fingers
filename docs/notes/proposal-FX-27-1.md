# Proposal FX-27-1: what a context control needs from the engine

**Status: proposed.** `engine/api.go` is not changed. The additions stand in `engine/context.go`, and this page asks to
make them part of the contract.

`ContextControl` gets a `Run`. A compaction needs more than its methods give.

| Addition | Why `Run` is not enough |
| --- | --- |
| `History()` | `Transcript` has the blocks without their turns, and the entry of a compaction names a turn. It cannot return its error either |
| `Model()` | The record that the engine works with. A second read of the definitions could give another one |
| `Compacted(entry)` | `Append` works, but an error of the journal has to park the run whatever the hook answers |
| `Rebuild(blocks)` | `Pieces().Reset` drops the memory core. The engine adds it in its own order |
| `Changes()` | The change rows with their keys (FG26), read with the patience of the engine towards its store |
| `Ready(after)` | A hook that asks a model holds the rule of FG29: no model step without a proved lease, and none after a stop |
| `Note()` | A place for what the hook knows about the run. It goes when the run leaves the copy, so nobody has to clean up |

`ResultHook` is new: a `ContextControl` that has it may shorten a result before it is recorded. After that it would be
too late, because the journal and the request must have the same text.

The backoff of a model step is exported as `engine.Backoff`, so that a hook waits as the engine does.

## Two changes of behaviour in the engine

- The context that `ContextControl` gets ends with a stop of the run. Before, it lived as long as the run's task, and a
  model step of the hook would have outlived a stop.
- `StopWindow` leads to a compaction, as [turn.md](../architecture/turn.md) said already. Before, the attempt ended.

## Also asked for

- **Who gives the plan and the open points?** FG26 wants both in the entry. No port and no table of the engine has them.
  `control.Deps.Facts` takes a function; without one the entry has neither.
- **A field for the switches.** The levers are to be switched per model record. `dialect.ModelRecord` has no field for
  them, so `control.Deps.Levers` is a function of the record.
  Amendment (FX-183): it is a function of `control.Setup`, that is of the run with its manifest, the connection and the
  record. See [compaction.md](../architecture/compaction.md).
- **The cost of a summary.** The journal has no place for the usage of a compaction. `control.Report` carries it to
  whoever listens; `Totals` of a run does not contain it.
- **More than 20 pictures** (GR682). No number is ruled, so nothing is built.
