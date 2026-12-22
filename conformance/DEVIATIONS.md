# Deviations from the legacy behaviour

Fingers is ported from the frozen TypeScript tree under `legacy/ts/`. The rule of the port is: same formats,
same texts, same constants, same edge cases. This file lists every place where the Go engine or the Rust tools
differ from the legacy result **on purpose**. A difference that is not listed here is a bug.

- An entry has an id `DV-` plus two digits. Ids are never reused and never renumbered. A withdrawn entry keeps
  its id and says "withdrawn".
- A conformance scenario or vector names its entry in the field `deviation` (`conformance/FORMAT.md`). A test
  that finds a difference from the recorded legacy result without a named entry fails.
- Each entry says what the corpus files hold: the legacy result, or the engine's result.
- "Decision" cites decision codes of the design by number. Where no code exists the entry names the job that
  decided it.
- Paths under "Legacy" are below `legacy/ts/`.
- To add an entry, take the next free number, in the pull request that adds the first scenario that needs it.

| Id | Deviation | Decision |
| --- | --- | --- |
| [DV-01](#dv-01) | Reading calls run together, at most 10 at once; changing calls run alone, in call order | FG22, RC19 |
| [DV-02](#dv-02) | A stop is effective within 2 seconds, and nothing that costs money starts after it | FG54 |
| [DV-03](#dv-03) | The loop has limits: turns, repeated calls, a notice near a limit | FG47, FG45, WI43 |
| [DV-04](#dv-04) | All queued steering messages are delivered together | FX-06 |
| [DV-05](#dv-05) | A validation error names the failing paths and does not repeat the arguments | TS6 |
| [DV-06](#dv-06) | Search results are grouped by file | TS7 |
| [DV-07](#dv-07) | The server prompt has no documentation pointers and no environment hint | TS7 |
| [DV-08](#dv-08) | The compaction threshold comes from the model record | S-099, FG26, TS4 |
| [DV-09](#dv-09) | A model call is retried only before the first part of an answer | RC74 |
| [DV-10](#dv-10) | A failing hook or stream ends the run with an error; the run never hangs | FX-22 |
| [DV-11](#dv-11) | A failing listener during a tool update cannot fail the run's host | FX-22 |
| [DV-12](#dv-12) | After a failure the end event still carries the messages of the run | FX-22 |
| [DV-13](#dv-13) | A failing listener in a parallel batch does not abandon running tools | FX-22 |
| [DV-14](#dv-14) | The sub-agent transcript of managed RPC is not replayed | D4 |
| [DV-15](#dv-15) | Errors that are not a tool's own result reach the model as fixed texts | FX-17 |
| [DV-16](#dv-16) | An image is stored once and referenced; requests are unchanged | FX-06 |

---

## DV-01

**Reading calls run together, at most 10 at once; changing calls run alone, in call order.** Decision: FG22,
RC19.

- Legacy (`packages/agent/src/agent-loop.ts` 525-532, 592-660): all calls of one answer start together with no
  upper bound. If any called tool is marked `sequential`, the whole batch runs one call after the other.
- Engine: the calls of one answer are split, in call order, into groups. A group is either a maximal run of
  consecutive reading calls, or one changing call. Groups run one after the other. Inside a group of reading
  calls at most 10 run at the same time; the 11th starts when one finishes. A changing call starts after
  every earlier call of the answer has a result and finishes before a later call starts.
- Unchanged: every call is prepared (arguments, validation, the before-call hook) in call order before the
  first one starts; results are recorded in call order; the end event of a call comes when it finishes.
- A tool is "reading" or "changing" by its declared effect (`effect` in a scenario's tool list). A tool with
  no declared effect is changing.
- The limit 10 is a configuration default.
- Corpus: `conformance/loop/` holds the legacy result. A scenario deviates only if it has a changing call
  beside other calls in one answer, or more than 10 reading calls; such a scenario holds the engine's result
  and names this entry.

## DV-02

**A stop is effective within 2 seconds, and nothing that costs money starts after it.** Decision: FG54.

- Legacy (`packages/agent/src/agent-loop.ts` 646, 835; `packages/coding-agent/src/core/agent-session.ts`
  1005, 2657, 3340): a cancel is cooperative. The loop waits for a running tool without a time bound. After
  an aborted batch it reads the steering queue, prepares the next turn (a compaction can start here and call
  a model) and calls the model stream once more with a cancelled signal.
- Engine: within 2 seconds of a stop, every call without a result gets the result `loop/aborted.txt` as an
  error, whether or not its tool has returned; a late result of such a tool is dropped. After a stop no
  model call, no compaction and no summary call starts. Messages still in the steering or follow-up queue
  stay queued and are not written to the transcript.
- Unchanged: every tool call of the transcript has exactly one result; the run ends with the same end event.
- Corpus: scenarios with `"cancel": true` hold the engine's result where they differ and name this entry.
  The legacy fault F3 (a compaction after a cancel) is covered here.

## DV-03

**The loop has limits.** Decision: FG47, FG45, WI43.

- Legacy: no limit on turns, on repeated calls or on time (`packages/agent/src/agent-loop.ts` has none; the
  session layer adds a cost cap and managed run limits).
- Engine, all configuration defaults:
  - at most 200 turns in one run; the run then ends with a limit reason;
  - the same tool with the same arguments and the same result: the third time in a row the result carries a
    warning, the fifth time the run stops;
  - when a run reaches 80% of one of its limits, one message is added that tells the model so, once per
    limit.
- The texts of the warning and of the notice are new. They belong to the package that implements the limit
  (`toolcall`, `engine`) and are fixed by that package's tests.
- Corpus: legacy scenarios do not reach these limits. Scenarios that do are new, hold the engine's result and
  name this entry.

## DV-04

**All queued steering messages are delivered together.** Decision: FX-06 (no decision code).

- Legacy (`packages/agent/src/agent.ts` 166, 255; `packages/coding-agent/src/core/settings-defaults.ts` 6):
  the default mode is `one-at-a-time`: each poll of the steering queue takes one message, so n queued
  messages cause n model calls. The mode `all` exists and takes every queued message at once.
- Engine: a poll of the steering queue takes every queued message, in arrival order, and writes them before
  one model call. There is no mode.
- Unchanged: when the queue is polled (at the start, after each turn, once more after the next turn was
  prepared); steering comes before follow-ups; steering never interrupts a tool or an answer. Follow-up
  messages keep the legacy default: one per poll.
- Corpus: scenarios with two or more steering messages queued at one poll hold the engine's result and name
  this entry.

## DV-05

**A validation error names the failing paths and does not repeat the arguments.** Decision: TS6.

- Legacy (`packages/ai/src/utils/validation.ts` 64-66): the error is `loop/validation_failed.txt`, which ends
  with every received argument as indented JSON. A failed call with a large argument sends it all back.
- Engine: the error is the text of `loop/validation_failed.txt` up to and including `{{errors}}`, that is
  `Validation failed for tool "{{name}}":` , a line feed, and one `loop/validation_error_line.txt` per failing
  path joined by line feeds. Nothing follows.
- Unchanged: which paths fail, their order and each message (`conformance/schema/`).
- Corpus: `conformance/schema/` holds the legacy text. The test compares the engine's text with the legacy
  text cut before the two line feeds that precede `Received arguments:`.

## DV-06

**Search results are grouped by file.** Decision: TS7.

- Legacy (`packages/coding-agent/src/core/tools/grep.ts` 220-236): one line per match,
  `tools/grep/line_match.txt`, and one per context line, `tools/grep/line_context.txt`. Each line repeats the
  path.
- Engine: the grouped form. When a line's file differs from the file of the line before it (or it is the
  first line), one heading line with the path is written first. Then:

  ```text
  {{relative_path}}
    {{line_number}}: {{text}}
    {{line_number}}- {{text}}
  ```

  A match line is two spaces, the line number, a colon, a space, the text. A context line has a hyphen in
  place of the colon. Lines are joined by line feeds; there is no empty line between files. Example: the
  legacy form

  ```text
  src/a.go:10: func Open() {
  src/a.go-11- return nil
  src/b.go:3: // Open is used here
  ```

  becomes

  ```text
  src/a.go
    10: func Open() {
    11- return nil
  src/b.go
    3: // Open is used here
  ```

- Unchanged: which lines are found and their order; the match limit; the cut of long lines; the notices and
  their frame; "No matches found". The byte limit is applied to the form that is sent.
- The tool crate implements both forms. The line form is tested byte for byte against `conformance/tools/`,
  which holds the legacy result. The grouped form is tested with vectors that hold the engine's result and
  name this entry. Which form a call gets is chosen by the caller (`docs/port/MAP.md`, open point O-3).

## DV-07

**The server prompt has no documentation pointers and no environment hint.** Decision: TS7.

- Legacy (`packages/coding-agent/src/core/system-prompt.ts` 162-168;
  `packages/coding-agent/src/core/tools/bash.ts` 46, 285): the default prompt has a section `docs` with three
  paths of the installed command line, and the shell tool adds a rule about `FINGERS_*` environment
  variables.
- Engine: the prompt builder has two part lists over one builder. The **server** list has no section `docs`
  and no rule `tools/bash/guideline_environment.txt`: a sandbox has neither those files nor those variables.
  The **command-line** list keeps the rule where the variables are set, and keeps `docs` only when the three
  paths are configured (`docs/port/MAP.md`, open point O-2).
- Unchanged: every other section, the order of sections and rules, and all bytes of the kept texts.
- Corpus: `conformance/prompt/` holds the legacy result. The command-line list with the paths set must equal
  it; the server list is tested against the same vectors with the two parts removed.

## DV-08

**The compaction threshold comes from the model record.** Decision: S-099, FG26, TS4.

- Legacy (`packages/coding-agent/src/core/compaction/compaction.ts` 269;
  `packages/coding-agent/src/core/settings-defaults.ts` 10): a
  compaction starts when the estimate is above the context window minus 16,384 tokens, whatever the size of
  the window.
- Engine: the threshold is the one of the model record. A model record without one gives 75% of the window.
  In both cases the threshold is never above the window minus 16,384.
- Unchanged: where the cut falls for a given threshold, the 20,000 tokens kept, the split-turn rule and all
  prompt texts (`conformance/context/`, `conformance/texts/compaction/`).
- Corpus: cut-point vectors take the threshold as an input, so they hold the legacy result and need no entry.
  A vector that fixes *when* a compaction starts holds the engine's result and names this entry.

## DV-09

**A model call is retried only before the first part of an answer.** Decision: RC74.

- Legacy (`packages/ai/src/utils/retry.ts` 158-289;
  `packages/coding-agent/src/core/settings-defaults.ts` 17-25): a failed answer is
  classified by its error text and the whole model call is repeated, up to 3 times, starting at 2 seconds,
  also when part of the answer had already arrived.
- Engine: a call is repeated only if no part of an answer has arrived. Waits grow, are random, and end after
  at most 5 minutes in total. Once a part has arrived, a failure ends the answer as an error and the run
  follows its attempt rule.
- Unchanged: how an error is classified (overflow, retryable, not retryable): `conformance/dialect/`.
- Corpus: scenarios that fail before the first part hold the legacy event order. Scenarios that fail after it
  hold the engine's result and name this entry.

## DV-10

**A failing hook or stream ends the run with an error; the run never hangs.** Decision: FX-22 (legacy fault
F1).

- Legacy (`packages/agent/src/agent-loop.ts` 56-67, 96-106): the stream form of the loop has no failure
  path. If a hook or the stream function throws, the event stream never ends.
- Engine: the failure becomes the error of the current answer, the turn ends, and the run ends with its end
  event. A failure in one run never ends another run or the process.
- Corpus: the scenario holds the engine's result and names this entry.

## DV-11

**A failing listener during a tool update cannot fail the run's host.** Decision: FX-22 (legacy fault F2).

- Legacy (`packages/agent/src/agent-loop.ts` 841-846): the results of update listeners are collected and
  looked at only after the tool ends, so a listener that fails during a long tool is not handled, and the
  list grows with every update.
- Engine: an update is delivered or dropped at once and nothing is collected. A failure to deliver an update
  is recorded and does not change the tool's result. Updates after the tool's end are ignored (as legacy).
- Corpus: the scenario holds the engine's result and names this entry.

## DV-12

**After a failure the end event still carries the messages of the run.** Decision: FX-22 (legacy fault F4).

- Legacy (`packages/agent/src/agent.ts` 557): after an exception the end event lists only the failure
  message.
- Engine: the end event lists every message the run added, then the failure message.
- Corpus: the scenario holds the engine's result and names this entry.

## DV-13

**A failing listener in a parallel batch does not abandon running tools.** Decision: FX-22 (legacy fault F5).

- Legacy (`packages/agent/src/agent-loop.ts` 646; `packages/agent/src/agent.ts` 616): one failing listener
  ends the wait for the whole batch while other tools still run; their results are lost.
- Engine: every started call gets exactly one recorded result, either its own or `loop/aborted.txt`, before
  the run ends.
- Corpus: the scenario holds the engine's result and names this entry.

## DV-14

**The sub-agent transcript of managed RPC is not replayed.** Decision: D4.

- Legacy: `packages/coding-agent/test/fixtures/fingers-rpc/subagents.jsonl` records sub-agents that run as
  second sessions in the same process, each in its own git worktree.
- Engine: sub-agents in the process are not ported. The transcript is kept in `conformance/rpc/` as a
  record and is skipped by the replay test with this entry as the reason.

## DV-15

**Errors that are not a tool's own result reach the model as fixed texts.** Decision: FX-17.

- Legacy (`packages/agent/src/agent-loop.ts` 775, 853): the message of any thrown error becomes the text of
  the tool result. It can hold host names and paths of the machine that runs the loop.
- Engine: a result that a tool produced, error results included, passes unchanged (its texts are in
  `conformance/texts/tools/`). An error from anywhere else is replaced:
  - the tool's owner did not answer, or the connection to it failed:
    `Tool {{name}} failed: the tool service did not answer.`
  - anything else: `Tool {{name}} failed: internal error.`

  The original error goes to the run's records, never to the model.
- Corpus: legacy scenarios whose tool throws a plain error stand for "a result the tool produced" and hold
  the legacy result. Scenarios for the two cases above are new and name this entry.

## DV-16

**An image is stored once and referenced; requests are unchanged.** Decision: FX-06.

- Legacy (`packages/ai/src/types.ts` 447-451): an image block holds its bytes as base64 text inside the
  message, in memory and in the session file, for the life of the conversation.
- Engine: the transcript of a run holds an image as a reference (media type, size, SHA-256 of the bytes,
  locator); the bytes are stored once. A request carries the same base64 text as the legacy request would,
  at the same place, in every turn. `docs/port/MAP.md`, section 7, fixes the form.
- Unchanged: what the model receives; the session file, which keeps the legacy inline form.
- Corpus: request bodies in `conformance/dialect/` hold the legacy result and need no entry. A transcript in
  `expect.transcript` that holds an image is written in the reference form and names this entry.
