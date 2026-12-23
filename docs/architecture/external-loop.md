# The external loop

**Status: built** (FX-29), except for the tool calls of scripts in a sandbox. Code: [`engine/external`](../../engine/external/doc.go)
and [`engine/external.go`](../../engine/external.go). Decisions: FG8, RC82.

Some model connections can be used only through a vendor's own SDK, which brings its own loop. A worker outside the
engine then runs that loop, with the SDK's tools switched off. `core.LoopKind` says which loop a run uses.

The order of the prompt, the fixed prefix, compaction, broken answers and the neutral transcript are the SDK's matter on
this path (FG17, FG19, FG20, FG26, FG31, FG46). Everything else is as for any run: one actor holds it, its changes have
rows, its limits hold, and the journal is what counts.

## Who does what

| The engine (`engine/external.go`) | The server (`engine/external`) | The worker |
| --- | --- | --- |
| Plans and runs a call, writes the rows and the journal, applies limits, access and the emergency stop, asks for the proof | Starts and stops the loop, answers its requests, decides what the end of a loop means | Runs the SDK loop, sends its calls, mirrors its session |

The worker makes three requests: `ExternalToolCall`, `MirrorSession`, `EndExternalLoop`. Each goes into the mailbox of the
run, and the run's own task answers it. So a run still has one writer.

## A tool call

- Every call is a turn of the journal: an `answer` entry with the call and no count of tokens, then its results. Calls
  that wait at the same moment share one turn. The limit of turns counts these turns, so a loop with calls in parallel
  can reach it no later than its own `maxTurns`.
- The `external_call_id` stands in the journal. A repeated request gets the first result, also from the next holder, and
  whatever its arguments are.
- The answer says `stop` when a limit was reached, the run was stopped or parks, a batch of the session was lost, or a
  person sent a message (below). The loop then has 10 seconds for its last batch and its end.
  Until a new loop runs, every other call is answered with an aborted result and `stop`, also one that waited already.
- A notice that the engine or a hook has for the model during a call is written behind the last result of its turn, and a
  repeated request gets it again. One that comes at the end of a turn, such as that of a new sandbox, waits for the results
  of the next. One that comes while no loop runs stands in the prompt of the next start, and in the
  journal in the next `answer` entry: there the life cycle counts how often a failed proof sent the run back.
- Notices about a limit that is near are the only ones that are not given on this path.

## The mirrored session

Batches of the SDK's session are `sdk` entries of the journal, numbered from 1 without a gap. The engine never reads what
is in them. A repeated batch is acknowledged, one behind a gap is refused.

A stored batch covers every result before it, and the journal has no place to say otherwise. So a new batch that comes while
a call waits or runs counts as lost: nobody can say whether it knows the change.

**A lost batch** ends the attempt after the tool that runs. What came behind the hole is not stored. The life cycle
decides about the next attempt, whose session is new; the change rows keep it from making a change again (FG58).

**An uncovered change** is one that was made after the last batch. A loop that is started again from the mirrored
entries does not know of it and would ask for it again under another id, and FG58 looks only at the rows of other
attempts. So a loop is started again in the same attempt only when no change is uncovered. Otherwise the attempt ends.

## When a side goes away

| What happens | What the run does |
| --- | --- |
| The copy dies or hands the shard over | The loop goes on at its worker, which repeats its request until the next holder answers. That holder asks for the loop by starting it; the worker says that it runs. Calls without a result run first, in whatever order they are repeated; they get an aborted result only when a new loop was started, or when a start without a clear answer may have started one |
| The same, with an uncovered change | The next holder does not start the loop. It waits for a word of it, at most 15 minutes, and then ends the attempt |
| The worker dies | After 5 minutes without a request the loop is started again from the mirrored entries, or, with an uncovered change, the attempt ends after 15 minutes |
| The answer to a start is lost, or the copy dies right after it | The worker says that a loop runs. After an end that is the new loop when a start had no clear answer, when a call or a batch waits, or at the third such answer without a repeated end. If the old end is reported after all, it is acknowledged and the loop is started again |
| The worker does not hear `Stop` | It is told again for 10 seconds, and at least twice; then the run goes on to its end |
| The run parks, for example for a yes | The loop is stopped. When the run has its place again, the loop starts from the mirrored entries, and the open call runs when it is asked for again |

A message of a person cannot reach a loop that runs. The next call without an uncovered change is answered with `stop`,
and the loop starts again with the message as its prompt.

## What the worker has to keep

1. Ids of calls are unique within the run, over all starts of its loop.
2. A request without an answer is repeated until it has one or the loop is stopped. `ErrNoLoop` and `ErrLost` are no answers:
   the next holder may still be reading the journal. When a loop has got nothing else for 15 minutes, the worker ends it
   without a report and frees its place. The run has then ended, or its engine counts the loop as gone as well.
3. Batches are sent one at a time and never while a call waits for its answer or runs. A batch behind a result holds
   everything up to that result. A batch that breaks this rule counts as lost and ends the attempt.
4. After `stop` the loop ends: it waits for the answers to the calls it has sent, which come at once, mirrors what it still
   has and reports its end. No loop reports its end before it has mirrored what it did.
5. `Start` for a loop that runs changes nothing and says so. A loop runs until its end was acknowledged.
6. The SDK's own tools stay off.

## The connection

The loop uses the first model of the manifest and never another one. `Definitions.Stopped` is asked before every start and
every call, so the off switch of a provider acts at the next call. No connection of a subscription may be opened before
that switch, and the one-step move to an API key, work on the host's side (MT14).

## Not built

Tool calls of a script in the sandbox are to come in through the same request, at most 200 for each script. They are
refused with `engine.ErrNotBuilt` until the journal has a form for them:
[proposal FX-29-2](../notes/proposal-FX-29-2.md).
