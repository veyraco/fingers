# Proposal FX-12-1: a point that can fail, in `core`

**Status: proposed, not applied.** Contract file touched: `core/clock.go` (or a new file of `core`). Written by
FX-12; nothing in this pull request changes `core`.

## What is missing

`core.Runtime.Point(name)` returns nothing. The simulator can kill, freeze or delay a task there, but it cannot make
the place fail. The failure model asks for exactly that: a store write that is dropped, a renewal that is refused, a
stream that breaks (FG30). Today a fake that wants to fail on the simulator's order has two ways, and both are poor:

- import `sim/kernel` and call `kernel.PointErr(rt, name)`, which makes a package under simulation depend on the
  simulator;
- write the type assertion `rt.(interface{ PointErr(name string) error })` by hand in every such package.

## The change

Add to `core`, beside `EntropySource`, which has the same shape (an optional ability of a `Runtime`):

```go
// FailPoint is implemented by a Runtime whose points can be made to fail (FG30). The
// simulated runtime returns the failure a scenario set for the point; the real one has
// no such method.
type FailPoint interface {
	// PointErr is Point for a place that can fail. It returns a non-nil error when
	// the place is to fail now.
	PointErr(name string) error
}

// PointErr marks a named place that can fail: on a Runtime that is a FailPoint it
// returns that runtime's answer, on any other it calls Point and returns nil.
func PointErr(rt Runtime, name string) error
```

`sim/kernel` already has the method on its runtime; `kernel.PointErr` then becomes a call of `core.PointErr` and
stays for scenarios.

## Why in `core`

The real runtime must stay a no-op at a point, and code under simulation must not import the simulator. The
function is three lines, has no state and reads no clock, so it fits the rule that `core` imports only the standard
library.

## Who is affected

- `core`: one interface and one function added; nothing changes for existing code.
- `fake/`, `journal/mem`, `runstate/mem` and later the engine: they may call `core.PointErr` where a write can be
  dropped. Nothing has to change until a scenario wants such a fault.
- `sim/kernel`: one function body.

## Until it is ruled

Scenarios use `kernel.PointErr`. A package that must not import `sim/kernel` uses the type assertion above.
