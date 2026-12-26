# Proposal NEU-22-1: a route that moves to another pool

**What changes.** One model can be served by several pools of providers, and an operator can move a route from one pool
to another while runs are going. So that a run can go on with the same model:

| Contract | Change |
| --- | --- |
| `dialect/stepwire/api.go` | The request header `Veyra-Pool` and `Request.Pool`; `Error.Pool` with the type `PoolRecord`; the bound `MaxPoolErrorBytes`; the text of `route_moved` |
| `dialect/api.go` | The switches `ModelInPath`, `VersionInBody` and `CostInUsage`; `Usage.CostUSDMicro` and `Usage.CostReported` |
| `port/model.go` | `ErrRouteMoved.Pool` with the type `PoolRecord` |

The text of the code becomes: "The run may no longer use this route. With a pool record: the same model, built again for
that pool. Without: the next model of the list."

**Why.** Without the record the only way on is another model, which changes what the user gets and loses the reasoning of
the answers before.

**Who is affected.** Everything is additive: an older reader passes over the header, the record and the switches, and a
caller that sends no `Veyra-Pool` sends the same bytes as before. A hop must have the new release before a connection
sets one of the three switches. The engine uses the record only after `stepclient` hands it on, which needs the next tag
of `dialect` in `go.mod`.
