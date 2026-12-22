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
- **Ids are reserved, and this file has one writer per wave of work** (GR632). Two jobs that run at the same
  time cannot both take "the next free number", and two appended entries collide. So each job has a range,
  listed below, and only the job named as the writer edits this file. A job that needs an entry which is not
  here writes the whole entry, under an id of its range, as a page `docs/notes/proposal-<job id>-<n>.md` in
  its own pull request. It may name the id in new vectors outside `conformance/loop/`; a scenario of that
  folder waits, because its test wants the entry present. The entries that are accepted are entered here
  together, after the jobs are merged. An id that was not used stays unused.

| Ids | Reserved for |
| --- | --- |
| DV-17 to DV-29 | FX-09, the writer of this file in its wave (DV-17 to DV-22 are written; DV-23 to DV-29 are kept) |
| DV-30 to DV-33 | FX-13 |
| DV-34 to DV-37 | FX-14 |
| DV-38 to DV-41 | FX-17 |
| DV-42 to DV-45 | FX-18 |
| DV-46 to DV-49 | FX-19 |
| DV-50 to DV-53 | FX-20 |
| DV-54 to DV-57 | FX-16 |
| DV-58, DV-59, DV-60, DV-61 | FX-10, FX-11, FX-12, FX-15, one each in that order |

A later wave of work gets its ranges from DV-62 on, in the same way.

| Id | Deviation | Decision |
| --- | --- | --- |
| [DV-01](#dv-01) | Reading calls run together, at most 10 at once; changing calls run alone, in call order | FG22, RC19, GR615 |
| [DV-02](#dv-02) | A stop is effective within 2 seconds, and nothing that costs money starts after it | FG54 |
| [DV-03](#dv-03) | The loop has limits: turns, repeated calls, a notice near a limit | FG47, FG45, WI43 |
| [DV-04](#dv-04) | All queued steering messages are delivered together | GR616 |
| [DV-05](#dv-05) | A validation error names the failing paths and does not repeat the arguments | TS6 |
| [DV-06](#dv-06) | Search results are grouped by file | TS7, GR618 |
| [DV-07](#dv-07) | The server prompt has no documentation pointers and no environment hint | TS7 |
| [DV-08](#dv-08) | The compaction threshold comes from the model record | S-099, FG26, TS4, GR617 |
| [DV-09](#dv-09) | A model call is retried only before the first part of an answer | RC74 |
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
| [DV-20](#dv-20) | A tool call always has an upper time limit | GR618 |
| [DV-21](#dv-21) | The arguments of a tool call have a largest size | GR612 |
| [DV-22](#dv-22) | A before-call check never changes the arguments | GR615 |

---

## DV-01

**Reading calls run together, at most 10 at once; changing calls run alone, in call order.** Decision: FG22,
RC19, GR615.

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
    answer has its result. A stop is asked for before each check and once more before the first call of the
    group starts; after a stop no further call is checked or started. A call that the check refuses is not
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

**The compaction threshold comes from the model record.** Decision: S-099, FG26, TS4, GR617.

- Legacy (`packages/coding-agent/src/core/compaction/compaction.ts` 269;
  `packages/coding-agent/src/core/settings-defaults.ts` 10): a
  compaction starts when the estimate is above the context window minus 16,384 tokens, whatever the size of
  the window.
- Engine: the threshold is the one of the model record. A model record without one gives 75% of the window.
  In both cases the threshold is never above the window minus a reserve, and the reserve is the smaller of
  16,384 tokens and a quarter of the window. For a window of 65,536 tokens or more the cap is the window
  minus 16,384, as legacy; a smaller window keeps three quarters of itself, so that a small model does not
  compact all the time.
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

**A tool call always has an upper time limit.** Decision: GR618.

- Legacy (`packages/coding-agent/src/core/tools/bash.ts` 26-41, 150-158): a shell call ends by time only when
  the model gave a `timeout`; "no default timeout". The file tools have no time limit at all.
- Engine: every call carries an upper time limit that the caller sets (`limits.timeoutMs` in
  `tools/PROTOCOL.md`); the host stops the call when it ends. For `bash` the smaller of that limit and the
  model's `timeout` argument wins. When the caller's limit ends a `bash` call, the result is the legacy
  timeout text, `conformance/texts/tools/bash/status_timeout.txt`, with the limit in seconds, composed as for
  a timeout of the model. Defaults, all configuration: `bash` 600,000 ms in a server run; the command line
  sends 2,147,483,647 ms for `bash`, which is no limit in practice and so the legacy behaviour; the six file
  tools 120,000 ms.
- Unchanged: a `timeout` of the model, how it is checked, and its text.
- Corpus: `conformance/tools/` holds the legacy result. A vector in which the caller's limit ends a call
  holds the engine's result and names this entry.

## DV-21

**The arguments of a tool call have a largest size.** Decision: GR612.

- Legacy (`packages/agent/src/agent-loop.ts` 694-735): arguments of any size are parsed, validated and
  handed to the tool.
- Engine: the arguments of one call have at most 524,288 bytes and at most 65,536 JSON values (every object,
  array, string, number, `true`, `false` and `null` is one value). Both are configuration defaults. Both are
  measured on the repaired and coerced arguments, the bytes that would be handed to `core.CanonicalJSON`, and
  not on the arguments as the model sent them: `edits` sent as a JSON string is one value as sent and a whole
  list after the repair. The check is part of planning (DV-01) and comes before the arguments are brought to
  their canonical form. A call above either cap is not run and is never started; its result, in its place in
  the call order, is `conformance/texts/engine/arguments_too_large.txt` as an error. `{{bytes}}` is the size
  of that same form and `{{limit}}` the cap in bytes. Both caps use this one text, also when the cap that was
  passed is the number of values.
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
