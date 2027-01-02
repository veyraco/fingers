# Proposal FX-214-1: the yeses of a run carry their end and outlive a service that was away

**Status: ordered with the job and applied by FX-214** ([FX-214.md](../built/FX-214.md)). One new type in `port/yes.go`, and
comments in `port/access.go` and `engine/api.go`.

## What changes

- New type `port.Yes{Digest, Until}`: a yes to one planned call, and when it ends. The zero time says that it has no end.
- `lifecycle.Approvals.Approved` returns `[]port.Yes` instead of `[]core.Digest`.
- `Approved` gives the yes of a person again after a park with `core.ParkServiceDown`. Every other park ends the yeses from before
  it, as it did until now.
- The runs of the engine are an `engine.YesRun`, with `ApproveUntil` beside `Approve`. `engine.Run` keeps its methods.
- `engine.Lifecycle.Resume` and `engine.Engine.Approve` say the same in their comments. No signature of them changes.

## Why

A person who said yes was asked a second time because a service was away when the call was about to start. People who are asked
twice for one thing learn to say yes without reading. And an engine that is handed a digest alone cannot see that the yes
came to its end while the service was away.

## Who is affected

Every implementation of `lifecycle.Approvals`. The change breaks it when it is compiled. What a host must change:

- It returns each yes with its digest and its end.
- It keeps the yeses of people over a park with `core.ParkServiceDown`, used or not. A host that does not is still safe: the
  person is asked again.
- It leaves out its own yes to a call that it held, and asks its rule again when the call waits again.
- It returns no yes from before any other park. That was the rule before, and a second call could pass where it is broken.
- It runs the kit `conformance/kits/approvals` against its list.

## Versions

The root module has no tag `vX.Y.Z` yet ([CONTRIBUTING.md](../../CONTRIBUTING.md), "Versions"). A consumer pins a commit of
`main` and meets the change only when it raises that pin.
