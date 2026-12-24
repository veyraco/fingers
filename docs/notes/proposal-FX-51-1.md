# Proposal FX-51-1: two comments of the contracts that no longer say what is built

**Status: point 1 done by FX-51, point 2 open.** Asked by FX-51 ([built page](../built/FX-51.md)). Both points change words only.

## 1. `engine.Run.Flags` (`engine/api.go`)

**Done.** The comment said that the life cycle does not pass the flags of a run on yet. It does now, at every park and at every
end.

**Asked:** the words "the life cycle does not pass it on yet" go, and the sentence reads: "It is meant for the store at a park
and at an end, so that the order has it (FG51)."

## 2. `runstate.OrderRow.Failures` (`runstate/api.go`)

The comment says: "two equal ones after each other end the order (FG16)". The life cycle gives an order another attempt only
when **no** earlier attempt of the order failed in the same way, which is what it did before the failures stood in the order
row, and what FG16 says ("never after the same error"). The two readings differ for an order whose attempts failed with A, B
and A again: the comment would allow a fourth attempt, the life cycle does not.

**Asked:** the comment reads: "an attempt that fails like any earlier one of the order is the last (FG16)". If the other
reading is meant, the change is one line in `another` (`engine/lifecycle/fail.go`).

**Who is affected:** readers of the two comments. No stored or sent form changes.
