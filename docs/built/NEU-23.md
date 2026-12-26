# NEU-23: the engine goes on in the pool of route_moved

A `route_moved` with a pool record no longer sends the run to the next model of its list. The run keeps the pair of its
manifest and builds for that pool. The contracts changed as [proposal-NEU-23-1](../notes/proposal-NEU-23-1.md) says.

## What was built

| Part | Where | Tested by |
| --- | --- | --- |
| Keep the pair, build for the family of the pool, leave out reasoning of the other family | `engine/moved.go`, `engine/step.go`, `prompt/builder.go` | `TestRouteMovedBuildsForTheNewPool` |
| The third move of a step is a busy provider | `engine/moved.go` | `TestThreeMovesAreBusy` |
| Without a usable record, the next model as before | `engine/step.go` | `TestNextModel`, `TestPoolOfAnUnknownFamily` |
| The pool in the request, the journal and the manifest | `port/`, `engine/convert.go`, `engine/actor.go`, `journal/` | `TestRouteMovedBuildsForTheNewPool`, `TestManifestPoolBuildsTheFirstStep`, `TestManifestKeepsThePoolRecord` |
| Limits only go down; records are bounded and kept per organization; a run that is taken up | `engine/moved.go` | `TestInPool`, `TestPoolsAreBoundedAndOfOneOrganization`, `TestResumePool`, `TestParkedRunGoesOnInItsPool`, `TestResumePoolOfAPairThatIsNotFound` |
| A compaction follows a moved route | `engine/compact/control/` | `TestProviderStaysAway`, case "route moved to another pool" |
| A moved route of the cheaper summary model is followed; at the third move the own model writes the summary | `engine/compact/control/compact.go` | `TestTheCheaperModelIsRefused`, case "route moved to another pool" |
| `stepclient` hands the record on; the root module uses `dialect/v0.5.0` | `stepclient/pool.go`, `go.mod` | `TestThePoolRecordIsHandedOn` |

How it behaves is in [model-step.md](../architecture/model-step.md#the-pool-of-a-route).

Red seen in CI before the code: run 51902839050 (`TestRouteMovedBuildsForTheNewPool`, `TestThreeMovesAreBusy`,
`TestThePoolRecordIsHandedOn`).

Red seen in CI for the changes of the review: run 51906087780 (`TestParkedRunGoesOnInItsPool` with the pool of an answer not
read from the journal, `TestResumePoolOfAPairThatIsNotFound`, `TestTheCheaperModelIsRefused` case "route moved to another
pool").

## What is not covered

- The hop that sends `StepRequest.Pool` as `Veyra-Pool` is not in this repository.
- Taking up a run in its pool is tested in the simulator with the same copy, not with a second one.
- The two open points of the proposal page.
