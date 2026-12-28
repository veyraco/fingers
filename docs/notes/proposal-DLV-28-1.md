# Proposal DLV-28-1: a run that grows above its approved size

**Status: applied** by [DLV-28](../built/DLV-28.md), to be confirmed.

## The question

A result may grow above the size that was approved for its order. The engine has to hear of it, stop without ending what
runs, wait for the answer of a person, and go on with either answer.

## What is added

| Contract | What |
| --- | --- |
| `core.ParkReason` | `ParkQuote` = 19, printed as `quote`. The order of such a run is `not released`, not `parked` |
| `journal.SignalSizeGrew` = 3 | Stored by the platform when the work grew. It has no body |
| `journal.SignalFinishSmaller` = 4 | Stored by the platform when a person keeps the approved size. Its body is the bound in the words of the platform, for example `5 files`, sealed like a message |
| The entry `steer` of the journal | Names signals of both kinds. The entry for kind 3 stands in front of the park entry and tells the model nothing |
| `conformance/texts/engine/finish_smaller.txt` | The one line the model reads |

## What a platform has to do

- Its run store takes the park reason 19, also in a check on the column when it has one.
- Its signal store takes the kinds 3 and 4.
- When the new size is approved it moves the order from `not released` to `queued` and resumes the run. When the person
  keeps the size it stores the signal of kind 4 first and then does the same.
- How long it waits for the answer is its own matter: the engine sets no due time.
- A copy that dies between the resume and the first entry of the run behind it parks the run for its quote again. A
  platform that has the answer already resumes it again.
