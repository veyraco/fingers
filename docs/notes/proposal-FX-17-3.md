# Proposal FX-17-3: `Deps.Approve`

For the owner of the `toolcall` API in section 3.5.8 of the specification. The code is in `toolcall/toolcall.go`
(reviewer's proposal, recorder to confirm).

## Why the API needs it

`Run` returns `NeedApproval` at a call that a person has to allow (U18). After the yes the caller runs the remaining
calls again. The plan of the call still says `ApprovalAskPerson`, because the owner of the tool plans the same call the
same way, and the change rows of an earlier attempt still stand. So `Run` would ask again, without an end. Somebody has
to tell it that the person was asked.

## The signature

```go
// Approve records that a person approved planned calls of the run, by their digests (U18).
func (d *Deps) Approve(digests ...core.Digest)
```

The digest is `Planned.Plan.Digest` of the call that the verdict names. It covers the tool and the canonical arguments,
so a yes never covers a call with other arguments.

## What one yes means

- **One digest is one yes, and one yes covers one call.** It is used up when a call with that digest starts. Two equal
  calls on purpose, for example two equal payments in one answer, need two.
- In a group of reading calls the yeses are reserved in call order before the group starts. The first call without one
  gets the verdict `NeedApproval`; the calls before it run.
- A call that did not start keeps its yes: after a stop, or when `Check` refused it. The yes then stays for the next
  equal call of the run.
- A call that gets the result of an earlier attempt starts nothing and uses no yes.
- `Approve` counts. The caller calls it once for each yes of a person, and not again when the same yes is delivered
  twice.

## What the caller does after a takeover

The yeses are in `Deps` and are gone with the copy that held the run. The new copy makes a new `Deps`, and its keys
carry the new epoch. It reads from its own record which calls were approved and have not started, and calls `Approve`
for those before it calls `Run`. A call that may have started under an old key is settled first by the takeover rule
(FG59) and is not run again under a new key because of an old yes.

## If it is refused

The approvals have to become an input of `Run`, for example a list of approved keys, and `Deps` keeps none.
