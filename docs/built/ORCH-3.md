# ORCH-3: the root module requires `dialect v0.2.0`

[FX-36](FX-36.md) removed the `replace`: the root module is built against the tag of `dialect` now. What this page says
about the `replace` describes the state until then.

## What was built

| Part | Where |
| --- | --- |
| The root module requires `dialect v0.2.0`; the `replace` to the folder stays (GR602) | `go.mod` |
| The line of the tag, beside the one of `dialect/v0.1.0` | `CONTRIBUTING.md`, section "Versions" |

## The tag

| | |
| --- | --- |
| Tag | `dialect/v0.2.0`, annotated, cut by the maintainers |
| Commit | `816e2e6d2c3bd52768c706e75feee52632b31853`, the merge commit of FX-45 (#48) on `main` |
| CI run of that commit on `main` | 51138508804: `lint`, `test`, `build` and `tools` green |

Read from the git objects of the tag:

- `dialect/go.mod` holds no `require` and no `replace`.
- `dialect/LICENSE` equals `LICENSE`.
- `dialect/` holds only `.go`, `.txt` and `.json` files, `go.mod` and `LICENSE`.

## Decisions

- **`go.sum` does not change.** With a `replace` to a folder the go command looks up no version and records no checksum.
- **No build changes.** The engine is built against the folder `dialect/` beside it, as before. The line names the
  newest tag for a reader of `go.mod`.

## How it was tested

There is no new test. The job `lint` makes `go.mod` and `go.sum` again and fails on a difference, and the rule `layout`
of `ci/repocheck` refuses a root module that does not require `dialect` or requires it at `v0.0.0`.

## Not covered

- Nothing checks that the required version is the newest tag, or that the tag exists: with the `replace` no build
  notices a wrong one.
- No request was made to a module proxy, by rule, so fetching the module at this tag was not tried.
