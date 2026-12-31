# Scripts of an agent: `script__run`

A model can write a short script that asks several tools and prints what it needs. The point is fewer model turns and less
text in the context. A script is not a way around anything: every question of it is a tool call of the run.

## Parts

| Part | What it does |
| --- | --- |
| `port.ScriptRunner` | Runs the code. It has no file, network or clock and asks no tool: it hands its questions out and gets answers back |
| `engine/script` | Drives the runner, keeps the limits on questions and answers, and makes the result of the call |
| `engine/script.go` | Runs each question as a tool call of the run, writes the journal, settles change rows |
| `toolcall` | `Deps.Script` runs a call of the kind `port.ToolPlan.Script` on the task of the run, as a group of its own; `Deps.Nested` is what the questions go through |
| `fake` | `Scripts`, a simulator of the runner |

The gateway grants `script__run` as any other tool and plans it with `ToolPlan.Script`. The plan of such a call changes
nothing and runs in no sandbox.

## What a question may do

A question is planned, checked and run by `toolcall` as a call of the model is: the grant of the run, the guards of the host,
the change row, the stop. In addition:

- the tool must be named in `tools` of the call;
- a sandbox tool is refused, and so is `script__run`;
- a question that needs a yes is asked for as a call of the model is: the run keeps its place for a while and then parks,
  and the yes counts for that call with those arguments, once;
- the reading calls of one step run at most ten at once, changes run one after the other.

The journal has an entry `script_calls` with every question before a change goes out, and one with each result. A question
without a result whose later plan says more than its entry (that it changes something, or that it is counted) gets a second
entry under its number, and the later one holds.

## Limits

200 questions for each script (the 201st is refused and reaches no tool), and limits on code, input, answers, printed text,
error text, CPU, memory and wall time. The numbers are on one page:
[limits and clocks](limits-and-clock.md#scripts-of-an-agent).

## Wall time

The wall time is 5 minutes for all runs of a script together. The time that a question waits for a yes does not count.
The journal keeps the time used so far with each entry, so a takeover does not give it again. `Start`, `Next` and `Answer` of the runner each run in a task of their own and
are awaited until the deadline at the longest, so a runner that hangs or panics does not hold or end the run. A question
that would start after the deadline is refused and reaches no tool.

## Hooks

`CallHook` stands around each question, with its arguments, origin and id, and around the call of `script__run` itself.

## Asking the run to end

A question cannot end the run. When a hook refuses a question with `EndRun`, or the result of a question (from its tool or
from `CallHook.After`) carries `EndRun`, the script gets the refusal or the result without that wish: it goes on, and so does
the run. Only the call of `script__run` itself can ask the run to end, as every call can: a hook that refuses it with
`EndRun`, or an `After` that sets `EndRun` on its result. The run then ends when every result of the answer asks for it.

## Trust

The result is content from outside when one answer was, and it carries the private mark and the hosts of everything that the
script read (TL28). What it prints gets no more trust than that.

## Replay

A script that goes on after a crash, a park, a drain or a long wait is run again from its first line. The one exception is
a script with a lost result (see [Stops and takeovers](#stops-and-takeovers)).

- The journal entry of its questions keeps the start values (clock, seed of the random numbers, locale, time zone), so
  every run of it starts with the same ones.
- A question that has a result gets that result and reaches no tool. A question that was asked and got none is asked again
  under its number, so the owner of the tool sees the same key and can answer it once.
- Answers are given in the order of the questions. A question that differs from the one asked before at its place, or an end
  before all of them were asked, ends the script with an error result, and nothing of that step reaches a tool. The engine
  counts it (`Stats.ScriptsDiverged`).
- The limits on questions, answers and wall time hold for all runs together.
- A runner gives the place back with `port.ErrScriptGaveBack` (a drain). The engine also throws the instance away when the
  answers of a step take longer than 10 seconds. A script that gets no further after 10 restarts in a row ends.

## Stops and takeovers

A stop ends the script before its next question. A script whose holder ended in the middle is run again by the next
holder (see Replay), after the rows of its changes are settled. A change that was made and whose result is not in the
journal gets it then, so it counts, the run waits for what it placed, and the replay is answered with it. A change that
is only planned and whose question has no result is asked again by the replay. In the same epoch its row stays planned
and runs under the same key, also when it may have been sent, because a run that parked by its row alone has no park
entry: the owner gives the first result then. In a new epoch the row of a change that was never sent (its question
stands in no entry, or the run parked after it) is refused and the replay has a new key. A park entry shows that only
when the run did not park by its row alone before in that epoch: then the owner is asked. For the same reason a park or
an unwritable journal in the middle of a step refuses no row, because a refused row closes its key for good. An
unwritable journal also gives the call of `script__run` no result, so it is replayed when the run goes on. A row that
the replay never asks again is closed when the call of `script__run` has its result. When such a change may have been
sent, its owner is asked first: a change that was made counts and its result is written to the journal, and when nobody
can say and making it again could harm, the run parks behind the result of the call and a person is asked. The run
parks and a person is asked when nobody knows whether a change was made. It does the same when the row says that the
change was made, no result is stored and the owner does not know the key any more: the change counts, its result stands
in the journal as unknown, and it is never answered with an empty success, which would pass over a sub-job that it
placed. A person can answer that the run goes on without that result ([ownership.md](ownership.md)). Such a script is
**not** run again: its code cannot know that the change was made, and a call that it repeats would make it a second
time (FG33). The result of `script__run` says that the script was interrupted, which change it was and that what it
returned is lost, and the model decides what follows.
