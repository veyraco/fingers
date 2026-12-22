# Recorder of corpus B: providers, JSON, schema

`run.mjs` runs the frozen TypeScript code as an oracle and writes three folders of the port's corpus:
`dialect/`, `json/` and `schema/`. Their formats are described in the `README.md` next to the recorded files.

```sh
node legacy/ts/extract/dialect/run.mjs <output folder>
```

It needs the packages of `legacy/ts` (`npm ci --ignore-scripts`) and Node.js 22.19 or newer, and it runs only in the
`legacy-extract` workflow. That workflow and `legacy/ts/extract/run-all.sh` arrive with FX-03; until then the run cannot
be repeated from `main`. The recorder opens no connection: `fetch` is a stub, and the only key it uses is `test-key`.

| Path | Holds |
| --- | --- |
| `cases/` | The inputs, written by hand from the legacy tests. Every case names its source |
| `lib/` | The code that runs the legacy functions and writes the results |

The same inputs give the same bytes: no time, no random value, no version of the runner is recorded. At its end the
recorder compares its output with the files committed under `conformance/` and prints how many it reproduced.
It also names the committed `.json` files of the three folders that it did not record. `--check` makes a difference or
such a file an error.
