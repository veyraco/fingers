# Proposal FX-29-1: what the external loop adds to the contracts

**Status: open.** The code works without the changes. Each one removes a workaround or states a rule where it belongs.

| # | Contract | Change | Without it |
| --- | --- | --- | --- |
| 1 | `engine/api.go` | `ExternalRun` moves into the contract, and the methods of `ExternalLoopServer` take it in place of `Run` | It stands in `engine/external.go`, and the server finds it by a type assertion |
| 2 | `engine/api.go` | `Engine.ExternalToolCall`, `Engine.MirrorSession`, `Engine.EndExternalLoop` and `ErrNoLoop` are named as the entry points of the service | They are methods outside the contract |
| 3 | `port/external.go` | An error value `ErrLoopRuns`: what `Start` returns when the loop of the run is running | `external.New` gets a function that knows the error of the host |
| 4 | `port/external.go` | `ExternalStart.Sequence`, the number of the last mirrored batch | A batch may hold several entries, so a resumed worker cannot count on `len(Resume)`. It learns the number from the answer to its first batch |
| 5 | `port/external.go` | A method that asks whether the loop runs, without starting it | A run with an uncovered change waits up to 15 minutes for a word of a loop that may be gone |
| 6 | `proto`: `MirrorSession` | The last `external_call_id` that the batch knows the result of | The engine relies on rule 3 of the worker (docs/architecture/external-loop.md) |
| 7 | `conformance/texts` | A text for a loop that goes on although nobody said anything | The prompt of such a start is the order once more |

## Recommendation

Accept 1 to 4 and 7. Decide 5 and 6 together with the first real worker: they are cheap to add there and hard to judge
before.
