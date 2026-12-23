# Proposal FX-25-1: what the contracts do not carry for the end of a run

**Status: open.** Asked by FX-25 ([built page](../built/FX-25.md)). Nothing here is applied. The points are independent
of each other.

## 1. The close entry says how the order ends

`proto/veyra/fingers/journal/v1`, message `Close`, has the outcome, the id of the evidence and the totals. The state write
that follows it needs more. When a copy dies between the two, the next one repeats the write from the entry and loses:

| Missing | What happens without it |
| --- | --- |
| The state of the order after the end | An attempt that failed and was to be followed by another one closes the order as not finished |
| The digest of the evidence | The evidence is stored without it |
| The time until which the proof is awaited, and what happens then | A deadline that the check named is lost; a draft then waits until a person answers |

**Asked:** the fields `order_state`, `evidence_digest`, `due_at` and `due_kind`. They are additions, so old entries stay
readable; without `order_state` the reading of today holds.

## 2. A place for the reason of the last failure

FG16 and W63 forbid another attempt after the same error. `runstate` keeps no error of an ended attempt.

**Asked:** a field `failure_fingerprint` in `runstate.EndInput` and on the order row, written with the end of the run. The
interface `Failures` of `engine/lifecycle` then goes away, and its default, no third attempt, with it.

In the same place: the name and the parameters of the check (`port.DoneRule`) are not on the order row either. A field for
them would replace the interface `DoneRules`.

## 3. A tool can say that the run waits for another order

FG49 parks the parent while a sub-job runs. The reason `core.ParkSubJob` exists, but neither `port.ToolResult` nor
`port.ToolStatus` can ask for it, and the engine asks nobody else.

**Asked:** one field of `port.ToolResult`, such as `WaitFor core.OrderID`. When a result has it, the engine writes the
results of the turn and parks with `core.ParkSubJob`. The end of that order wakes the run, as an approval does.

## 4. Ended runs that were not packed

`runstate.EndInput.PackedRef` is written with the end of a run, but the record is written after the end, so that packing
never holds the place. Nothing notes afterwards that a run was packed, and nothing lists the ended runs that were not. A
copy that dies between the two leaves a journal that is never dropped.

**Asked:** a method of `runstate.Store` that notes the packed record of an ended run, and one that lists the ended runs
without one, by shard. The sweep of the engine can then call `Lifecycle.Pack` for them.

## A small one in the engine

`noticeKind` in `engine/hooks.go` records the notice of a failed proof as `NOTICE_KIND_OTHER`, although
`NOTICE_KIND_PROOF_MISSING` exists. With a case for it the life cycle can count by kind instead of by the first line.
