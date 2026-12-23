# Proposal FX-26-1: what the contract of the engine should say about a takeover

**Status: accepted, all four points.** Applied by FX-26: the comments of `Recovery.Adopt` and `Lifecycle.Resume` in
`engine/api.go`, and the one of `Approvals.Approved` in `engine/lifecycle/lifecycle.go`. No signature changed, and the code
did already what the new sentences say. The page below is as it was proposed.

## 1. `Recovery.Adopt`: the order of its two duties

The clock of a dead copy also runs for runs that only have their place. The engine may start such a run only after that
clock was stopped, because the held time of a run that is already here cannot be taken from the dead copy any more. The
engine learns this from the call of `LeftOver`. To be added to the comment of `Adopt`:

> Before it calls Engine.LeftOver it ends the held time of the holder before for the runs that only have their place: from
> that call on, the engine starts them (FG42).

## 2. `Lifecycle.Resume`: it is also called after a takeover

The comment says "when a parked run has its place again". The copy that got the run back can die before it has used the yes
of a person. Then the next copy must learn of that yes, or the person is asked twice. The sentence would be:

> Resume is called when a run goes on whose conversation was read from the journal, before the next step: a parked run that
> has its place again, and a run that was taken over from another copy. The yes of a person comes in here (Run.Approve).
> After a takeover a yes counts only as often as its digest is not that of a call that got its result since the run parked
> last (GR667).

An implementation of `Resume` that does something once per park must therefore expect to be called again for the same park.

## 3. `lifecycle.Approvals.Approved`: the same answer twice

The comment says that "a yes that an earlier stretch of the run was given is not returned again". A takeover begins a new
stretch as well, so a source that takes this word by word returns nothing to the copy that takes over. Asked for:

> Approved returns the digests of the calls that a person said yes to since the run parked last. One digest is one yes for
> one call. It returns the same ones when it is asked again before the run parks once more: the copy that asked first may have
> died.

## 4. A yes while the run kept its place

`Engine.Approve` gives a yes to a run that waits with its place. It lives only in the memory of that copy. When the copy
dies, the next one asks `Approvals`, whose comment speaks only of a yes given "since the run parked". To be added there:

> That includes a yes that was given while the run waited with its place (Engine.Approve), and for a run that never parked
> every yes since it began.

The engine counts it already: `TestYesAfterTakeover`, the case "the next turn has one of its own".

## Who is affected

| Place | Change |
| --- | --- |
| `engine/api.go` | Two comments |
| `engine/lifecycle/lifecycle.go` (FX-25) | One comment |
| A platform with its own source of approvals | Keeps a yes until the run parks again or ends |
