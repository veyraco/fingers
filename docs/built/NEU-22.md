# NEU-22: the pool of a route on the step wire, and three switches

For `dialect/v0.5.0`. Everything that `dialect/v0.4.0` exports is still there and means the same, and without the new
fields every byte on the wire and every request body is as before. The contracts changed as
[proposal-NEU-22-1](../notes/proposal-NEU-22-1.md) says.

## What was built

| Part | Where | Tested by |
| --- | --- | --- |
| Header `Veyra-Pool`, `Request.Pool` | `dialect/stepwire/api.go`, `codec.go` | `TestTheHeaderOfThePool`, `TestTheWireOfThePool` |
| `PoolRecord` in `Veyra-Error` of `route_moved`, at most 2 KiB | `dialect/stepwire/api.go`, `pool.go`, `codec.go` | `TestThePoolRecordKeepsItsBounds`, `TestEverySwitchTravels` |
| The wire of this release | `dialect/stepwire/testdata/v0.5.0.json`; the older files are unchanged | `TestTheWireOfThePool` |
| `ModelInPath`, `VersionInBody` | `dialect/api.go`, `dialect/anthropic/frame.go` | `TestFrameForAHostThatNamesTheModelInTheAddress` |
| `CostInUsage`, `Usage.CostUSDMicro`, `Usage.CostReported` | `dialect/api.go`, `dialect/openaichat/reader.go`, `usage_cost.go` | `TestTheCostOfTheProvider` (cut at every byte), `TestALaterCountKeepsTheCost` |
| `port.ErrRouteMoved.Pool`, `port.PoolRecord` | `port/model.go` | A field only; nothing fills it yet |

How it behaves is in [model-step.md](../architecture/model-step.md#the-pool-of-a-route).

A record with no `window` or no `max_output` (missing or 0) is left out: a window of 0 would read to the engine as "no
bound is known".

Red seen in CI before the code: run 51898592907 (the tests with the declarations only) and run 51900441364 (a record
without window or largest answer).

## What is missing

- **`stepclient` does not hand the record on.** The root module is built against the tag of `dialect` that `go.mod`
  requires. After `dialect/v0.5.0` is cut: raise that line, and let `stepclient.Error` fill `port.ErrRouteMoved.Pool`
  from `stepwire.Error.Pool`, with its test. Until then the engine goes on with the next model, as before.
- **The engine does not build for another pool.** It is a job of its own.
- **`ModelInPath` does nothing in `openai_chat`.** A host of that family that names the model in the address still gets
  it in the body too. `VersionInBody` does not take the header `anthropic-version` away, and the features of
  `anthropic-beta` stay a header. Whether a host needs another form is for the job that writes its adapter.
