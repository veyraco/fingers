# Proposal FX-29-1: what the external loop adds to the contracts

**Status: ruled, and applied by FX-29 (#58).** All seven points were accepted, some with changes. The ruling goes further than
the proposal: a start of the loop is an entry of the journal before it is a request, and has an id.
[docs/architecture/external-loop.md](../architecture/external-loop.md) states the result.

| # | Contract | Asked for | Ruled |
| --- | --- | --- | --- |
| 1 | `engine/api.go` | `ExternalRun` moves into the contract, and the methods of `ExternalLoopServer` take it in place of `Run` | Accepted |
| 2 | `engine/api.go` | The three entry points of the service and `ErrNoLoop` are named | Accepted: `ExternalRequests`, `ErrNoLoop`, and with them `ErrOldStart` |
| 3 | `port/external.go` | An error of `Start` that says that a loop runs | Changed: starts have ids. The start that runs is no error, and an older one gets `ErrOldStart` |
| 4 | `port/external.go` | `ExternalStart.Sequence`, the number of the last mirrored batch | Accepted, beside `ExternalStart.ID` |
| 5 | `port/external.go` | A method that asks whether the loop runs, without starting it | Accepted: `Running` returns the id of the loop that runs |
| 6 | `proto`: `MirrorSession` | The last `external_call_id` that the batch knows the result of | Changed: the batch names the calls whose results it does **not** hold, `open_call_ids`. The three requests have `start_id` |
| 7 | `conformance/texts` | A text for a loop that goes on although nobody said anything | Accepted: `engine/loop_continues.txt` |

New with the ruling: the entry kind `loop_start` (12) in `journal.proto`.
