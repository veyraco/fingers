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

200 questions for each turn and script (the 201st is refused and reaches no tool), 64 KiB of code and of input, 256 KiB for one
answer and 4 MiB for all, 64 KiB of printed text, of which the model sees 16 KiB, 5 minutes of wall time. CPU (1 s) and memory
(64 MiB) are the runner's to keep.

## Trust

The result is content from outside when one answer was, and it carries the private mark and the hosts of everything that the
script read (TL28). What it prints gets no more trust than that.

## Stops and takeovers

A stop ends the script before its next question. A script whose holder ended in the middle is not run again: the model is told
that it was interrupted, and the rows of its changes are settled, or the run parks when nobody knows whether a change was made.
