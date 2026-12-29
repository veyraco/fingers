# Proposal FX-97-1: the comment of `BeginRun`, and a request to close an order

**Status: accepted and applied by FX-98** ([FX-98.md](../built/FX-98.md)). Three points about `runstate/api.go`.

## 1. The comment of `Store.BeginRun`

It says only that an interval opens when none is open. A store has to do more, as `runstate/mem` does now
([ownership.md](../architecture/ownership.md), "Held time"). The comment should read:

> BeginRun moves a run from placed to running. In that move an open interval that the present holder did not begin since it
> took the shard (CrashClosed) ends at its own start, with core.IntervalCrash, and one of the holder opens. On a run that
> is running it closes none (CrashInterval does that); it opens one when none is open (PauseInterval).

## 2. A person's request to close an order

**The question.** A person asks to stop an order. The run fails by itself before it has read the signal, and `EndRun`
puts the order back into the queue, so another attempt runs although nobody wants it and it costs money. A request that
arrives between two attempts finds no run to signal.

**What stands today.** The run store knows one standing request to close: `OrderRow.PlacerEnded`, for a sub-job whose
placing run has ended. `OrderRow.CloseWith` closes such an order where it would be tried again. A person's request has no
word: `OrderRow` holds no cause to close it for, and `NoteSignal` counts signals without saying which of them are stops.

**Recommendation.** A change of its own, with these parts:

- `OrderRow` gets the cause and the detail of a standing request to close.
- `CloseWith` closes an order with such a request where it would stay in the queue. Done stays done, and an order that
  waits for proof stays as it is.
- The platform side gets one step that stops an order: it signals the run that lives, or closes an order that has none.
- A person who sends an order back to work takes an older request away.

Until then a platform that keeps such a request applies it itself, in the transaction of its `EndRun`.

**Who is affected.** Every implementation of `runstate.Store`, and the platform that takes the requests in.

## 3. The comment of `Store.NoteSandboxSeconds`

It says that the call adds the time. `runstate/mem` adds at most the held time of the run less what is noted already,
because the call names no sandbox and a repeat cannot be told apart. The comment should say so.
