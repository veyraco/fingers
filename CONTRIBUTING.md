# Contributing to Fingers

Open an issue before a larger change, so that we can agree on the approach.

## Rules for every change

- One pull request holds one change.
- No TypeScript. The engine and the command line are Go, the tools are Rust.
- Tests are fast and protect a rule or an invariant of the engine. They use no database, no container and
  no network.
- `LICENSE` stays word for word. Ported code keeps the notices of the code it comes from.
- Port behaviour, not structure: read your row of [docs/port/MAP.md](docs/port/MAP.md) first. A text the model
  sees that the old code fixed comes from `conformance/texts/` (token-saving notes: data files in
  `ee/saving`); a new text is a data file under `conformance/texts/engine/`, listed in the index with its
  decision code. Go code reads a text with `texts.Get`, never from a string of its own. An intended difference
  from the legacy result needs an entry in [conformance/DEVIATIONS.md](conformance/DEVIATIONS.md).
- A file that several jobs want to edit has one writer at a time: the root documents, the porting map, the
  list of deviations, the scripts under `ci/` and the workflows. If your change needs one of them and it is
  not yours, write what you need into `docs/built/<job>.md` or a proposal page (see Contracts).

## Rules of the Go tree

CI checks the rules marked with a script; a reviewer checks the others. A rule changes in its own pull request, never
by working around it.

**Dependencies** (`ci/check-imports.sh`)

1. Nothing imports another repository of Veyra. They are private; this one is not.
2. `core` imports only the standard library. `dialect` is a module without any requirement, so that other programs can
   import it alone.
3. Only `cmd/fingers` and `cmd/fingers-dev` import `local/`. Only `cmd/` imports `ee/`; a program under `bench/` may
   import `ee/saving`. `engine/` and `server/` never import `local/`, `rpc/`, `session/` or `ee/`.
4. No Go code links code of another language unless a page in [docs/notes/bench](docs/notes/bench/README.md) shows
   that it pays.

**State** (`ci/check-imports.sh`)

5. The packages `engine/...`, `prompt/`, `toolcall/`, `dialect/`, `journal/`, `shard/` and `runstate/` have no
   package-level variable of a map, slice, pointer or sync type. One process works for many organizations: a cache is a
   value that somebody owns, with the organization in its key. A table that nobody writes to is allowed with the
   comment `//fingers:readonly <why>`.

**Time and concurrency** (`ci/check-clock.sh`)

6. Code that runs under the simulator (`engine/`, `shard/`, `toolcall/`, `prompt/`, `fake/`, `journal/`,
   `runstate/mem`, `ee/saving`, `conformance/kits`, `server/`) takes time and concurrency only from `core.Runtime`: no clock or
   timer of package `time`, no `go` statement, no `select`, no channel, and none of the four functions of package
   `context` that start a timer (`WithTimeout`, `WithDeadline`, `WithTimeoutCause`, `WithDeadlineCause`). That is what
   makes a schedule repeatable from its seed.

**Fencing** (proved by the simulator)

7. Every write of an engine copy to the run store carries a `core.Fence` and changes nothing unless the shard is held
   by that copy under that epoch. The check is part of the write itself: a copy can freeze between a check and a write.
   The journal's fence is the epoch rule ([docs/architecture/journal.md](docs/architecture/journal.md)).

**Module layout** (`ci/repocheck layout`)

8. An archive of a Go module that somebody fetched cannot be recalled, so the rule holds on every commit:
   `dialect/LICENSE` equals `LICENSE`; `dialect/go.mod` has no requirement; the root module requires a real version of
   `dialect` and has no `replace`. [docs/built/FX-08.md](docs/built/FX-08.md) and
   [docs/built/FX-36.md](docs/built/FX-36.md) give the reasons.

## Contracts

`core/`, `port/`, `proto/`, every file named `api.go`, `conformance/FORMAT.md` and `tools/PROTOCOL.md` are contracts:
other jobs and other programs are written against them. They change only through a proposal.

- **A proposal is one page**, `docs/notes/proposal-<job id>-<n>.md`, in the pull request of the job that wants the
  change. It says what changes, why, and who is affected. The job does not make the change itself. The proposals
  of jobs that run at the same time are decided together, and one follow-up change applies those that were
  accepted. A job that cannot finish without the change says so in its `docs/built/<job>.md`.
- **A new dependency** (a Go requirement, a Rust crate) is asked for the same way, before it is added. A feature of
  a crate that the workspace already has is not a new crate.
- **A new deviation** is proposed the same way. Deviation ids are reserved per job, and
  [conformance/DEVIATIONS.md](conformance/DEVIATIONS.md) has one writer at a time: the table at its top lists the
  ranges. Write the whole entry, under an id of your range, into the proposal page.
- [docs/notes/README.md](docs/notes/README.md) lists every proposal and what became of it.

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

- `dialect/v0.1.0` is cut on the merge commit of FX-08.
- `dialect/v0.2.0` is cut on the merge commit of FX-45, `dialect/v0.3.0` on the one of FX-56, `dialect/v0.4.0` on the
  one of FX-63, `dialect/v0.5.0` on the one of NEU-22. The root module always requires the newest `dialect` tag, without
  a `replace`: CI, and everybody who fetches the module, builds it against that tag and not against the folder. So a
  change of `dialect` that the engine needs takes two pull requests: the first changes `dialect/`, then the tag is cut,
  and the second raises the line in `go.mod` and uses the change.
- A plain `go build`, `go run` or `go test` in a checkout uses the committed `go.work`, and so the folder `dialect/`: code
  that needs an untagged change of `dialect` builds there and fails in CI. Set `GOWORK=off` and
  `GOPRIVATE=github.com/veyraco/*` to build what CI builds; `GOPRIVATE` keeps the request away from the public proxy.
- There is no root tag (`vX.Y.Z`) yet. Until the first one, pin the root module by a commit of `main`. From the first one
  on, the job `lint` compares `proto/` with the newest root tag (`ci/breaking.sh`) and refuses a change that a deployed
  reader or a stored journal could not read. Tags of a pre-release do not count.
- `tools/PROTOCOL.md` is frozen from the tag `tools-v0.1.0` on, which is the first tag of the Rust workspace.
- Do not ask a public module proxy for a module of this repository, neither by a `go` command nor by opening its
  page on a package index. A request is what makes a proxy store a copy.

## What must never be committed

This repository is public: what is pushed can be read and copied by anybody at once. Treat it as readable for ever;
a later rewrite of the history recalls no copy.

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
| `lint` | `ci/lint.sh` | The scripts pass shellcheck, every rule of `ci/check-public.sh` rejects its samples, the tree follows the rules above, and the texts under `conformance/texts/` equal their index. Generated files are up to date, the Go code is formatted and passes `go vet` and staticcheck, the Protobuf files pass `buf lint` and break no contract of the newest root tag, and the rules of the Go tree hold, the module layout among them |
| `test` | `ci/test.sh` | The Go tests of every module pass (job `test (go)`), and once more under the race detector where safety rests on ordering (jobs `test (race <part>)`, side by side). The recorded files under `conformance/` match their formats. The job `test` gathers these jobs and is the one that `main` requires |
| `build` | `ci/build.sh` | Every package compiles for Linux and macOS, and the commands build as static Linux binaries. The Rust twin of a benchmark, `bench/<name>/rs`, passes the checks of `tools/`, builds, and does the same work as its Go program; it is skipped when nothing it depends on changed |
| `tools` | `ci/tools.sh` | The Rust workspace under `tools/` is formatted, has no clippy warning, uses only permissively licensed crates without known vulnerabilities, passes its tests and builds for `x86_64-unknown-linux-gnu`. It succeeds at once when nothing it depends on changed |

When a change to a `Cargo.toml` makes a `Cargo.lock` stale, the job fails and prints the right content: `tools` for the
workspace under `tools/`, `build` for a twin.

Rules for workflows:

- **Every job runs on a GitHub-hosted runner, `runs-on: ubuntu-24.04`.** This repository is public, so anyone
  can open a pull request from a fork, and its jobs run the code of that fork. Veyra's own runners serve
  private repositories only; code from a fork must never run on them.
- Workflows have `permissions: contents: read` and use no secret. They never use a trigger that gives a fork's
  code the rights of this repository.
- Actions are pinned to a full commit id, with the version in a comment.
- A newer push to a pull request cancels the run it replaces. A run on `main` is neither cancelled nor replaced
  by the next one: every push to `main` has its own run. No job is defined twice.
- The scripts find modules, commands and benchmarks by themselves. A new package below a directory that
  `ci/repocheck/parts.go` names with everything below it (`/...`) needs no change under `ci/`. Any other new
  package, also one below a directory that is named alone, gets a line there, in a part of the race pass or among
  the packages that are not raced; the lint job fails until it has one. It also fails for a module nested in the
  tree other than `dialect`.

`.github/workflows/bench.yml` runs one benchmark and is started by hand.

## The recorded behaviour

The files under `conformance/` were recorded from the TypeScript program that Fingers is ported from. That program is not
in this repository any more, so no recording can be made again.

- Do not edit a recording. When the engine must do something else on purpose, the file gets a deviation, and what the old
  code did stays beside it.
- A new scenario or vector is written by hand from the rule it protects, and says so in its `source` or `about`.
- [conformance/FORMAT.md](conformance/FORMAT.md) describes the files of the area `loop`.
  [docs/notes/legacy-references.md](docs/notes/legacy-references.md) says what the names of old files stand for.

## Who may do what

| Who | May |
| --- | --- |
| Everybody | open an issue, and a pull request from a fork; its workflows start after a maintainer has allowed the run |
| Team `community` | sort issues and pull requests; cannot push |
| Team `reviewers` | approve; every change of `main` needs one approval, and a new push takes it away. An owner of the organization passes the approval on a pull request, as long as the organization has one member and nobody can approve that member's changes |
| Team `releasers` | create a tag, as an owner of the organization can, and allow the environment `release` in which a package is published |

Nobody pushes to `main`, and nobody merges past a failed check or an open thread. A tag never moves.
`.github/repo-settings.json` holds the rules for `main`, for tags and for runs from forks. The rights of the teams and the
environment `release` are set at GitHub and are not in the file.

## Licence of contributions

By contributing you agree that your contribution is licensed under the MIT licence of this repository. Code that is
ported from another project brings that project's notice with it, and a new dependency has a permissive licence. Files
under an `ee/` folder have their own, source-available licence and take no contributions from outside.
