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

The record is written after the end of the run, so that packing never holds the place. The run store does not note the
record afterwards, and it need not: GR666 ruled that there is no method for it, because the name of the object follows
from the organization and the run (`RecordKey`). What is missing is a way to find the ended runs whose journal was never
packed. A copy that dies between the end and the packing leaves such a journal, and it is never dropped.

**Asked:** how the ended runs whose journal was never packed are listed. The sweep of the engine can then call
`Lifecycle.Pack` for them. Until then such a journal stays, and `Pack` can be called for a run that somebody knows.

## 5. The deadline of a draft

The comment of `port.ProofResult.Deadline` says "when the wait ends (FG14); zero = the order's own deadline", for every
later proof. `waits` in `engine/lifecycle/finish.go` follows it for an outside event only. When the check names no time for
a draft, the order gets no due time: it waits until a person answers, and is never accepted silently. The deadline of the
order is meant for the work. If it counted for a draft, a person could lose the right to say no long before the seven days
of FG14 are over.

**Asked:** two things.

- The comment says what the code does: "set when State is ProofLater: when the wait ends (FG14). Zero: for an outside
  event the order's own deadline; for a draft no deadline, so it is never accepted silently." If zero is to mean the
  deadline of the order for a draft too, `waits` changes instead, and its test with it.
- Who supplies the seven days of FG14: the check, which then always names the time for a draft, or the platform, which
  sets the due time of an order that waits for the acceptance of a draft without one. Nobody does today.

## A small one in the engine

`noticeKind` in `engine/hooks.go` records the notice of a failed proof as `NOTICE_KIND_OTHER`, although
`NOTICE_KIND_PROOF_MISSING` exists. With a case for it the life cycle can count by kind instead of by the first line.
