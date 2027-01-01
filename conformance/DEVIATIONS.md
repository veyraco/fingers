# Deviations from the legacy behaviour

Fingers is ported from a TypeScript program that began as the PI coding agent, version 1.6.0. Its source left this
repository with FX-36; what it did is recorded in this folder. The rule of the port is: same formats, same texts, same constants, same edge cases. This file lists every place where the Go engine or the Rust tools
differ from the legacy result **on purpose**. A difference that is not listed here is a bug.

- An entry has an id `DV-` plus two digits. Ids are never reused and never renumbered. A withdrawn entry keeps
  its id and says "withdrawn".
- A conformance scenario or vector names its entry in the field `deviation` (`conformance/FORMAT.md`). A test
  that finds a difference from the recorded legacy result without a named entry fails.
- Each entry says what the corpus files hold: the legacy result, or the engine's result.
- "Decision" cites decision codes of the design by number. Where no code exists the entry names the job that
  decided it.
- Paths under "Legacy" are files of PI v1.6.0 (https://github.com/earendil-works/pi). The line numbers are those of the
  copy that Fingers was ported from. They equal the lines of v1.6.0 only for a file that
  [`docs/notes/legacy-references.md`](../docs/notes/legacy-references.md) calls "same". Behaviour that PI does not have is
  named by the corpus file that recorded it.
- **Ids are reserved, and this file has one writer per wave of work** (GR632). Two jobs that run at the same
  time cannot both take "the next free number", and two appended entries collide. So each job has a range,
  listed below, and only the job named as the writer edits this file. A job that needs an entry which is not
  here writes the whole entry, under an id of its range, as a page `docs/notes/proposal-<job id>-<n>.md` in
  its own pull request. It may name the id in new vectors outside `conformance/loop/`; a scenario of that
  folder waits, because its test wants the entry present. The entries that are accepted are entered here
  together, after the jobs are merged. An id that was not used stays unused.

| Ids | Reserved for |
| --- | --- |
| DV-17 to DV-29 | FX-09, the writer of this file in its wave (DV-17 to DV-22 are written) |
| DV-30 to DV-33 | FX-13 |
| DV-34 to DV-37 | FX-14 |
| DV-38 to DV-41 | FX-17 |
| DV-42 to DV-45 | FX-18 |
| DV-46 to DV-49 | FX-19 |
| DV-50 to DV-53 | FX-20 |
| DV-54 to DV-57 | FX-16 |
| DV-58, DV-59, DV-60, DV-61 | FX-10, FX-11, FX-12, FX-15, one each in that order |
| DV-62 to DV-66 | FX-23 |
| DV-67 | FX-47 |
| DV-68 to DV-72 | FX-31 |
| DV-73 | FX-31b |
| DV-74 | FX-134 |
| DV-75 | FX-136 |
| DV-76 | FX-135 |

DV-23 to DV-29, DV-41, DV-43 to DV-45, DV-47 to DV-49 and DV-55 to DV-61 were not used and stay unused (GR666). A
later range starts at DV-77, in the same way.

| Id | Deviation | Decision |
| --- | --- | --- |
| [DV-01](#dv-01) | Reading calls run together, at most 10 at once; changing calls run alone, in call order | FG22, RC19, GR615, GR664 |
| [DV-02](#dv-02) | A stop is effective within 2 seconds, and nothing that costs money starts after it | FG54 |
| [DV-03](#dv-03) | The loop has limits: turns, repeated calls, a notice near a limit | FG47, FG45, WI43 |
| [DV-04](#dv-04) | All queued steering messages are delivered together | GR616 |
| [DV-05](#dv-05) | A validation error names the failing paths and does not repeat the arguments | TS6 |
| [DV-06](#dv-06) | Search results are grouped by file | TS7, GR618 |
| [DV-07](#dv-07) | The server prompt has no documentation pointers and no environment hint | TS7 |
| [DV-08](#dv-08) | The compaction threshold comes from the model record | S-099, FG26, TS4, GR617, GR659 |
| [DV-09](#dv-09) | A model call that failed is repeated with a bounded wait, and a broken answer is thrown away | RC74, FG31 |
| [DV-10](#dv-10) | A failing hook or stream ends the run with an error; the run never hangs | FX-22 |
| [DV-11](#dv-11) | A failing listener during a tool update cannot fail the run's host | FX-22 |
| [DV-12](#dv-12) | After a failure the end event still carries the messages of the run | FX-22 |
| [DV-13](#dv-13) | A failing listener in a parallel batch does not abandon running tools | FX-22 |
| [DV-14](#dv-14) | The sub-agent transcript of managed RPC is not replayed | D4 |
| [DV-15](#dv-15) | Errors that are not a tool's own result reach the model as fixed texts | FX-17, GR619 |
| [DV-16](#dv-16) | An image is stored once per run and referenced; requests are unchanged | FX-06, GR620 |
| [DV-17](#dv-17) | A tool call that the answer did not finish is never handed on | FG31, GR621 |
| [DV-18](#dv-18) | Two faults of the legacy stream reader are not ported | GR621 |
| [DV-19](#dv-19) | The token estimate counts bytes with a learned factor, per organization and model | FG21, GR608 |
| [DV-20](#dv-20) | A tool call always has an upper time limit | GR618, GR663 |
| [DV-21](#dv-21) | The arguments of a tool call have a largest size | GR612, FX-17 |
| [DV-22](#dv-22) | A before-call check never changes the arguments | GR615 |
| [DV-30](#dv-30) | A signature of reasoning that arrives without a text is kept | FX-13, GR643 |
| [DV-31](#dv-31) | The moving cache marks of `openai_chat` keep the provider's default lifetime | FG18, WI36, FX-13, GR644 |
| [DV-32](#dv-32) | The family `openai_chat` has no branch on a provider's name | FX-13, GR644 |
| [DV-33](#dv-33) | A stop reason of the provider is a stop, not an error | FX-13, FX-14, GR645 |
| [DV-34](#dv-34) | The moving cache marks keep the provider's default lifetime | FG18, WI36, FX-14, GR646 |
| [DV-35](#dv-35) | A user message is always a list of blocks | FG18, FG19, FX-14, GR647 |
| [DV-36](#dv-36) | A thinking budget is part of the largest output, never added to it | FP2, FX-14, GR648 |
| [DV-37](#dv-37) | An unexpected fault of the provider inside a stream is one to repeat | RC74, FX-14, GR646 |
| [DV-38](#dv-38) | Arguments that have no canonical form are refused, and an error about arguments does not repeat them | GR612, GR615, FX-17, GR653 |
| [DV-39](#dv-39) | A pattern that Go cannot express is not checked, and formats beyond ASCII are checked loosely | FX-17, GR653 |
| [DV-40](#dv-40) | The schema check has limits and one reading for every schema | GR615, FX-17, GR653 |
| [DV-42](#dv-42) | The diff of a very large edit is not always the shortest | FX-18, GR654 |
| [DV-46](#dv-46) | A session made from a run's journal names what the journal does not hold | FX-19, GR658 |
| [DV-50](#dv-50) | A repeated read is known by the hash of the file, and by its arguments | FX-20, GR660 |
| [DV-51](#dv-51) | Long output is trimmed for every tool, by lines and by bytes, and only when the whole of it can be fetched | FX-20, GR660 |
| [DV-52](#dv-52) | The cut sees only what the model sees | FG26, FG31, GR660 |
| [DV-53](#dv-53) | An answer without text is no summary | FG26, GR660 |
| [DV-54](#dv-54) | A system change for a provider without system messages in a conversation arrives as a notice | FG18, FX-16, GR650 |
| [DV-62](#dv-62) | A picture is sent as it is, or not at all | GR681, GR682, `docs/port/MAP.md` section 7 point 6 |
| [DV-63](#dv-63) | A BMP is not sent | GR681 |
| [DV-64](#dv-64) | A command sees only a fixed list of variables | GR681 |
| [DV-65](#dv-65) | A search depends on the project alone, and its answer has one order | GR681, `docs/port/MAP.md` section 3.6 |
| [DV-66](#dv-66) | `edit` refuses a file that is not UTF-8 | GR678, GR684 |
| [DV-67](#dv-67) | A `write` or `edit` that has begun to replace its file is not cancelled | GR663, GR685 |
| [DV-68](#dv-68) | Managed RPC does the commands one after the other, and what waits is bounded | D4, FX-31 |
| [DV-69](#dv-69) | After a limit no command of managed RPC makes a model work, and nobody is asked about a call | D4, FX-31 |
| [DV-70](#dv-70) | Managed RPC refuses, or asks about, what two readers could understand differently | D4, FX-31 |
| [DV-71](#dv-71) | Forks and checkpoints need a session that stands still, and an import has no memory of another run | D4, FX-31 |
| [DV-72](#dv-72) | What managed RPC tells its caller | D4, FX-31 |
| [DV-73](#dv-73) | What the program `fingers` leaves out or does in another way | D4, GR615, FX-31b; ruled 2026-12-25 |
| [DV-74](#dv-74) | `grep`, `find` and `ls` have a cursor, and texts say the next step | FX-134; ruled 2027-01-01 |
| [DV-75](#dv-75) | A stopped command ends with everything it started, and a sandbox can set limits | FX-136; ruled 2027-01-01 |
| [DV-76](#dv-76) | A loose match of `edit` replaces only the place it found | FX-135; ruled 2027-01-01 |

---

## DV-01

**Reading calls run together, at most 10 at once; changing calls run alone, in call order.** Decision: FG22,
RC19, GR615, GR664.

- Legacy (`packages/agent/src/agent-loop.ts` 525-532, 592-660): all calls of one answer start together with no
  upper bound. If any called tool is marked `sequential`, the whole batch runs one call after the other.
- Engine: the calls of one answer are split, in call order, into groups. A group is either a maximal run of
  consecutive reading calls, or one changing call. Groups run one after the other. Inside a group of reading
  calls at most 10 run at the same time; the 11th starts when one finishes. A changing call starts after
  every earlier call of the answer has a result and finishes before a later call starts.
- What the legacy code calls preparing a call is two steps in the engine:
  - **Planning**, for every call of the answer, in call order, before the first call starts and before the
    answer is written to the journal: the repair of the arguments (`docs/port/MAP.md`, row `toolcall`),
    coercion, validation, the size caps (DV-21), the plan of the tool's owner, the key and the digest. A call
    that fails here gets its error result in its place in the order; it is never started.
  - **The check before the start**, per group, in call order, when the turn of the group has come: the stop,
    the lease, the before-call hook, then the approval. For a group of reading calls every call of the group
    is checked before the first of them starts; a changing call is checked after every earlier call of the
    answer has its result. A stop is asked for before each check, directly after it, and once more before the
    first call of the group starts; after a stop no further call is checked or started. A stop that arrives
    while a call is checked wins over a refusal, also when the refusal is the text of a hook that failed; the
    legacy code kept the text of such a failure. A call that the check refuses is not
    started and gets the refusal as its error result; when it is a changing call, its record is settled as
    refused. The other calls of the group run. The check never changes the arguments (DV-22).
- The legacy code prepares all calls of a batch that runs together before the first one starts, and in a
  batch that runs in order it prepares a call only after the call before it ended. The engine therefore knows
  the validation error of a later call earlier than the legacy code does. The results and their order are the
  same.
- Unchanged: results are recorded in call order; the end event of a call comes when it finishes.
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
- The texts of the warning and of the notice are new. They are data files under `conformance/texts/engine/`:
  - `engine/repeat_warning.txt` is appended to the result of the call, after two line feeds. `{{count}}` is
    the number of the call in the row (3 by default), `{{stop}}` the number at which the run stops (5).
  - `engine/limit_notice.txt` is the text of the added message. `{{limit}}` is `turn`, `time`, `token` or
    `budget`; `{{percent}}` is the configured share, 80 by default.
- Corpus: legacy scenarios do not reach these limits. Scenarios that do are new, hold the engine's result and
  name this entry.

## DV-04

**All queued steering messages are delivered together.** Decision: GR616.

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

**Search results are grouped by file.** Decision: TS7, GR618.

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
  name this entry.
- Which form a call gets is the request field `searchForm` of the tool host (`tools/PROTOCOL.md`): `grouped`
  or `lines`. An absent field means grouped. The engine and the command line leave the field out; the tests
  of the line form send `lines`.

## DV-07

**The server prompt has no documentation pointers and no environment hint.** Decision: TS7.

- Legacy (`packages/coding-agent/src/core/system-prompt.ts` 162-168;
  `packages/coding-agent/src/core/tools/bash.ts` 46, 285): the default prompt has a section `docs` with three
  paths of the installed command line, and the shell tool adds a rule about `FINGERS_*` environment
  variables.
- Engine: the prompt builder has two part lists over one builder. The **server** list has no section `docs`
  and no rule `tools/bash/guideline_environment.txt`: a sandbox has neither those files nor those variables.
  The **command-line** list keeps the rule where the variables are set, and keeps `docs` only when the three
  paths are configured. There are no default paths (GR620).
- Unchanged: every other section, the order of sections and rules, and all bytes of the kept texts.
- Corpus: `conformance/prompt/` holds the legacy result. The command-line list with the paths set must equal
  it; the server list is tested against the same vectors with the two parts removed.

## DV-08

**The compaction threshold comes from the model record.** Decision: S-099, FG26, TS4, GR617, GR659.

- Legacy (`packages/coding-agent/src/core/compaction/compaction.ts` 269;
  `packages/coding-agent/src/core/settings-defaults.ts` 10): a
  compaction starts when the estimate is above the context window minus 16,384 tokens, whatever the size of
  the window.
- Engine: the threshold is the one of the model record. A model record without one gives 75% of the window.
  In both cases the threshold is never above the window minus a reserve, and the reserve is the smaller of
  16,384 tokens and a quarter of the window. For a window of 65,536 tokens or more the cap is the window
  minus 16,384, as legacy; a smaller window keeps three quarters of itself, so that a small model does not
  compact all the time.
- A compaction keeps 20,000 tokens word for word, or 40% of the threshold when that is less. The number differs
  from the legacy one below a threshold of 50,000 tokens only.
- Unchanged: where the cut falls for a given threshold and number of tokens kept, the split-turn rule and all
  prompt texts (`conformance/context/`, `conformance/texts/compaction/`).
- Corpus: cut-point vectors take the threshold as an input, so they hold the legacy result and need no entry.
  A vector that fixes *when* a compaction starts holds the engine's result and names this entry.

## DV-09

**A model call that failed is repeated with a bounded wait, and a broken answer is thrown away.** Decisions: RC74, FG31.

- Legacy (`packages/ai/src/utils/retry.ts` 158-289;
  `packages/coding-agent/src/core/settings-defaults.ts` 17-25): a failed answer is
  classified by its error text and the whole model call is repeated, up to 3 times, starting at 2 seconds,
  also when part of the answer had already arrived.
- Engine: a fault of the connection or of the provider is tried again, also when part of the answer had arrived:
  that answer is withdrawn, none of its calls runs, and neither the journal nor a later request holds it. Waits
  grow, are random, and end after at most 5 minutes in total; then the next model of the run takes over, and after
  the last one the run parks. An answer that was cut by a limit, a final fault, a renewed credential and an answer
  too large for a journal entry are not asked again once a part has arrived.
- Engine: a step whose provider says nothing for 120 s is ended and counts as such a fault.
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

- Legacy: `conformance/rpc/subagents.jsonl` records sub-agents that run as
  second sessions in the same process, each in its own git worktree.
- Engine: sub-agents in the process are not ported. The transcript is kept in `conformance/rpc/` as a
  record and is skipped by the replay test with this entry as the reason.

## DV-15

**Errors that are not a tool's own result reach the model as fixed texts.** Decision: FX-17; the two texts:
GR619.

- Legacy (`packages/agent/src/agent-loop.ts` 775, 853): the message of any thrown error becomes the text of
  the tool result. It can hold host names and paths of the machine that runs the loop.
- Engine: a result that a tool produced, error results included, passes unchanged (its texts are in
  `conformance/texts/tools/`). An error from anywhere else is replaced:
  - the tool's owner did not answer, or the connection to it failed:
    `conformance/texts/engine/tool_service_failed.txt`;
  - anything else: `conformance/texts/engine/tool_internal_error.txt`.

  `{{name}}` is the name of the tool.

  The original error goes to the run's records, never to the model.
- Corpus: legacy scenarios whose tool throws a plain error stand for "a result the tool produced" and hold
  the legacy result. Scenarios for the two cases above are new and name this entry.

## DV-16

**An image is stored once per run and referenced; requests are unchanged.** Decision: FX-06, GR620.

- Legacy (`packages/ai/src/types.ts` 447-451): an image block holds its bytes as base64 text inside the
  message, in memory and in the session file, for the life of the conversation.
- Engine: the transcript of a run holds an image as a reference (media type, size, SHA-256 of the bytes,
  locator); the bytes are stored once per run. A request carries the same base64 text as the legacy request
  would, at the same place, in every turn. `docs/port/MAP.md`, section 7, fixes the form.
- Unchanged: what the model receives; the session file, which keeps the legacy inline form.
- Corpus: request bodies in `conformance/dialect/` hold the legacy result and need no entry. A transcript in
  `expect.transcript` that holds an image is written in the reference form and names this entry.

## DV-17

**A tool call that the answer did not finish is never handed on.** Decision: FG31, GR621.

- Legacy (`packages/ai/src/api/openai-completions.ts`, `packages/ai/src/api/anthropic-messages.ts`; recorded
  in `conformance/dialect/streams/` as `openai-broken-in-tool-call`, `openai-output-limit-in-tool-call` and
  `anthropic-broken-in-tool-call`): when an answer stops inside a tool call, the reader still ends the call
  (`toolcall_end`, with an `argumentsError`), and the answer inside an error still holds the half call with
  the arguments read so far.
- Engine: the reader emits no end of a call that the answer did not finish, and no part of such a call
  reaches a tool.
  - **The stream broke.** The answer is not complete and is thrown away as a whole; the retry rule of the
    engine applies (DV-09).
  - **The answer ended at the largest output or at the provider's time limit.** The answer is complete as
    text. The half call is dropped from it. Every complete call of that answer is not run and gets
    `loop/output_limit_skipped.txt`, as legacy. When a half call was dropped, the engine adds the message
    `conformance/texts/engine/output_limit_notice.txt`, once for that answer. The same request is not sent
    again.
- Unchanged: an answer cut by the output limit runs no call; the text of the skipped calls.
- Corpus: the recorded stream files hold the legacy events and stay as they are; the recorder keeps comparing
  them. The engine's events for such a stream are a hand-written file
  `conformance/dialect/engine/<stream name>.json` in the same form, which names this entry. A stream test
  uses the file under `engine/` when one exists for a stream name, else the recorded file.

## DV-18

**Two faults of the legacy stream reader are not ported.** Decision: GR621.

- Legacy (`packages/ai/src/api/anthropic-messages.ts` 637-806, the stream parser, and 977, the block start;
  recorded as `anthropic-content-in-block-start` and `anthropic-crlf`):
  - arguments of a tool call that arrive in `content_block_start` are lost, and the call ends with `{}`;
  - when a piece of the stream ends between a carriage return and the line feed after it, one event is lost.
- Engine: arguments that arrive with the start of a call are the start of its arguments and are kept. A line
  ends with LF, CR LF or CR; a carriage return at the end of a piece waits for the next piece, so no event is
  lost wherever the stream is cut.
- Not a deviation: the placeholder tool of `anthropic_messages` keeps its old name
  (`conformance/texts/dialect/deferred_placeholder_name.txt`), byte for byte, because it is part of cached
  prompts and of stored turns.
- Corpus: as DV-17. The engine's events are in `conformance/dialect/engine/<stream name>.json` and name this
  entry; the recorded files stay.

## DV-19

**The token estimate counts bytes with a learned factor, per organization and model.** Decision: FG21, GR608.

- Legacy (`packages/coding-agent/src/core/compaction/compaction.ts` 276, 298-344;
  `packages/ai/src/utils/estimate.ts` 15-16): where the provider reported no usage, a text counts as its
  length in UTF-16 code units divided by 4 (compaction) or by 3.5 (requests), and an image as 4,800
  characters.
- Engine: a text counts as its length in **bytes** (UTF-8) divided by a factor of the model, rounded up. The
  factor starts at 4.0 bytes per token and is learned from the usage that the provider reports. Each
  organization has its own learned factors; nothing learned is shared between organizations. An image counts
  as 1,400 tokens until usage is reported. The division by 3.5 is not carried. Both values are
  configuration defaults.
- Unchanged: which parts of a message count, and in which order they are added (`conformance/context/`).
- The numbers differ from the legacy numbers for every text outside ASCII (a character of two to four bytes
  is one or two UTF-16 units) and as soon as a factor was learned.
- Corpus: `conformance/context/estimates.json` holds the legacy estimate and needs no entry. The test of the
  structure runs with a test counter that counts UTF-16 code units divided by 4, so it compares with the
  recorded numbers. A vector that fixes a number of the production counter holds the engine's result and
  names this entry.

## DV-20

**A tool call always has an upper time limit.** Decision: GR618, GR663.

- Legacy (`packages/coding-agent/src/core/tools/bash.ts` 26-41, 150-158): a shell call ends by time only when
  the model gave a `timeout`; "no default timeout". The file tools have no time limit at all.
- Engine: every call carries an upper time limit that the caller sets (`limits.timeoutMs` in
  `tools/PROTOCOL.md`); the host stops the call when it ends. For `bash` the smaller of that limit and the
  model's `timeout` argument wins. When the caller's limit ends a `bash` call, the result is the legacy
  timeout text, `conformance/texts/tools/bash/status_timeout.txt`, with the limit in seconds, composed as for
  a timeout of the model. When it ends a call of a file tool, the result is
  `conformance/texts/engine/tool_timeout.txt`, and no file was changed. Defaults, all configuration: `bash`
  600,000 ms in a server run; the command line sends 2,147,483,647 ms for `bash`, which is no limit in practice
  and so the legacy behaviour; the six file tools 120,000 ms.
- Unchanged: a `timeout` of the model, how it is checked, and its text.
- Corpus: `conformance/tools/` holds the legacy result. A vector in which the caller's limit ends a call
  holds the engine's result and names this entry.

## DV-21

**The arguments of a tool call have a largest size.** Decision: GR612, FX-17.

- Legacy (`packages/agent/src/agent-loop.ts` 694-735): arguments of any size are parsed, validated and
  handed to the tool.
- Engine: the arguments of one call have at most 524,288 bytes and at most 65,536 JSON values (every object,
  array, string, number, `true`, `false` and `null` is one value). Both are configuration defaults. Both are
  measured on the repaired and coerced arguments, the bytes that would be handed to `core.CanonicalJSON`, and
  not on the arguments as the model sent them: `edits` sent as a JSON string is one value as sent and a whole
  list after the repair. The check is part of planning (DV-01) and comes before the arguments are brought to
  their canonical form. A call above either cap is not run and is never started; its result, in its place in
  the call order, is `conformance/texts/engine/arguments_too_large.txt` as an error. `{{limit}}` is the cap in
  bytes. Above the cap on bytes that form is not written to its end, so its size is not known, and `{{bytes}}`
  is `more than 524288`, with the cap in force. Both caps use this one text: when only the number of values is
  above its cap, `{{bytes}}` is the exact size of that same form.
- Unchanged: every call below the caps.
- Corpus: legacy scenarios do not reach the caps. Scenarios that do are new, hold the engine's result and
  name this entry.

## DV-22

**A before-call check never changes the arguments.** Decision: GR615.

- Legacy (`packages/agent/src/agent-loop.ts` 735-762, 837): the before-call hook gets the validated arguments
  as an object it may change; the tool then runs with the changed arguments, which are not validated again.
  The legacy test of it is the source of the scenario `conformance/loop/hook-changes-arguments-009.json`.
- Engine: when the check before the start runs (DV-01), the call is planned: its arguments are validated and
  its digest is recorded. The check may refuse the call, and with a refusal it may ask that the run ends. It
  cannot change the arguments: the call runs with the planned ones. One rule for every call, reading or
  changing.
- Unchanged: a refused call gets the reason of the hook, or `loop/blocked.txt` when the hook gave none; a
  batch ends the run only when every result asks for it.
- Corpus: a scenario whose hook changes arguments holds the engine's result (the call runs with the planned
  arguments, the change of the hook is not applied) and names this entry.

## DV-30

**A signature of reasoning that arrives without a text is kept.** Decision: FX-13, GR643.

- Legacy (`packages/ai/src/api/openai-completions.ts`, the reader of `reasoning_details`; recorded as
  `openai-reasoning-details`): an entry of the type `reasoning.text` without a text is dropped, and its signature with it.
- Engine: when the entry before it is of the same type, the entry gives it the members it does not have yet (`id`, `format`,
  `index`, `signature`). Without such an entry it is dropped as before.
- Unchanged: the text that a person sees, and entries of every other kind.
- Corpus: `conformance/dialect/engine/openai-reasoning-details.json` holds the answer with the signature.

## DV-31

**The moving cache marks of `openai_chat` keep the provider's default lifetime.** Decision: FG18, WI36, FX-13, GR644.

- Legacy (`packages/ai/src/api/openai-completions.ts` 1068-1090): when the long lifetime is asked for, every mark of the
  request has it.
- Engine: only the marks of the prefix have it, and a block that asks for it, the memory core. The marks on the newest
  message and on the last message before the newest answer have the default lifetime. A block that asks for the long
  lifetime gets the default when the prefix has no long mark, or when a mark with the default lifetime stands before it.
- Unchanged: the places of the marks, at most four of them, and the order that a provider wants: long ones first.
- Corpus: `conformance/dialect/requests/cache-long.json` stays. The test takes `ttl` from the marks behind the system
  text before it compares.

## DV-32

**The family `openai_chat` has no branch on a provider's name.** Decision: FX-13, GR644.

- Legacy (`packages/ai/src/api/openai-completions.ts` 1235-1259): an id of a tool call that is longer than 40 characters
  is cut to its first 40 for the provider `openai` only; other providers get it whole.
  `packages/ai/src/utils/overflow.ts` 71: `400 status code (no body)` means a conversation that is too long for the
  provider `cerebras` only, and is final for every other one.
- Engine: an id of more than 40 characters is shortened for every provider. It ends with a hash of the whole id, so two
  ids that begin alike stay two. `400 status code (no body)` is final for every provider.
- Unchanged: ids of up to 40 characters, ids of two parts (`<call>|<item>`), the same id for a call and its result, and
  the class of every other text of `conformance/dialect/errors.json`.
- Corpus: `conformance/dialect/errors.json` stays. The test expects `final` for the one text with the provider `cerebras`.
  No recorded request has an id of one part with more than 40 characters.

## DV-33

**A stop reason of the provider is a stop, not an error.** Decision: FX-13, FX-14, GR645.

- Legacy: the finish reason `content_filter` (`packages/ai/src/api/openai-completions.ts` 1619-1620) and the stop reasons `refusal` and
  `sensitive` (`packages/ai/src/api/anthropic-messages.ts` 2004-2014) end the answer with an error; for `refusal` the error holds the
  provider's explanation. So does every reason that the code does not know (1623-1627 and 2015-2017). One of these errors,
  `model_context_window_exceeded`, then counts as a conversation that is too long (`packages/ai/src/utils/overflow.ts` 60). The field
  `refusal` of a delta of `openai_chat` is not read.
- Engine: `content_filter`, `refusal` and `sensitive` end the answer with `StopRefused`; `model_context_window_exceeded` with `StopWindow`;
  `schema_enforcement_failed` with `StopFailed`; an unknown reason with `StopOther`. `Complete` is true: the provider finished the stream.
  The text of a `refusal` delta is handed on as text, and `stop` after it is `StopRefused`. The provider's explanation is dropped.
  After one of these stops no tool call of the answer runs. In `openai_chat` none of them ends; in `anthropic_messages` one may have ended
  before the reason arrives, so the engine looks at the reason before it runs a call.
- Unchanged: `StopWindow` leads to the same step as the error did: the conversation is compacted and the model is asked once more. Also
  unchanged are the text that arrived before, the usage, and the reasons `error` and `network_error` of `openai_chat`, which stay errors.
- Corpus: `conformance/dialect/streams/openai-content-filter.json` and `anthropic-refusal.json` stay. The tests expect the stop in place of
  the error. `conformance/dialect/errors.json` stays: its entry for `model_context_window_exceeded` is about the text of an error.

## DV-34

**The moving cache marks keep the provider's default lifetime.** Decision: FG18, WI36, FX-14, GR646.

- Legacy (`packages/ai/src/api/anthropic-messages.ts` 92-107, 1418-1645): when the long lifetime is asked for, every mark
  of the request has it.
- Engine: only the marks of the stable part and of the memory core have it. The marks on the newest message and on the
  turn before have the default lifetime.
- Unchanged: the places of the marks, at most four of them, and the order that the provider wants: long ones first.
- Corpus: `conformance/dialect/requests/cache-long.json` stays. The test takes `ttl` from the marks inside `messages`
  before it compares.

## DV-35

**A user message is always a list of blocks.** Decision: FG18, FG19, FX-14, GR647.

- Legacy (`packages/ai/src/api/anthropic-messages.ts` 1735-1747): with the cache off, a user message that is one text is
  sent as a plain string.
- Engine: it is sent as a list with one text block, as with the cache on. The provider reads both alike.
- A blank text beside an image in a tool result is left out. The legacy code (161-201) sent it, and the provider refuses a
  blank text block. When no other text is left, `(see attached image)` stands there, as for a result without a text.
- Unchanged: the text, and every request with the cache on.
- Corpus: `conformance/dialect/requests/cache-none.json` stays. The test writes the string as a list before it compares.

## DV-36

**A thinking budget is part of the largest output, never added to it.** Decision: FP2, FX-14, GR648.

- Legacy (`packages/ai/src/api/simple-options.ts`): `max_tokens` is the largest output that was asked for plus the
  budget, up to the largest output of the model.
- Engine: `max_tokens` is the number the last hop was given. The budget is the one of the level, lowered so that 1,024
  tokens stay for the answer. Below the provider's least budget of 1,024, thinking is off.
- A forced tool switches a thinking budget off, because the provider refuses the two together. The legacy code (1567,
  1582-1586) wrote both.
- Unchanged: the budgets of the levels (1,024, 2,048, 8,192, 16,384), and models that take an effort.
- Corpus: the recorded requests stay. The test gives `Frame` the recorded `max_tokens`.

## DV-37

**An unexpected fault of the provider inside a stream is one to repeat.** Decision: RC74, FX-14, GR646.

- Legacy (`packages/ai/src/utils/retry.ts`): an error event is repeated only when its text has one of the listed words.
  An `api_error` with another message ends the run.
- Engine: an `api_error` is classified as `FaultRetry` whatever its message says, unless the text speaks of a limit of
  the account or of a conversation that is too long. The provider documents the type as an internal fault, with the
  status 500.
- Unchanged: every other type, and the classes of `conformance/dialect/errors.json`.
- Corpus: no vector reaches this case.

## DV-38

**Arguments that have no canonical form are refused, and an error about arguments does not repeat them.** Decision:
GR612, GR615, FX-17, GR653.

- Legacy (`packages/ai/src/utils/json-parse.ts`, `validation.ts`): what `JSON.parse` accepts is sent to the tool. A
  number too large for a double becomes `null` when it is written again, half of a surrogate pair is kept, nesting
  has no limit, and an error about broken JSON ends with the arguments as they were received.
- Engine: every call is digested and sent in the form of `core.CanonicalJSON`. Arguments with a number outside a
  double, half of a surrogate pair, or more than 512 levels are an error for the model
  (`loop/invalid_arguments.txt`), and the call does not run. The error names the place in the text and does not
  repeat the text, as DV-05 has it for validation errors.
- Unchanged: which texts are repaired, and the wording "Tool arguments must be a JSON object".
- Corpus: `json/arguments-final.json` compares the errors up to the received arguments.

## DV-39

**A pattern that Go cannot express is not checked, and formats beyond ASCII are checked loosely.** Decision: FX-17,
GR653.

- Legacy: `pattern` runs as a regular expression of JavaScript, with look-around, back references and a run time
  that can grow without bound.
- Engine: a pattern is translated for Go's `regexp`, which runs in linear time. One with look-around, a back
  reference, half of a surrogate pair, or a repeat above 1,000 cannot be translated: every text fits it. In
  `patternProperties` such a pattern may mean any name, so `additionalProperties` refuses none.
- A pattern above 8 KiB, or above 10,000 instructions in its compiled form, is not checked either: a repeated group
  of a few KB takes more than 100 MB in Go.
- `idn-hostname`, `idn-email`, `iri` and `iri-reference` accept more than the standards do.
- The owner of the tool checks the arguments again, so a call that is wrong here is refused there.
- Corpus: none. `toolcall/schema/schema_test.go` holds the cases.

## DV-40

**The schema check has limits and one reading for every schema.** Decision: GR615, FX-17, GR653.

- Legacy (`packages/schema/src/`, `packages/ai/src/utils/validation.ts`): neither the size of a schema nor the work, the
  memory or the errors of a check have a limit. A `$dynamicRef` is resolved against the schemas the check came through.
  The package has an option for the rules of draft 7; the validation of tool calls does not set it.
- Engine (`toolcall/schema`): one process serves many organizations, so no schema may use it up.
  - A check ends with an error after 5,000,000 visits. A visit is a schema node, or a member, an item or a name that a
    keyword walks; work inside a visit that grows with the schema or the value counts in proportion to its length.
  - It ends with the same error above 10,000 schema nodes open inside each other.
  - It ends with the same error when it would keep more than 64 MiB: what the coercion copies and remembers, the paths
    and messages of all lists of errors, and everything else that grows. The bytes are counted, not measured.
  - A schema whose text has more than 256 KiB, whose compiled form would keep more than 16 MiB, or that is nested deeper
    than 512 levels is not compiled.
  - In all these cases the call does not run, and its result is `conformance/texts/engine/tool_internal_error.txt`.
  - A list of validation errors ends at 1,000 entries, and every entry counts as a visit.
  - The text of validation errors is cut to the result limit of the tool.
  - `$dynamicRef` is read as `$ref`.
  - There is no reading by the rules of draft 7, also not for a schema that names it. The list form of `items`,
    `additionalItems` and `dependencies` are understood in every schema.
  - A call in the sandbox whose arguments have the member name `$serde_json::private::RawValue` is refused with
    `loop/invalid_arguments.txt`: the JSON reader of the tool host gives that name a meaning of its own.
- Unchanged: what a schema accepts, refuses and coerces, apart from the points above and DV-39.
- Corpus: none. `toolcall/schema/schema_test.go`, `corpus_test.go` and `toolcall/plan_test.go` hold the cases.

## DV-42

**The diff of a very large edit is not always the shortest.** Decision: FX-18, GR654.

- Legacy (`packages/coding-agent/src/core/tools/edit-diff.ts`): the lines around each edit, 32 on each side, go through
  jsdiff, which always looks for the shortest diff.
- Engine: the same window. When one window needs more than 4,000 removed and added lines, everything between its equal
  start and its equal end is shown as removed and added.
- Unchanged: the form of the diff, its 4 lines around a change, the file, and what the model receives.
- Corpus: no vector reaches this case.

## DV-46

**A session made from a run's journal names what the journal does not hold.** Decision: FX-19, GR658.

- Legacy: none. A session file holds every image and every result inside itself.
- Engine (`session.FromJournal`): a journal holds an image, and a result too large for an entry, as a
  reference to an object of the host. In their place the session has a text part:
  - a result: `conformance/texts/engine/session_result_missing.txt`
  - an image: `conformance/texts/engine/session_image_missing.txt`

  Without them a model that goes on with the session would see an empty result, and take it for the truth.

  A line of an older session that the run went on with has no such text. When a large picture was taken out of it and the
  host does not have the picture any more, the export ends with an error, because the line must come back byte for byte.
- Unchanged: requests of a run, and session files written by the command line.
- Corpus: none. `session/journal_test.go` has a result and an image that the journal only names.

## DV-50

**A repeated read is known by the hash of the file, and by its arguments.** Decision: FX-20 (specification of the job), GR660.

- Legacy (`conformance/context/read-cache.json`): a file is unchanged when its time, its size and the text of the
  read are the same. The code looks the file up on the local disk. Two spellings of one path are one file. A pruned
  read makes the other reads of its file new.
- Engine: a file is unchanged when the content hash that the tool host sends with the result, and the text of the read,
  are the same. The engine reads no file. The range is known by the digest of the arguments, so a second spelling of the
  path is another read and gets the text. A changed time alone does not make a file new. A pruning makes the reads of
  every file new, because the policy does not see which files it took out.
- Unchanged: the second identical read gives the note, the third the text; a change by `write` or `edit` makes the reads
  of that file new, a compaction those of every file; a text shorter than the note, a failed read and an image are
  passed on.
- Corpus: `context/read-cache.json`, `same-file-other-spelling` gives the text. In the other vectors the time and the
  size stand for the content.

## DV-51

**Long output is trimmed for every tool, by lines and by bytes, and only when the whole of it can be fetched.**
Decision: FX-20 (specification of the job), GR660.

- Legacy (`conformance/context/trim.json`): only `bash` and `powershell`, only by lines. Without a file of the
  tool the code writes one.
- Engine: every tool except `read`, whose text the model asked for as it is. After the cut by lines, output that is
  still longer than 16 KiB loses the middle of its longest lines, with the mark `… N bytes …`. Short lines stay whole,
  and the long ones share equally what these leave of the 16 KiB. Output without a reference to the whole of it is not
  trimmed: the engine writes no file.
- Unchanged: the 60 lines, the last 20, the first 30 error lines, what an error line is, and the texts.
- Corpus: no vector differs. `context/trim.json` holds no output above 16 KiB, and its `other-tool` is a `read`.

## DV-52

**The cut sees only what the model sees.** Decision: FG26, FG31, GR660.

- Legacy (`packages/coding-agent/src/core/compaction/compaction.ts` 789-856) cuts a list of session entries, and entries
  that the model does not see change the result in two cases:
  1. An edit took a failed answer out, and the question before it alone reaches the tokens to keep. The cut moves
     behind the question, and the question is summarized as the start of a split turn.
  2. A change of model or an entry of an extension stands in front of the question at the cut. That entry becomes the
     first kept one, and because it starts no turn, the whole turn before it is summarized as the start of a split turn.
- Engine: neither is a piece. In the first case the question stays word for word. In the second the cut falls between two
  turns, so the turn before it is history like the ones before, and there is one summary call.
- Unchanged: in the second case the same messages are summarized and the same ones are kept.
- Corpus: `context/cut-points.json`, `omitted-attempt`: kept from `e3`, no split turn. `metadata-before-the-cut` and
  `custom-entry`: no split turn, `turn_prefix` belongs to `summarized`.

## DV-53

**An answer without text is no summary.** Decision: FG26, GR660.

- Legacy (`packages/coding-agent/src/core/compaction/compaction.ts` 585-593, 742-752): an answer that failed, was cut by
  the output limit or calls a tool is refused. An empty answer is stored, and the older turns are lost.
- Engine: an answer without text is refused as well, and so is every answer that did not end by itself (refused, stopped,
  out of time).
- Corpus: no vector reaches this case.

## DV-54

**A system change for a provider without system messages in a conversation arrives as a notice.** Decisions: FG18, FX-16, GR650.

- Legacy (`packages/ai/src/utils/transcript.ts`, `collapseSystemMessages`): all system messages are folded into the
  first one, and the later ones are left out.
- Engine (`prompt`): the prefix stays as it is. The change is appended where it happened, with the texts
  `prompt/section_updated.txt` and `prompt/section_removed.txt`, as a notice. A change of tools has no text and is left
  out: the tool list of the prefix counts, and it still holds the tools from before the change. So the engine has to
  build a new prefix, with the tools that `Replay` gives, after such a change. The same holds for a provider that takes
  system messages but no tool changes in a conversation.
- Unchanged: providers that take system messages in a conversation, the texts, the order of the changes.
- Corpus: the vectors of `prompt/patches.json` hold for both ways. Six files of `dialect/requests/` hold the legacy
  result, the folded form, for the connections that take no system messages in a conversation: `system-message-later`,
  `system-sections`, `tools-added`, `tools-added-between-call-and-result`, `tools-removed` and `tools-redefined`. They
  stay as they are. A family never folds, so the test of a family gives it the folded form for such a connection: the
  state of all system messages, as `Replay` gives it, goes into a new prefix, the later system messages are left out,
  and the request must equal the recorded one. For connections with both switches the test sends the changes as system
  blocks. The notice itself is tested in `prompt`.

## DV-62

**A picture is sent as it is, or not at all.** Decision: GR681, GR682, `docs/port/MAP.md` section 7 point 6.

- Legacy (`packages/coding-agent/src/core/tools/read.ts`, `src/utils/image-resize.ts`): a picture over 2000 pixels or
  over the byte limit was made smaller, and the text gave the factor for coordinates.
- Engine: `read` never changes a picture. One within `limits.maxImageBytes` whose sides have at most 8,000 pixels is sent
  byte for byte. For any other, and for one whose size cannot be read, the text is `read/image_note_failed.txt` with the
  message `[Image omitted: could not be resized below the inline image size limit.]`, which the old code used when it
  could not make the picture small enough, and `truncated` is true.
- Unchanged: which files count as pictures, and the text of a picture that is sent.
- Corpus: the vector `image-resized` of `conformance/tools/read.json` holds the engine's result.

## DV-63

**A BMP is not sent.** Decision: GR681.

- Legacy (`packages/coding-agent/src/core/tools/read.ts`): a BMP was converted to PNG.
- Engine: `read` recognises a BMP and answers `read/image_note_failed.txt` with the message
  `[Image omitted: could not be converted to a supported inline image format.]`, which the old code used when the
  conversion failed. The status is `ok`, and `details` has the hash and the size of the file.
- Corpus: the vector `image-bmp` of `conformance/tools/read.json` holds the engine's result.

## DV-64

**A command sees only a fixed list of variables.** Decision: GR681.

- Legacy (`packages/coding-agent/src/utils/shell.ts`): a command got the whole environment of the program, without the
  variables of the session and without `BASH_ENV` and `ENV`.
- Engine: a command gets `HOME`, `LANG`, `LANGUAGE`, `LOGNAME`, `PATH`, `SHELL`, `TERM`, `TMPDIR`, `TZ`, `USER` and
  every variable that begins with `LC_`, as the host has them, and `PWD` with its working folder. A host that links the
  library can set more for each call (`HostVariables`); `fingers-toolhost` sets none. Nothing else.
- Reason: the environment of the host can hold keys, and a command is written by a model. The list alone is not enough:
  on Linux a command of the same user can read `/proc/$PPID/environ`. So `fingers-toolhost` makes itself not dumpable
  when it starts, and the kernel then refuses that. **It does not help when the host runs as root, so the host must not
  be started with secrets in its environment.**
- Corpus: no vector depends on another variable.

## DV-65

**A search depends on the project alone, and its answer has one order.** Decision: GR681, `docs/port/MAP.md` section 3.6.

- Legacy (`packages/coding-agent/src/core/tools/grep.ts`, `find.ts`): `rg` and `fd` also read the ignore file that the
  Git settings of the user name, and `fd` its own ignore file in the home folder. Both searched with several threads,
  so the order of the files, and which results a limit cut off, changed from call to call.
- Engine: neither file is read. One thread goes through the folders in the order of their names, so equal searches give
  equal answers. A file or folder that is closed with `--protect` is left out, and so is a folder whose ignore file is
  a pipe or a device.
- Unchanged: `.gitignore`, `.git/info/exclude`, `.ignore`, `.rgignore` and `.fdignore` count as before, those of the
  folders above included.
- Corpus: the vectors with `order` allow any order of the files, so they hold for both.

## DV-66

**`edit` refuses a file that is not UTF-8.** Decision: GR678, GR684.

- Legacy (`packages/coding-agent/src/core/tools/edit.ts`): the file was read as text and written back. Every byte that
  is not UTF-8 became U+FFFD, in the whole file and also far from the edit, and the answer said that the edit succeeded.
- Engine: `edit` changes nothing and answers with the status `error` and the text
  `Could not edit file: {{path}}. The file is not valid UTF-8 text. The file was not changed.`
- Unchanged: files that are UTF-8, with or without a byte order mark. `read` and `grep` still show such a byte as U+FFFD.
- Corpus: no vector edits a file that is not UTF-8.

## DV-67

**A `write` or `edit` that has begun to replace its file is not cancelled.** Decision: GR663, GR685.

- Legacy (`packages/coding-agent/src/core/tools/write.ts` 81-82, `edit.ts` 201-202): the tool asked once more after the
  file was written. A cancel in that moment gave the error `Operation aborted` for a file that had changed.
- Engine: the last question comes before the replacement. After it the tool finishes and gives its real result: success, or the
  error of the disk. For `write`, making the missing folders is part of the replacement. So `Operation aborted` in an answer of
  the tool host always means that no file was changed. The same words written by the loop for a call that has not answered in
  time (DV-02) do not say that.
- Unchanged: a cancel before that moment changes no file and answers `Operation aborted`.
- The loop still answers a stop within 2 seconds (DV-02).
- Corpus: no vector cancels a `write` or an `edit`.

## DV-68

**Managed RPC does the commands one after the other, and what waits is bounded.** Decision: D4, FX-31.

- Legacy: `prompt`, `steer`, `follow_up` and `compact` went through a
  queue of their own, so `get_state` could be answered before a `compact` that came earlier. The queue and the length of
  a line had no bound.
- Engine: every command is done and answered in the order in which it came. Only the answers to questions of the program
  overtake them, and an `abort` ends the wait of what came before it. At most 256 commands wait, and their lines have at
  most 256 MiB together; the next command is answered with `busy` at once. One place more is kept for an `abort`, so a
  full queue can always be stopped. A line of more than 128 MiB is not kept and is answered with `parse_error`.
- Corpus: no transcript has a command that overtakes another one.

## DV-69

**After a limit no command of managed RPC makes a model work, and nobody is asked about a call.** Decision: D4, FX-31.

- Legacy: a `prompt` after a limit got a run without a model call. `steer` and
  `follow_up` did not have this check, and did not look for credentials. `compact` ran, which costs a model call. A tool
  call of the answer that reached the limit could still lead to a question for an approval.
- Engine: all three messages get such a run while nothing is active, with the notice `limit_reached` and a result, and
  all three need credentials. `compact` is refused with `busy` and a text that names the limit: a limit of the customer
  is the end of cost, whoever asks. A call that needs an approval after the limit gets the decision `cancelled` without
  a question.
- Unchanged: a call that needs no approval still runs, so that the answer that reached the limit has its results.
- Corpus: `limit-max-cost.jsonl` ends with the run that reached the limit.

## DV-70

**Managed RPC refuses, or asks about, what two readers could understand differently.** Decision: D4, FX-31.

- Legacy: the contract was checked and nothing else. The errors were those of the schema check and of `JSON.parse`,
  which quote the text.
- Engine, the reader: refused besides are a port that does not exist or an address in brackets that is none; an address
  without a host; `entry_id` with the mode `resume`; two tool servers where the names of the tools of one could be those
  of the other (`my-docs` and `my_docs`, `a` and `a__b`), because a call would be judged by the approval policy of the
  wrong server. A problem is told by the name of its place, never with the value: that can be a key.
- Engine, a tool that begins with `mcp__` and belongs to no known server: its kind is `mcp_tool`, so it can need an
  approval under `write_tools`, and its server is `(unknown)`, a name that no caller can give to a server. The old code
  took it for a built-in tool of the kind `other`, which needs none.
- Engine, an `allow_always` for a page of the browser: a navigation whose address has no host that can be read is asked
  about every time. In the old code such addresses all had the same pattern, so one
  answer allowed every one of them.
- Engine, `read` of a name that can mean more than 64 paths: refused with
  `conformance/texts/tools/common/path_unresolved.txt`. The old code computed the five
  spellings that its tool tried and had no bound. The standard library of Go cannot take a character apart into a letter
  and its marks, so every name on the disk that could be the result is looked at.
- Engine, a link to nothing: a `write` or an `edit` through a link whose target does not exist is refused with the same
  text before anybody is asked, because the tool does not write through it (the old code allowed the
  call). A checkpoint path of this kind is refused too.
- Engine, a yes to arguments without a canonical form: when a person was asked and the arguments have no canonical form, for example
  because a member stands there twice, the call does not run, whatever the answer was, and the model reads why. The person may have
  read another call than the one that would run. A call that nobody was asked about runs with what the engine repaired. The old code
  ran it with the last member.
- Unchanged: the policy of the tool host lets the path through and refuses the link when it opens the file.
- Corpus: the vector `link-to-nothing` of `conformance/tools/policy.json` holds the engine's result. No transcript has
  such a command.

## DV-71

**Forks and checkpoints need a session that stands still, and an import has no memory of another run.** Decision: D4,
FX-31.

- Legacy: `fork` and `clone` while a run was active stopped it. An unknown `entryId` gave the code `internal`
  (`packages/coding-agent/src/core/agent-session-runtime.ts` 295, 302). The header of a fork had `parentSession`, a path
  on the old machine. An import kept the memory of another run in the session, and the memory extension
  left it out of each request.
- Engine: `busy` while a run is active; `not_found`; no `parentSession`. The answer of an import names the old session in
  `forked_from`. An import takes the memory of another run out before the session gets the entries, so no host can forget
  it: the section `memory` of a system text, also in a compaction, and the result of a memory tool, also after an edit.
  The call keeps an answer, with the old text (`conformance/texts/tools/memory/foreign_result.txt`). A result that names
  no owner and is not an error counts as foreign; the old code kept it.
- Unchanged: what a model wrote itself after it had read a memory stays.
- Corpus: `checkpoint-fork.jsonl` forks between runs.

## DV-72

**What managed RPC tells its caller.** Decision: D4, FX-31.

- Engine: a secret that a stream cuts into pieces does not leave. The end of a text that may be the beginning of a secret
  waits for the next piece, for the end of its part or for the end of the message; it is shorter than the longest secret.
  So a `message_update` can have an empty `delta`, and one more can come before the end of a part. The old code cleaned
  each record alone.
- Engine: `get_session_stats` has no `contextUsage`: the size of the context is known to the engine and not to `rpc`.
- Engine: `file_changed` has no counts for a file of more than 4 MiB or after more than 4,000 changed lines. The old code
  compared files of any size.
- Engine: a failed attempt that the program repeats is not reported to the memory as an outcome; only the end of the run
  is.
- Engine: the notice without a memory reads "The memory is unavailable; the run continues without it."; it named a
  product before.
- Engine: a run that ends before it began, because the session gave up after `started`, has the events `agent_start`,
  `agent_end` and `agent_settled` and a result with `agent_error`.
- Corpus: no transcript shows any of it.

## DV-73

**What the program `fingers` leaves out or does in another way.** Decision: D4, GR615, FX-31b; ruled 2026-12-25.

- `compact` on request is refused with the code `unsupported` and the reason, because the control of the engine makes a compaction
  only inside a run. The next message makes a long conversation shorter by itself, also the part before it. The old code made one
  between two runs.
- A message for the active run (`steer`, `follow_up`) takes no pictures, because the engine steers with text. It is refused and
  not cut: a refusal is better than a picture that is lost in silence. The caller sends the picture with the next message.
- `configure` with `mcp_servers` is refused with the code `unsupported` and `hello` does not announce `mcp`, because the program has no
  client for tool servers. `rpc` refuses it for every Host that did not announce servers, before the Host is opened. The transcripts of
  `conformance/rpc/` announce it.
- An answer of the memory ends after 20,000 characters as in the old code. A character is a code point here and a UTF-16 unit there,
  because a bound in UTF-16 units can cut a character in two.
- The change row keeps the digest of the call that the model made. A caller of managed RPC v1 may change a call in his answer to an
  approval, so the gateway of `cmd/fingers` plans it anew with the changed arguments. This program keeps the change rows in memory
  and never resumes them, so the old digest harms nothing. `fingers-engine` never does this: there a call runs with the arguments that
  were planned (DV-22), and who wants another call refuses this one.
- Corpus: the transcripts of `conformance/rpc/` hold the legacy result. The test leaves `mcp_servers` out of their `configure`.

## DV-74

**`grep`, `find` and `ls` have a cursor, and texts say the next step.** Decision: FX-134; ruled 2027-01-01.

- The three tools take `after`: the last row that the page before showed, for `grep` as `path:line`. The page is what stands
  behind that row in the order of the search. It is no offset and nothing is stored, so a file that comes or goes between two
  pages skips and repeats no other row. The legacy tools had no next page: the model could only raise `limit`.
- The order of paths is the one of the walk, part by part of a path and not by its bytes.
- A page that is full, in results or in bytes, ends the search. The notice says `At least N` and how the next page is asked
  for, in place of the legacy notice that names twice the limit. With a cursor and nothing behind it the answer is
  `No more results`. An empty `after` is no cursor.
- A cursor of `grep` without a line number is refused (`engine/grep_bad_cursor.txt`): read as a path alone, it would pass
  over matches that no page has shown.
- The schemas of the three tools name `after` (`engine/grep_schema.json`, `find_schema.json`, `ls_schema.json`).
- A pattern of `grep` that does not parse, and would run as plain text, is answered with the error and the advice to set
  `literal: true`.
- A call of a tool that the run does not have names at most three tools with a near name, only tools of the run, and the
  search tool when there is something to search. The asked name is cut to 64 bytes and the text is at most 300 bytes.
- A script that takes another course when it runs again is answered with the place of the first call that differs and the
  name of the tool that was asked there before (at most 64 bytes of it).
- A host that limits the time of a command makes the definition of `bash` with `toolcall.ShellDefinition`: the two times
  that it enforces, how a server is started in the background, and that the model does not wait for an outside result.
- Corpus: `conformance/tools/grep.json`, `find.json` and `ls.json` hold the new answer in `expect` and the old one in
  `legacy`, except the `grouped-` vectors of `grep.json`, which keep DV-06 and hold the new answer only. The three
  definitions of `conformance/prompt/tools.json` hold `after`.

## DV-75

**A stopped command ends with everything it started, and a sandbox can set limits.** Decision: FX-136; ruled 2027-01-01.

- A command of `bash` gets the variable `VEYRA_CALL` with the id of its call. When it is stopped (by its time, by a cancel
  or by a limit), the process group is killed and then every process that holds that value, so a program that left the
  group with `setsid` ends too: at most 3 rounds within 500 ms. The legacy tool killed the group only.
- After a command that ended by itself nothing is ended. The result ends with
  `Processes of this command that still run: N` when some do (`engine/processes_still_running.txt`).
- The host of a sandbox may set limits on the size of one file with a whole output, on the size of all of them, on the
  free memory and on the fill of a disk. A limit that is not set changes nothing. The file that is cut says so
  (`engine/output_file_cut.txt`), and a command that a limit ends says why (`engine/command_ended_memory.txt`,
  `engine/command_ended_disk.txt`).
- Corpus: the vector `background-process` of `conformance/tools/bash.json` holds the new answer in `expect` and the old one
  in `legacy`. The processes are read from `/proc`, so the vector is run on Linux only.

## DV-76

**A loose match of `edit` replaces only the place it found.** Decision: FX-135; ruled 2027-01-01.

- Legacy (`packages/coding-agent/src/core/tools/edit-diff.ts`): an old text that did not occur as it is made every line
  that a match touches be written in its simple form. Quotes, dashes, no-break spaces and ligatures that the edit never
  named changed with it, and so did the spaces at the ends of these lines.
- Engine: the simple form only finds the place. The new text replaces that range of the file itself, and every other byte
  stays. Spaces at a line end are part of the range only when the match goes on to the next line.
- A match that begins or ends inside one character (a part of a ligature, a letter without its accent) is refused with the
  characters that stand there, at most 32 of them (`engine/edit_inside_character.txt`,
  `engine/edit_inside_character_single.txt`). The legacy tool replaced the whole line.
- A file whose last line is only spaces, without a line feed, can be edited with a loose match; the legacy tool failed
  with an error about the count of lines. An old text of spaces only, in a file of at most two characters without such a
  space, is "not found".
- Corpus: the vector `fuzzy-part-of-a-line` of `conformance/tools/edit.json` holds the new answer in `expect` and the old
  one in `legacy`. The other vectors of a loose match give the same answer as before.
