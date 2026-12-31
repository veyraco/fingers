# The engine repeats commands and takes out the lost time

A machine that the host may take back can go away with files that were not stored yet. The engine now runs the commands
that made them again and leaves the lost time out of the limits of the run.

## What was built

| What | Where |
| --- | --- |
| The calls to repeat, how two ends of a command differ, the note on the run | `engine/repeat.go` |
| The repeat, the two minutes of a silent sandbox, the notice | `engine/sandbox/repeat.go` |
| Lost time out of the held time of the order and of the run | `engine/check.go`, `engine/actor.go` |
| `StepRequest.Redo` on the steps that make good what was lost | `engine/step.go` |
| `spare_used` before the change row; a changing call of a script on a spare machine is refused | `engine/spare.go` |
| `Save` takes the position of the files | `port/sandbox.go`, `fake`, `conformance/kits/sandbox` |
| `Store.NoteSpare`, `Store.FaultSeconds`, `SpareRecord` | `runstate` |
| The two notices | `prompt/sections.go`, `conformance/texts/engine` |
| Why a sandbox is gone, and the words of a call that is written off | `port/sandbox.go`, `engine/sandbox/repeat.go`, `conformance/texts/engine` |

What the engine does is in [sandbox.md](../architecture/sandbox.md).

## How it is tested

- `engine/sandbox/repeat_test.go`, in the simulator: order and keys, no model call, another exit code, the three marked
  steps, a holder that dies in the middle, ten commands, five minutes, a command whose code called a tool, other output,
  a silent sandbox.
- `engine/sandbox/loss_test.go`: one more sending at most, a lost repeat, a lost sandbox that stays, a broken stream of a
  long command, a cut command that had called, the start of the lost time, names in the notice, a call that cannot be
  planned again, a lost sandbox that stays and that the hold timer notices, a given-up sandbox whose release got no answer.
- `engine/loss_test.go`: the cut door, one note for a run that stays, a script that acts outside from a spare machine, the
  lost time in the limit of a call.
- `engine/repeat_test.go`: lost time in the two time limits, the comparison of two ends.
- `runstate/storetest`: the record never goes down, is at most the held time and adds up over the attempts.

Seen failing in CI:

- run 52924111245: the four tests of a whole run (lost commands, another exit code, a holder that dies, an act that waits)
  while a lost call was planned without its origin, so that nothing ran again;
- run 52925714440, commit "PROOF(test)", taken back: the tests of the bench (ten commands and five minutes, a command
  that called a tool, other output, a silent sandbox), the lost time in the two limits, and the record that only grows;
- runs 52930504787 and 52931256718, a second commit "PROOF(test)", taken back: the tests of `engine/loss_test.go` (first
  run) and of `engine/sandbox/loss_test.go` (second run);
- run 52941116062: the test that only a taken machine is made good, before the cause of a loss was asked;
- run 52943545480: a script that acts outside from a spare machine and the lost time in the limit of a call, both with
  their fix taken back;
- run 52944240716: a call that cannot be planned again, with its fix taken back on the runner, and the next holder that
  ends a repeat, before a noted repeat counted as a taken machine;
- run 52951376705: a lost sandbox that stays and that the hold timer notices, and a given-up sandbox whose release got no
  answer (only these tests, by a temporary change of `ci/test.sh` that is taken back).

## What is not covered

- A command that ended and whose code only read through tools is not run again: no door is open for its code any more.
  FX-106 gives it the question `journal.MayRepeat` by a door for old keys.
- The adapter of the host has to fill `SandboxState.Cause` (SBX-54). Until it does, every cause is unknown and nothing
  is run again after a loss that the broker reports.
- A sandbox that an older holder gave back itself, and died before it noted a repeat, reads as closed: nothing is run
  again.
- After a repeat that ran commands and reached its end the model is told nothing. When there was nothing to run again,
  the notice about the replaced sandbox stays.
- A command is sent once more at most.
- Lost time is measured on the holder's steady clock; the store limits it to the held time. After a takeover, the time
  between the note of the repeat and the start of the repeat by the new holder is not counted.
- The recorded time of a command that only the journal knows is the time of its answer divided by its calls.
- The notices reach the model at the end of the turn and are lost when the holder dies before that.
- The share of failed attempts and the active time of the month are counted by the host, which has to subtract
  `FaultSeconds`.
- The journal has no line about the replaced machine: that needs a field in the journal schema and its generated code.
  FX-107 adds it.
- A durable run store has to keep the new columns and the broker has to keep the position.
