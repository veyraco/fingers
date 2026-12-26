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
- it has no yes. A question that waits for a person is not run, its row is refused and the script ends;
- the reading calls of one step run at most ten at once, changes run one after the other.

The journal has an entry `script_calls` with every question before a change goes out, and one with each result.

## Limits

200 questions for each script (the 201st is refused and reaches no tool), and limits on code, input, answers, printed text,
error text, CPU, memory and wall time. The numbers are on one page:
[limits and clocks](limits-and-clock.md#scripts-of-an-agent).

## Wall time

The deadline is set when the script starts. `Start`, `Next` and `Answer` of the runner each run in a task of their own and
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

## Stops and takeovers

A stop ends the script before its next question. A script whose holder ended in the middle is not run again: the model is told
that it was interrupted, and the rows of its changes are settled. A change that was made and whose result is not in the
journal gets it then, so it counts and the run waits for what it placed. The run parks and a person is asked when nobody
knows whether a change was made. It does the same when the row says that the change was made, no result is stored and the
owner does not know the key any more: the change counts, its result stands in the journal as unknown, and it is never
answered with an empty success, which would pass over a sub-job that it placed. A person can answer that the run goes on
without that result ([ownership.md](ownership.md)); the result of `script__run` then also says which change it was and that
what it returned is lost.
