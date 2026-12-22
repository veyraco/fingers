# Recorder of corpus C: tools, context, prompt, session

`run.mjs` runs the frozen TypeScript code as an oracle and fills in the results of `conformance/tools/`,
`conformance/context/`, `conformance/prompt/` and `conformance/session/`.

```sh
node legacy/ts/extract/tools/run.mjs [--check] <output folder>
```

It runs only in the workflow `legacy-extract` (area `tools`), after `npm ci --ignore-scripts` in `legacy/ts`. The inputs
are the committed files themselves. The recorder never edits an input and never writes into the repository: its output
goes to the given folder, and a person compares it and commits it. With `--check` a file that differs from the
committed one is an error, so a green run proves that every vector reproduces.

To add a vector, write it without `expect`, start the workflow without the check, read the new result, commit it, and
start the workflow with the check.

| File | Holds |
| --- | --- |
| `lib/machine.mjs` | Installs ripgrep and fd, pins their versions, and generates the model catalog that the compaction code imports |
| `lib/workspace.mjs` | Creates `/workspace` and `/outside`, a file tree, and finds what a call changed |
| `lib/files.mjs`, `lib/text.mjs` | The format of the vector files and of long texts |
| `lib/tools.mjs`, `lib/context.mjs`, `lib/prompt.mjs`, `lib/session.mjs` | One recorder for each folder |

The same inputs give the same bytes. The legacy code runs in a second process with a fixed environment and in
`/workspace`, random names are replaced, and a result that names a path of the runner stops the run. No connection is
opened by the legacy code: the summary calls get scripted answers. Only the setup of the machine downloads packages.
The committed results were recorded with Node.js 24, ripgrep 14.1.0 and fd 9.0.0.
