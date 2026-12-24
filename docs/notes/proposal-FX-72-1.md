# Proposal FX-72-1: the contracts know which attempt a payment of the job tree belongs to

**Status: accepted** with the ruling on FG58 that asked for it, and applied by [FX-72](../built/FX-72.md). Fields and one method are
added; nothing that is stored or sent changes its form.

## The question

A call that moves money waits for a person while a payment of an earlier attempt is not repeated (FG58). An order above can place the
work of its first attempt anew, as another sub-job. The contracts gave the engine the change rows of one order, and nothing said
which attempt of the order above placed a sub-job. So the new sub-job paid again and nobody was asked.

## What is added

| Contract | What | Why |
| --- | --- | --- |
| `core` | `PlacedRun`, `RunLine`, `MaxRunLine`, `RunLine.SameAttempt` | One pure function says which runs work in the same attempt. The store, the engine and a host use the same type |
| `port/run.go` | `RunContext.Line` | The line of the own run, built once like the rest. Empty means not known, and then a person is asked |
| `runstate/api.go` | `OrderRow.ParentRun` | The fact itself: the run that placed a sub-job |
| `runstate/api.go` | `Store.PaymentsOfTree`, `TreePayment` | One read, only for an answer that holds a payment |
| `runstate/rules.go` | `CheckPlace`, `LineOf`, `ChangeRow.MayBePayment` | The rules that every store has to keep, as pure functions |

## Who is affected

- **A platform's own store** implements one more method and keeps one more column. What it must hold stands in the comments of
  `PaymentsOfTree` and `CheckPlace`, and under "Rollout" on the page of FX-72.
- **Whoever takes a sub-job in** gives the placing run, from the handle of the caller. A sub-job without it is refused.
- **Orders and rows from before** have no placing run. Their line is empty, and their payments count as those of another attempt.
