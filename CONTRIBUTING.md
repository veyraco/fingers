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
| `lint` | `ci/lint.sh` | The scripts pass shellcheck, every rule of `ci/check-public.sh` rejects its samples, the tree follows the rules above, and the texts under `conformance/texts/` equal their index and the frozen source |
| `test` | `ci/test.sh` | The Go tests pass. Today they check the recorded files under `conformance/` against their formats |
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

By contributing you agree that your contribution is licensed under the MIT licence of this repository. Files
under an `ee/` folder have their own, source-available licence and take no contributions from outside.
