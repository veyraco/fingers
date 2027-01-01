# Proposal FX-180-1: a withdrawn entry says that its step ended in silence

**Status: applied in the pull request of FX-180**, because the count of silences has to be read from the journal.
Contract file touched: `proto/veyra/fingers/journal/v1/journal.proto`, and
`journal/api.go` (the comment on `KindWithdrawn` only).

## What changed

`Withdrawn` has one more field, `silent`. The entry is also written for a step that ended in silence before any answer
had begun; such an entry has no tokens.

## Why

Three silent answers in a row of one step leave the model. A copy that takes the run over has to count the ones before
it, and the entry did not tell a silence from a break.

## Who is affected

A reader of the journal sees entry kind 14 also where no answer had begun, and the report of a run counts such a call of
the model, with no tokens. A stored entry without the field reads as a break. No number is reused.
