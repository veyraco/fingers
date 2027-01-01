<picture>
  <source media="(prefers-color-scheme: dark)" srcset=".github/header-dark.svg">
  <img src=".github/header-light.svg" alt="Veyra Fingers: The engine that runs every agent job" width="100%">
</picture>

<h1 align="center">Veyra Fingers</h1>

<p align="center">An agent harness: the loop that lets a model work with tools until a job is done.</p>

## Status

The engine, its server, the tools and the command line are on `main`, written in Go and Rust. **There is no
release yet:** build the programs from the source. The program `fingers` has not been tried against a real
provider yet. Formats and interfaces can still change until the first one.

## How it works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset=".github/loop-dark.svg">
  <img src=".github/loop-light.svg" alt="How the engine works: build the prompt, call the model, write the answer to the journal, run the tools, write the results to the journal, and again until the job is done" width="100%">
</picture>

## Parts

| Part | Language | What it does |
| --- | --- | --- |
| Engine | Go | Runs the agent loop: builds the prompt, calls the model, plans tool calls, keeps the journal of a run and recovers it after a crash. |
| Tools | Rust | `bash`, `read`, `edit`, `write`, `grep`, `find` and `ls`, as a library and a small tool host. They run beside the files, in a process of their own. |
| `fingers` | Go | A small command line on the same engine: one run, a managed RPC mode for hosts, and a line-based chat. `run` and `chat` take [pictures](docs/built/FX-151.md) and can use [tool servers](docs/built/FX-152.md) that you add. It ends with 0, 1 for a failure, 2 for wrong settings or 3 at a [limit](docs/built/FX-150.md). |

Fingers began as a TypeScript program. The Go and Rust code keeps its behaviour where a model or a host can see
it: tool output, prompts, event order and file formats. Files recorded from the old code hold it to that. The
full-screen terminal interface, the extension API and most of the model providers were not ported.

## Layout

| Path | Content |
| --- | --- |
| `core/`, `port/`, `journal/`, `runstate/`, `engine/` | The contracts of the engine in Go: [ARCHITECTURE.md](ARCHITECTURE.md) explains them |
| `prompt/`, `session/`, `shard/`, `toolcall/`, `local/`, `sim/`, `fake/`, `ee/` | Parts of the engine that are finished, the simulator and the stand-ins for tests; one page for each in [`docs/built/`](docs/built/) |
| `server/`, `rpc/` | The two ways in from outside: the server of an engine copy, with its operations for a platform, its loops and its health checks, and [managed RPC](docs/built/FX-31.md), a session that another program drives |
| `cmd/` | The programs: [`fingers`](docs/built/FX-31b.md), an agent on your own machine or led by another program, [`fingers-dev`](docs/built/FX-30.md#fingers-dev), one copy on your own machine and never for production, and `fingers-sim`, which plays the scenarios of the simulator |
| `dialect/` | A Go module of its own: request formats of model providers, and the wire form of a model call |
| `proto/`, `gen/` | Protobuf files, and the Go code generated from them |
| `ci/` | The scripts that CI runs |
| `conformance/` | What the old code does, recorded as files that the new code is tested against, and the [kits](conformance/README.md#the-kits) with which another program tests that it keeps a contract of the engine |
| `tools/` | The Rust workspace of the seven tools and of `fingers-toolhost`, the program that runs them; [`PROTOCOL.md`](tools/PROTOCOL.md) describes how a client talks to it. The Go package `tools/hostresult` turns its answers into results of the engine |
| `docs/` | How the engine works, notes, and one page for each finished piece of work |

## Origin

Fingers is derived from the open-source PI coding agent by Mario Zechner, used under the MIT licence.
See [NOTICE](NOTICE).

## Licence

MIT, with both copyright lines: see [LICENSE](LICENSE). Files under an `ee/` folder are the exception:
their source is available to read, but they are not open source. Today that is `ee/saving/`, the
token-saving code of the engine, under [ee/LICENSE](ee/LICENSE).

## Taking part

[CONTRIBUTING.md](CONTRIBUTING.md) has the rules of this repository. Report a vulnerability as
[SECURITY.md](SECURITY.md) describes, not in a public issue.
