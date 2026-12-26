# proposal-NEU-23-1: the pool of a route in the engine

NEU-23 lets a run go on in the pool that `route_moved` names. That needs the additions below. All of them add; nothing
that existed changes its meaning.

| Where | What | Why |
| --- | --- | --- |
| `port/model.go` | `StepRequest.Pool` | The engine says which pool the body was built for; the hop sends it as `Veyra-Pool` |
| `port/run.go` | `Manifest.Pools`, `ManifestPool` | The admission can name the pools it knows, so the first step costs no round trip |
| `port/pool.go` | The JSON of `PoolRecord` | A manifest is stored as JSON; the names are those of the step wire |
| `engine/api.go` | `ContextRun.Route`, `Pool`, `Moved` | A hook that asks a model itself (compaction) must build for the same pool and must be able to hand a record on |
| `prompt/builder.go` | `Builder.PrefixFor` | The prefix is built for a model record that differs from the catalogue's |
| `journal.proto` | `Answer.pool` | A run that is taken up goes on in the pool of its last answer |

Two points are left open:

1. **The pool record names no cache ability.** For a pool of another family than the catalogue's, the engine sets no
   cache marks and defers no definitions, which costs money where the provider would cache. Proposal: the record says
   whether the pool takes cache marks, and their lifetimes.
2. **Reasoning stays with its author, and the author is family and model.** Another pool of the same family and model
   alias gets the reasoning that the first pool wrote. Proposal: the hop of the pool checks what it accepts, or the
   author also names the pool.
