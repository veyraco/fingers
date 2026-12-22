# Contributing to Fingers

Fingers is being rewritten in Go and Rust, so much of the tree is still missing. Open an issue before a
larger change, so that we can agree on the approach.

## Rules for every change

- One pull request holds one change.
- Do not edit files under `legacy/ts/`. The tree is frozen: see [legacy/README.md](legacy/README.md).
- No TypeScript outside `legacy/ts/`. The engine and the command line are Go, the tools are Rust.
- Tests are fast and protect a rule or an invariant of the engine. They use no database, no container and
  no network.
- `LICENSE` stays word for word. Ported code keeps the notices of the code it comes from.
- Port behaviour, not structure: read your row of [docs/port/MAP.md](docs/port/MAP.md) first. A text the model
  sees that the legacy tree fixes comes from `conformance/texts/` (token-saving notes: data files in
  `ee/saving`); a new text is defined with its deviation entry and lives as a data file or constant of the
  package that owns it. An intended difference from the legacy result needs an entry in
  [conformance/DEVIATIONS.md](conformance/DEVIATIONS.md).

## Rules of the Go tree

CI checks the rules marked with a script; a reviewer checks the others. A rule changes in its own pull request, never
by working around it.

**Dependencies** (`ci/check-imports.sh`)

1. Nothing imports another repository of Veyra. They are private; this one is not.
2. `core` imports only the standard library. `dialect` is a module without any requirement, so that other programs can
   import it alone.
3. Only `cmd/fingers` and `cmd/fingers-dev` import `local/`. Only `cmd/` imports `ee/`. `engine/` and `server/` never
   import `local/`, `rpc/`, `session/` or `ee/`.
4. No Go code links code of another language unless a page in [docs/notes/bench](docs/notes/bench/README.md) shows
   that it pays.

**State** (`ci/check-imports.sh`)

5. The packages `engine/...`, `prompt/`, `toolcall/`, `dialect/`, `journal/`, `shard/` and `runstate/` have no
   package-level variable of a map, slice, pointer or sync type. One process works for many organizations: a cache is a
   value that somebody owns, with the organization in its key. A table that nobody writes to is allowed with the
   comment `//fingers:readonly <why>`.

**Time and concurrency** (`ci/check-clock.sh`)

6. Code that runs under the simulator (`engine/`, `shard/`, `toolcall/`, `prompt/`, `fake/`, `journal/`,
   `runstate/mem`, `ee/saving`) takes time and concurrency only from `core.Runtime`: no clock or timer of package
   `time`, no `go` statement, no `select`, no channel. That is what makes a schedule repeatable from its seed.

**Fencing** (proved by the simulator)

7. Every write of an engine copy to the run store carries a `core.Fence` and changes nothing unless the shard is held
   by that copy under that epoch. The check is part of the write itself: a copy can freeze between a check and a write.
   The journal's fence is the epoch rule ([docs/architecture/journal.md](docs/architecture/journal.md)).

## Contracts

`core/`, `port/`, `proto/` and every file named `api.go` are contracts: other jobs and other programs are written
against them. They change only through a proposal, a page in [docs/notes/](docs/notes/README.md) that says what
changes, why, and who is affected.

- Every exported type names in its comment the decision it carries out (`FG29`, `RC116`, `S-047` ...), and every other
  exported name has a comment. The lint job checks it. Cite a decision by its code only; its text is not public.
- A number that is stored or sent never changes its meaning and is never used again. New ones go to the end. Zero
  means "not set".
- Numbers for people (limits, times, sizes) stand once, in
  [docs/architecture/limits-and-clock.md](docs/architecture/limits-and-clock.md).

## Generated files

`gen/`, `go.mod` and `go.sum` are committed. The lint job makes them again with `ci/generate.sh` and fails on a
difference; the failed run then carries the fix as the artifact `generated-patch`:

```sh
gh run download <run id> --name generated-patch && git apply generated.patch
```

The versions of the tools stand in `ci/lib.sh`.

## Versions

Tags are cut by the maintainers: `vX.Y.Z` for the Go module at the root, `dialect/vX.Y.Z` for the module `dialect`, and
`tools-vX.Y.Z` for the Rust workspace.

## What must never be committed

This repository is public, and its history is not rewritten: what is pushed stays readable.

1. Secrets: keys, tokens, passwords, certificates. This includes tests, fixtures, logs and documents. Name
   an environment variable instead of a value.
2. Personal data: private e-mail addresses, customer text, real transcripts, real organization or person ids.
3. Internal addresses: host names, private network addresses, cluster details, runner details, paths of a
   developer's machine.
4. Links to, imports of, or paths into private repositories and planning folders.
5. The business of the platform that runs Fingers: metering, prices, plans, bills, its database schema, and
   how it admits and orders work. In Fingers, time is "held time" or "active time".
6. Names of earlier products in new code.

`ci/check-public.sh` finds many of these. It cannot find all of them (a customer's text looks like any other
text), so read your own diff before you push. The script prints where a finding is and which rule it breaks,
never the text itself.

## Continuous integration

`.github/workflows/ci.yml` runs on every pull request and on every push to `main`.

| Check | Script | What it proves |
| --- | --- | --- |
| `lint` | `ci/lint.sh` | The scripts pass shellcheck, every rule of `ci/check-public.sh` rejects its samples, the tree follows the rules above, and the texts under `conformance/texts/` equal their index and the frozen source. Generated files are up to date, the Go code is formatted and passes `go vet` and staticcheck, the Protobuf files pass `buf lint`, and the rules of the Go tree hold |
| `test` | `ci/test.sh` | The Go tests of every module pass, and once more under the race detector where safety rests on ordering. The recorded files under `conformance/` match their formats |
| `build` | `ci/build.sh` | Every package compiles for Linux and macOS, and the commands build as static Linux binaries |
| `tools` | `ci/tools.sh` | The Rust workspace under `tools/` is formatted, has no clippy warning, uses only permissively licensed crates without known vulnerabilities, passes its tests and builds for `x86_64-unknown-linux-gnu`. It succeeds at once when nothing it depends on changed |

When a change to a `Cargo.toml` makes `tools/Cargo.lock` stale, the job `tools` fails and prints the right content.

Rules for workflows:

- **Every job runs on a GitHub-hosted runner, `runs-on: ubuntu-24.04`.** This repository is public, so anyone
  can open a pull request from a fork, and its jobs run the code of that fork. Veyra's own runners serve
  private repositories only; code from a fork must never run on them.
- Workflows have `permissions: contents: read` and use no secret. They never use a trigger that gives a fork's
  code the rights of this repository.
- Actions are pinned to a full commit id, with the version in a comment.
- A newer push cancels the run it replaces. No job is defined twice.
- The scripts find modules, commands and benchmarks by themselves. A new package needs no change under `ci/`.

`.github/workflows/bench.yml` runs one benchmark and is started by hand.

## Recording the old behaviour

`.github/workflows/legacy-extract.yml` plays the files under `conformance/` through the frozen TypeScript code and
records what it does. It is started by hand, because the old code never changes; a pull request that touches those files
or a recorder needs a run of it. The recorders are in `legacy/ts/extract/<area>/`.

```sh
gh workflow run legacy-extract.yml --ref <branch> -f area=loop -f check=true
```

- With `check` on, the run fails when a recording differs from the committed file.
- With `check` off, it only records. In both cases the artifact of the run holds the recorded files: unpack it at the
  root of the repository, read the difference, and commit it.
- The old code runs on the workflow's runner only. `legacy/ts/extract/run-all.sh` refuses to start anywhere else.
- [conformance/FORMAT.md](conformance/FORMAT.md) describes the files of the area `loop`.

## Licence of contributions

By contributing you agree that your contribution is licensed under the MIT licence of this repository. Code that is
ported from another project brings that project's notice with it, and a new dependency has a permissive licence. Files
under an `ee/` folder have their own, source-available licence and take no contributions from outside.
