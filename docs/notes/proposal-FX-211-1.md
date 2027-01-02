# Proposal FX-211-1: three answers about the rights of a run

**Status: ordered with the job and applied by FX-211** ([FX-211.md](../built/FX-211.md)). One method and one new type of
`port/access.go`.

## What changes

`Access.StillAllowed(ctx, rc)` answers `(may port.Rights, reason string)` instead of `(ok bool, reason string)`. `Rights`
is `RightsNotKnown` (the zero value), `RightsAllowed` or `RightsRefused`.

## Why

A host that could not get an answer in time had to say no. The engine then parked the run for a person, and nothing but a
person ended that, although no right had been taken away.

## Who is affected

Every implementation of `port.Access`, and every program that calls the method itself. The change breaks them when they
are compiled. What a host must change:

- Where it returned `true`, it returns `port.RightsAllowed`.
- Where a record or an answer says that the run may not act, it returns `port.RightsRefused` with the reason.
- Where it does not know (what feeds it is blind, an answer did not come, its own bound is over, its context ended), it
  returns `port.RightsNotKnown`.
- It gives a run that parked with `core.ParkServiceDown` a place again at its due time, as it does for definitions that did
  not answer.

## Versions

The root module has no tag `vX.Y.Z` yet ([CONTRIBUTING.md](../../CONTRIBUTING.md), "Versions"). A consumer pins a commit of
`main` and meets the change only when it raises that pin.
