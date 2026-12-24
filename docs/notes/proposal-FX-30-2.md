# Proposal FX-30-2: the answer to a batch behind a gap

**Status: accepted, way A,** and applied by [FX-67](../built/FX-67.md). An answer whose number is not below that of the batch means
"stored". What follows is the page as it was decided on.

## The question

The batches of a mirrored session are numbered from 1 without a gap. What does the worker hear when a batch comes and the one
before it is not stored?

## What stood before

- `mirror` in `engine/external/loop.go` answers with the number of the last stored batch and with `errGap`. The error is not
  exported, so `server/rpc.go` cannot know it. The worker gets `internal`, the number is lost, and the copy logs one line for
  each try.
- The worker cannot tell the gap from a failure. A request without an answer is repeated, so it sends the same batch again and
  again.
- `MirrorSessionResponse.accepted_sequence` is "the highest batch number the engine has journalled". The worker in `fake`
  already reads a number below that of its batch as "not stored".

## The ways

| | What it means |
| --- | --- |
| A. A gap is no error | `mirror` answers with the stored number and without an error. The answer carries `accepted_sequence` below the number of the batch, and the worker sends the batch after that number, or says `dropped_before` when it no longer has it. No field is added |
| B. An exported error | `engine/api.go` gets `ErrGap`, and `server` gives it a code of its own. The number needs a detail of the error, because an error has no answer beside it |

## Recommendation

A. The field already means this, and one answer tells the worker all that it needs. The change is one line in
`engine/external/loop.go`, the comments of `ExternalRequests.MirrorSession` in `engine/api.go` and of `accepted_sequence`, the
kit in `conformance/kits/external`, which refuses a gap with an error today, and rule 5 of
[external-loop.md](../architecture/external-loop.md).
