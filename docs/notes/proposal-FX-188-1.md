# Proposal FX-188-1: the row of an order says that its size is 0

**Status: applied** by [FX-188](../built/FX-188.md), to be confirmed. One field is added to `runstate.OrderRow`; nothing
that is stored or sent by the engine changes its form.

## The question

Set-up work that names no check has nothing to prove, and waited for a proof all the same. It may be done by its answer only
when its size is 0, and the row of an order did not say what size it has. The life cycle cannot ask anybody else: a copy
that takes a run over has to come to the same end from the row.

## What changes

`OrderRow.SizeZero`, a boolean. Whoever places the order sets it and never changes it.

| Way | For | Against |
| --- | --- | --- |
| A number, the size itself | Says more | The engine has no other use for it, and 0, the value of a host that does not fill it, would open the way |
| **A boolean that says "the size is 0"** | A host that does not set it keeps the old behaviour: the order waits | Says nothing else |

The second way is built.

## Who is affected

A store of the run state keeps the field with the order and hands it back with the row. A store that does not do this keeps
working: its set-up orders without a check wait, as before.
