# Architecture

Fingers runs the loop that lets a model work with tools until a job is done. This page says what the parts are and how
they depend on each other. **Today a job runs from its place to its close in the simulator, in `fingers-dev` and in the
program `fingers`, one copy on one machine whose stores are in memory. No run against a real model has been made yet.** Built are the turn loop (`engine`) and what it asks other parts for: the life cycle of a run with the proof that
a job is done, the takeover of a run, compaction and token saving, the engine's side of the sandbox, and the loop of a
provider's SDK. Built are also tool calls, the journal, the run store in memory, the leases (`shard`), the two request
families, the prompt builder, sessions, the seven tools with their host, the service of a copy (`server`), managed RPC
(`rpc`), and the commands `fingers`, `fingers-dev` and `fingers-sim`. The tool calls of a script in a sandbox are built
([docs/built/FX-54.md](docs/built/FX-54.md)). Each page under
[docs/architecture/](docs/architecture/) says what is not built.

Codes such as FG29 name entries of Veyra's decision record, which is not public. They tie a type to its reason; you do
not need them to read the code. Sources of this page: boards 11, 125, 126 and 130; FG1, FG4, FG29, FG32, FG36, GR58.

## The engine

An engine copy is one process that holds many runs, each as a small task in memory. Several copies share the work: every
run belongs to a shard, and a copy holds whole shards under a lease (FG29). A copy can die at any moment. What it knew is
in two places:

- the **journal**, the append-only record of each run, from which the next holder goes on;
- the **run store**, a small transactional state: leases, runs, and one row for every call that changes something.

The engine runs no shell, holds no model key and parses no file of a job (FG52). Everything it needs from its
surroundings is an interface in `port`. So the same engine runs under a simulator, behind the command line, or inside a
platform that brings its own stores and services.

## Packages

| Package | Holds | May import |
| --- | --- | --- |
| `core` | Ids, tool key and digest, canonical JSON, shards and fence, the stored numbers, clock and runtime, token estimate | The standard library |
| `dialect` | Module of its own. The request families: neutral blocks, content sections, stream events, provider switches | The standard library |
| `dialect/stepwire` | The headers, trailers and error codes of a model step | `dialect` |
| `port` | What the engine needs from its host: model, tools, definitions, sandbox, objects, keys, records | `core`, `dialect` |
| `stepclient` | What comes back over the step wire as values of `port`: errors and counts | `dialect`, `port` |
| `journal` | Journal entries and the interfaces of their store and seal | `core` |
| `runstate` | The interface of the run store | `core` |
| `runstate/storetest` | The shared cases of a run store: every implementation runs them | `core`, `runstate` |
| `toolcall` | The calls of one answer: planning, change rows, the order in which they run | `core`, `dialect`, `port`, `journal`, `runstate` |
| `engine` | The turn loop: one task per run, and the owner of the runs of a shard. [One turn](docs/architecture/turn.md) | `core`, `dialect`, `port`, `journal`, `runstate`, `prompt`, `toolcall`, `engine/compact/facts`, `gen` |
| `engine/compact` | The token-saving policy, `Saver` | `core`, `dialect`, `port` |
| `engine/compact/control` | The engine's `ContextControl`: when a conversation is made shorter, and the model call for the summary. [Compaction](docs/architecture/compaction.md) | `core`, `dialect`, `port`, `journal`, `runstate`, `prompt`, `toolcall`, `engine`, `engine/compact` with `facts` and `policy`, `gen` |
| `engine/compact/facts` | What code adds to a summary, so that no model can lose it: the files, the plan, the open points, the changes | `core`, `engine/compact/policy`, `gen` |
| `proto`, `gen` | The service of an engine copy and the bodies of journal entries; `gen` is generated | |
| `server` | The service of an engine copy: who may call what, the loops that look for work and old journals, the health checks, the planned end | `core`, `dialect`, `port`, `journal`, `runstate`, `engine` with `lifecycle`, `gen`, `conformance/texts` |
| `cmd/fingers` | The program of a person: one task, a conversation, session files, and the managed mode behind `rpc`. [What it does](docs/built/FX-31b.md) | Everything |
| `cmd/fingers-dev` | One copy on one machine, for trying the engine: with fakes, or with a real model and the tools of `local`. [What it takes](docs/built/FX-30.md) | Everything |
| `cmd/fingers-sim` | The scenarios of the simulator as a command | `sim/kernel`, `sim/scenarios` |
| `bench` | Programs that measure and are never part of a release: `turns`, `waiting` and `prefix` measure the engine, `lang` compares Go with Rust. [Results](docs/notes/bench/README.md) | Everything except `local`; of `ee` only `ee/saving` |

Built as well: `engine/lifecycle` proves, parks and ends a run, `engine/recovery` takes over the runs of another copy,
`engine/sandbox` is a run's side of its sandbox, `engine/script` runs the scripts of an agent, and `engine/external` serves the loop of a provider's SDK. `shard`
holds the leases, `prompt` builds the prompt, `session` keeps sessions, `ee/saving` holds token saving under its own
licence, and `sim` and `fake` are the simulator and the fakes that prove the rest. `rpc` is managed RPC, and
`local` holds the store, the model path and the tools of `cmd/fingers`.
The rules on who may import whom are in [CONTRIBUTING.md](CONTRIBUTING.md).

## What a platform brings

This repository has no database schema, no order handling, no metering and no address of any service. A platform that
runs Fingers implements

- `runstate.Store` on a transactional database, and `journal.Store` on a store that keeps several copies;
- the interfaces of `port`;
- the hops of a model step, against `dialect/stepwire`;
- the callers of `EngineService`.

`runstate.ContractVersion` is the version of the stored state; an engine refuses to work on another one.

## Read on

| Page | About |
| --- | --- |
| [turn.md](docs/architecture/turn.md) | The seven steps of a turn, the order of the prompt |
| [model-step.md](docs/architecture/model-step.md) | Content and options, the wire form, request families |
| [tools-and-changes.md](docs/architecture/tools-and-changes.md) | Effects, keys, what the owner of a tool must do |
| [journal.md](docs/architecture/journal.md) | Entries, the epoch rule, stop and steer |
| [ownership.md](docs/architecture/ownership.md) | Shards, leases, fence, takeover |
| [compaction.md](docs/architecture/compaction.md) | How a conversation stays inside the window of its model |
| [sandbox.md](docs/architecture/sandbox.md) | What a sandbox broker must do, and what the engine does with it |
| [external-loop.md](docs/architecture/external-loop.md) | When a vendor's SDK runs the loop |
| [failure-model.md](docs/architecture/failure-model.md) | What happens when something breaks |
| [limits-and-clock.md](docs/architecture/limits-and-clock.md) | Every number |
