# Proposal FX-110-1: the question about the rights of a run may wait

**Status: ordered with the job and applied by FX-110** ([FX-110.md](../built/FX-110.md)). One method of `port/access.go`.

## What changes

`Access.StillAllowed(rc RunContext)` becomes `Access.StillAllowed(ctx context.Context, rc RunContext)`. The answer stays
the same pair, `(ok bool, reason string)`.

## Why

A host that has to ask again about a change of rights had two choices: answer from what it held, or block a call that
nothing could end. With a context it may wait, and the engine ends the wait with a stop, a lost lease or a hand-over.

## Who is affected

Every implementation of `port.Access`, and every program that calls the method itself. The change breaks them when they
are compiled; none of them goes on with another behavior without a change of its own code.

## Versions

The root module has no tag `vX.Y.Z` yet ([CONTRIBUTING.md](../../CONTRIBUTING.md), "Versions"). A consumer pins a commit of
`main` and meets the change only when it raises that pin. `ci/breaking.sh` compares `proto/`, not the Go API, so no check of
this repository would report the break to a consumer.
