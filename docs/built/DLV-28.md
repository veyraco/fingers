# DLV-28: the engine stops at SizeGrew and waits for its quote

## What was built

| Part | Where |
| --- | --- |
| The signals `SizeGrew` and `FinishSmaller` and the park reason `quote` | `journal/api.go`, `core/enums.go`, [proposal DLV-28-1](../notes/proposal-DLV-28-1.md) |
| The stop: the call that runs ends, no further call and no model try starts | `engine/check.go` (`sort`, `granted`) |
| The entry in front of the park, the park, and the order as `not released` | `engine/actor.go` (`settle`), `engine/check.go` (`recordGrown`), `engine/lifecycle/lifecycle.go`, `engine/hooks.go` |
| What a copy that takes the run up reads from the journal | `engine/convert.go` (`history`), `engine/actor.go` (`catchUp`) |
| The line for finishing smaller, in the loop of the engine, in a loop outside and in the session file | `prompt/sections.go`, `engine/external.go`, `session/journal.go` |

## Rules

- The question is raised once in the life of a run. Every later `SizeGrew` is nothing.
- The row does not count the signal as applied before the journal names it.
- A run parks again for its quote when a copy died in front of the park entry, or behind it and in front of the row. A
  run whose row noted the park entry, or a later one, waited for its answer and has it, also when its copy died before
  it wrote that the run went on. A row that noted less parks the run: then nobody was asked, and nothing is spent. An
  entry that says the run went on changes nothing about that: the park entry may have landed while its copy never
  learned it.
- A run that still owes the question parks for it as soon as it is taken up, in front of an emergency stop, of a lost
  access and of a change of which nobody knows the outcome: another park would move the row behind the park entry. Only
  a stop goes first.
- An entry that only says that the run grew tells the model nothing: an answer in front of it is looked at again.

## How it is tested

- `engine/grow_test.go`: the park during a call, a second and a third signal, place and sandbox, both answers, the
  conversation read back from the journal, a takeover after the answer, a copy that dies in front of the park entry, one
  that dies behind the resume, a proof that fails while the signal comes, and the reading of the journal for each state
  of the question. A park entry that lands while the copy is never told so: the copy dies behind the resume, an
  emergency stop holds at the resume, or another copy takes the run over under an emergency stop.
- `prompt/sections_test.go`: the line.

## Red side

CI run 52316413240 ran the tests with a commit in which the engine ignored that a run grew, taken back by the next
commit. `TestARunThatGrowsWaitsForItsQuote` (both answers), `TestTheQuestionAboutTheSizeSurvivesATakeover` and
`TestACopyDiesInFrontOfThePark` failed: the run ended instead of parking.

CI run 52323516795 ran the tests for a copy that dies behind the resume and for a proof that fails while the signal
comes, in front of their fix. `TestACopyDiesBehindTheResume` (two parks for a quote),
`TestTheProofIsAskedAgainBehindTheQuote` (a second model request) and `TestTheSizeInTheJournal` failed.

CI run 52328931435 ran the tests for a quote that nobody was asked about, in front of their fix. All three cases of
`TestAQuoteThatNobodyWasAskedAbout` failed (the run went on, or parked for the emergency stop), and
`TestTheSizeInTheJournal` failed.

## Not covered

- A run that delivers without another step after the signal does not park. A platform looks at the size of a delivery.
- Calls of the same answer that had not started when the signal came run after either answer, before the model reads the
  line.
- The export of the run record does not call the resume after this park an approval.
- The line in a loop outside and in the session file has no test of its own.
