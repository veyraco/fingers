# Proposal FX-174-1: a step record marks a step that was repeated

**Status: accepted and built** ([FX-177](../built/FX-177.md)), with a journal entry for the totals. Contract files
touched: `port/records.go`, `proto/veyra/fingers/journal/v1/journal.proto`.

## The gap

An answer that breaks in the middle is withdrawn and the step is asked again. The last hop counts what the broken step
used, and the command line counts it too. The engine writes no `port.StepRecord` for it and does not add it to the totals
of the attempt, and no stored record says that a step was repeated. Only `port.StepRequest.Try` and the events of the
command line say so.

## The change

- `port.StepRecord` gets `Repeated bool`: the model call of this record broke and the step was asked again.
- The engine writes a record of the type `StepTurn` for a withdrawn answer with `Repeated` set, its tokens and
  `Estimated` as the stream left them, and no tool call. The record of the answer that counts has `Repeated` unset.
- A reader of step records that counts turns leaves out the repeated ones.

## Left open

Whether the totals of the attempt count the broken tokens too. They are read back from the journal, which holds nothing of
a withdrawn answer, so this needs a journal entry or a field of one, and is a proposal of its own if it is wanted.
