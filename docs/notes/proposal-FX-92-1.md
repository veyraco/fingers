# Proposal FX-92-1: the open entry of a restart says that a part was lost

## What changes

All by addition. No method of `runstate.Store` is new, and no field is removed or changes its meaning.

- The open entry of the journal gets the field `lost_part` (8), and the record of a run keeps it.
- `journal.LostPart` says whether an accepted open entry carries the mark and no close entry follows.

## Why

An end of an attempt whose journal lost entries takes an open entry and a close entry. A copy can die between the two, or
the journal can refuse the second. The open entry is then the last entry and newer than the one that the row of the run
names, so the position no longer shows the loss, and the run would go on from the shortened journal.

The row cannot hold the mark without a new method of the store or a change of the meaning of a field. The open entry is
written by the same restart, is confirmed before anything relies on it, and every later holder reads it.

## Who is affected

A journal or a record from before has no mark. It is judged as before the field: by what is left and by what the row
names.

The job applies the change itself, in the same pull request.
