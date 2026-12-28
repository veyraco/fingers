# Proposal FX-90-1: the end of a run hands over its numbers

## What changes

All by addition. No method of `runstate.Store` is new, and no field is removed or changes its meaning.

- `runstate.EndInput` gets `Totals`, `ModelUse`, `ToolUse`, `Limit` and `Failure`, with the types and the closed lists
  behind them.
- The close entry of the journal gets the fields `report` (10), `limit` (11) and `failure` (12), and the record of a run
  keeps them.

## Why

A platform reports what a run did and why it ended. The row of a run and the fingerprint of its failure do not say which
models and tools were used, which limit ended it, or what kind of error did. The journal holds it, and only the engine
reads the journal, so the engine counts it and hands it over in the step that ends the run.

## Who is affected

A store of a platform compiles unchanged and may keep the new fields. A journal or a record that was written before has
none of them, and an end that reads it says that they are not known.

The job applies the change itself, in the same pull request.
