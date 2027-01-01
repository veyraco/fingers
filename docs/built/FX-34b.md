# FX-34, part 2: the conformance kit for a worker of the external loop

**The external loop has been removed since ([FX-142](FX-142.md)). This page is the record of what was built then; links to its files lead nowhere.**

## What was built

| File | Holds |
| --- | --- |
| [`conformance/kits/external/external.go`](../../conformance/kits/external/external.go) | `Subject`, `Run`, and the two sides that the kit plays: `Engine` and `Model` |
| [`conformance/kits/external/engine.go`](../../conformance/kits/external/engine.go) | The engine of the kit: it answers the requests of a worker and checks each one when it comes |
| [`conformance/kits/external/cases.go`](../../conformance/kits/external/cases.go) | Twenty-four cases for the eight rules of [external-loop.md](../architecture/external-loop.md), "What the worker has to keep" |
| [`conformance/README.md`](../../conformance/README.md) | How another program runs it |

The subject is a worker: a program that runs the loop of a vendor's SDK and asks the engine for its tools and its session. The form
is that of [part 1](FX-34.md): `Run` returns a report and fails no test, and what was skipped is said with the reason.

## Decisions

- **The kit plays the model as well as the engine.** Nothing else could make a loop call two tools at once or go on after a stop. It
  also makes visible what a session holds, without reading an entry: when the next loop goes on from the stored entries, the
  model has to be shown every result that the batches said to hold. And the tools that the model is offered show whether the
  SDK's own tools are off (rule 8).
- **The model answers from what it is shown.** The turn is the one behind the last turn in the conversation. So a loop that goes on from
  a session goes on in the script too, and one that has lost a turn is asked for it again, with the same ids of the calls.
- **Two kinds of checks.** What holds for every request is checked in every case (`engine.go`): the start, the ids of the calls, the
  numbers of the batches, the names of the open calls, nothing after the end. The case plays the situation. A finding of the first
  kind names its own rule in the text, because the rule of the case can be another one.
- **The requests are the messages of `engine.proto`.** `engine.ErrNoLoop` and `engine.ErrLost` have twins in the kit, because a kit does
  not import the engine. How the service tells them to a worker is not settled yet; the subject translates.
- **Only the last start is served**, as in the engine.
- **The 15 minutes can be shorter in a test**, and the report then says that they were not looked at. A real clock would need more than an
  hour.
- **A crash and a batch that gets lost inside the worker** cannot be made from outside. The subject may offer both; the two cases are
  skipped without.
- **All time and all tasks come from `core.Runtime`.**

Where the rules leave something open, the kit asks only for what they surely say:

| Situation | What the kit accepts | What it refuses |
| --- | --- | --- |
| Batches | One for each turn, one after each result, or a single one before the end | Two at a time; one that says nothing about a call without a result |
| Two calls in one turn | At the same moment, or one after the other | |
| The engine is silent | Any pause between two tries, as long as the loop is there after two thirds of its time | A loop that is gone after nine tenths of the time, or still there after thirteen tenths |
| After `Stop` | A last batch, a report of the end, or neither | A tool call, a question to the model |
| After `ErrOldStart` | One request at a time, so that no other one waits | Another request, a call or a batch, that still waits for its answer |
| After a later start was taken | | Anything from the older loop, and a call of it that still waits |
| A batch that the engine answers with a lower number than its own | The batch after that number again, with the same entries, or `dropped_before` in the next one | Going on as if it were stored; the batch behind a gap once more; a batch sent again that does not name a call whose result came since |
| After an answer with `stop` | A batch that names calls whose results the SDK did not take in | No batch at all; an end while a call that was sent never got its answer, also when the worker gave it up; an outcome other than "stopped"; more than 10 s |
| A loop that has failed | An end without a batch | |
| `Running` for a run that never had a loop | Nothing, or an error | An id |
| `Running` after the worker lost its memory | An error; nothing, when nothing comes from the loop any more; the id, when something comes | |
| `Stop` for a start that is not the one that runs | An error or none | Ending the loop that runs |

A request that was under way when the loop had to end is not counted for 1 s.

## Numbers

| Number | Value | Where | Why |
| --- | --- | --- | --- |
| How long the kit watches that nothing comes any more | 10 s, guess | `quiet` in `cases.go` | Ten times the pause of a usual repeat |
| Time for a request that was under way | 1 s, guess | `grace` in `engine.go` | A network |
| Time to end after `stop` | 10 s | `endFor` in `cases.go` | The engine waits as long, see [external-loop.md](../architecture/external-loop.md) |
| Rounds of several copies of a start, and copies | 8 and 3 | `cases.go` | Enough for the fault in the tests. A pass is no proof against a race |
| Time without an answer until a loop is given up | 15 min | `GiveUpAfter` | Rule 2 |
| The shortest such time that a subject may have | 30 s, guess | `LeastGiveUp` | The kit holds an answer back for up to 20 s |
| How long the request that gets `ErrOldStart` is held back | 2 s, guess | `beside` in `cases.go` | Another call or a batch can come beside it |

On a real clock the kit takes about three minutes and six times `GiveUp`, and what the worker itself needs. This is worked out from the
clock of the simulator: before `nobodyAnswers` had the batch, the last case began after 1 h 11 min 48 s with 15 minutes, and after
5 min 5 s with 30 seconds (run 51251838605). The batch adds 1.3 times `GiveUp` and 10 s.

## How it is tested

Fast tests in the job `test`.

| Rule | Test |
| --- | --- |
| A small worker that keeps the contract passes, on 20 seeds of the simulator | `TestGoodWorkerPasses` |
| Eight other ways to keep it pass too: the kit asks for nothing that the contract leaves open | `TestOtherGoodWorkersPass` |
| The kit works with real tasks and a clock that jumps | `TestGoodWorkerPassesOnRealTasks` |
| 69 workers with one fault each fail, and the case that is there for the fault finds it; every case finds at least one | `TestBrokenWorkersFail` |
| A kit whose context has ended stops every loop that it started | `TestCancelledKitLeavesNoLoop` |
| What does not apply is skipped, also the 15 minutes, and a subject that cannot be tested is not OK | `TestWhatDoesNotApplyIsSkipped`, `TestUnusableSubject` |
| A subject that offers to lose a batch or its memory and cannot is told so | `TestSubjectThatCannotFail` |

The red side, on commits that were taken back:

- Run 51249672368 took parts of the kit out, each for one repetition of the tests that need it.
  - No finding was noted: none of the pairs of a fault and its case, 66 at that time, was found, and `TestSubjectThatCannotFail` failed.
  - No loop was stopped at the end of a case: seven loops went on in `TestCancelledKitLeavesNoLoop`.
  - The subject was not looked at, and the short time not told: `TestUnusableSubject` and `TestWhatDoesNotApplyIsSkipped` failed.
  - The kit asked for four things that the contract leaves open: all workers of `TestOtherGoodWorkersPass`, six at that time, failed.
  - Every case noted a finding: `TestGoodWorkerPasses` and `TestGoodWorkerPassesOnRealTasks` failed.

  Beside that the tests ran with the whole kit and passed, and a list showed that every check of the kit had found something.
- Run 51247532085 was an earlier form of it, with ten faults less. There the case "a batch beside a call" did not find the worker that names no calls,
  because the second call could come after the batch. The case now holds the first answer back.
- Run 51251838605 had the tests of three repairs without the repairs.
  - The worker that gives up its other calls when an answer says `stop` passed, because the kit asked only whether a request was still open
    when the end was reported. It now asks whether each call of the loop got its answer.
  - The worker that repeats a batch for ever passed, because "nobody answers any more" left only a call and the end without an answer.
  - A good worker failed that gives an error for a `Stop` of a start that has not come yet. The contract leaves that open.

## Not covered

- **Rule 7, "a worker that cannot reach the machine that may have the loop gives an error".** The kit sees one worker and no machines behind
  it. A worker of several machines needs a test of its own that cuts one off.
- **Rule 8, beyond the tools that the model is offered.** What an SDK does by itself, for example at its start, is not seen.
- **What the entries of a batch hold.** They are opaque. The kit knows that a batch sent again with the same entries cannot hold a
  result that came after it was sent first, and asks for the name of that call (rule 5). It compares with the first sending: when a
  result came between the making of a batch and its first sending, and the batch does not name that call, only the next loop shows it.
- **Whether a batch that the worker calls lost was lost**, and whether an entry of a session holds more or less than the words the kit
  looks for.
- **The end of a run at the engine** while a loop runs: the worker sees only that nobody answers, and that case is there.
- **Tool calls of scripts in a sandbox**: [proposal FX-29-2](../notes/proposal-FX-29-2.md) is open.
- **The connection of a loop and the switch of a provider**: that is the matter of the host.
- **No real worker** has run the kit yet.

## For other jobs

- **Done in FX-30**, which gave each of the three a code: one status code each for `ErrOldStart`, `ErrNoLoop` and `ErrLost`. Rules 2 and 3
  depend on telling them apart, and the kit does not import the server, so the subject translates.
- `fake.External` keeps the contract only as far as the tests of the engine need it. It gives a request up after 1 minute instead of 15,
  reports that end, and sends no batch between a `stop` and its report. It is no subject for this kit, because its loop is a script and
  asks no model, and it stays as it is.
