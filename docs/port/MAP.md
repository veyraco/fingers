# Porting map

Fingers is ported to Go and Rust from the TypeScript tree that is frozen under `legacy/ts/`. This map says,
for every Go package and Rust crate of the target layout, which legacy files it comes from, what it carries
over exactly, what it changes on purpose and what is dropped. A job reads its row before it writes code.

Related files:

- [`conformance/DEVIATIONS.md`](../../conformance/DEVIATIONS.md): every intended difference, numbered `DV-nn`.
- [`conformance/texts/`](../../conformance/texts/README.md): the texts the model sees, byte for byte.
- `conformance/<area>/`: recorded legacy behaviour that the Go and Rust tests replay.

## 1. How to read this map

- Legacy paths are below `legacy/ts/`. Short forms: `agent/` = `packages/agent/src/`, `ai/` =
  `packages/ai/src/`, `ca/` = `packages/coding-agent/src/`, `schema/` = `packages/schema/src/`.
  Numbers after a file are lines.
- **Exact** means: the format, text, constant or edge case must come out the same, and a corpus or a text
  file proves it. **Changed** names a deviation. **New** means the legacy code has nothing like it; the
  design of the engine defines it and the legacy code is not a source.
- Port behaviour, not structure. The legacy code is one process for one person: objects shared by
  identity, hooks that are functions in the process, a local disk. The engine keeps none of that. Where a
  legacy function exists only because of that shape, it has no row.
- Decision codes (`FG22`, `RC74`, `S-099`, `TL18`) and labels (`D4`, `TS6`) are cited by number only.
- The frozen tree is removed when the Go command line passes the corpus. After that, line numbers in this
  file refer to the tag `legacy-ts-final`.

## 2. Jobs and their rows

| Job | Rows of section 3 |
| --- | --- |
| FX-10 Journal core | `journal` |
| FX-11 Run state rules and memory twin | `runstate` |
| FX-12 Simulator kernel | `sim/kernel` |
| FX-13 Family `openai_chat` | `dialect/openaichat`, `dialect/sse`, `dialect` |
| FX-14 Family `anthropic_messages` | `dialect/anthropic`, `dialect` |
| FX-15 Fakes and recorded model | `fake` |
| FX-16 Prompt builder | `prompt` |
| FX-17 Tool call planning, validation | `toolcall`, `toolcall/schema` |
| FX-18 Tools, pure parts | `fingers-tools` (text, edit, search_format, policy) |
| FX-19 Session codec | `session` |
| FX-20 Context policy | `engine/compact/policy`, `ee/saving` |
| FX-21 Shard ownership | `shard` |
| FX-22 Run actor and the turn | `engine` |
| FX-23 Tools on disk and the tool host | `fingers-tools` (read, write, edit, ls, grep, find, bash), `fingers-toolhost` |
| FX-24 Local adapters | `local` |
| FX-25 Life cycle | `engine/lifecycle` |
| FX-26 Recovery | `engine/recovery` |
| FX-27 Context control and token saving | `engine/compact` |
| FX-28 Sandbox session | `engine/sandbox` |
| FX-29 External loop | `engine/external` |
| FX-30 Server and `fingers-dev` | `server`, `cmd/fingers-dev`, `cmd/fingers-sim` |
| FX-31 Command line and managed RPC | `rpc`, `cmd/fingers` |

## 3. Packages and crates

### 3.1 Contract packages

| Package | Legacy sources | Exact | Changed or new |
| --- | --- | --- | --- |
| `core` | none | nothing | New: ids, keys, digests, the clock and runtime. The legacy code has no run identity (`agent/types.ts` 107, 495, 514, 528 carry none) |
| `port` | `agent/types.ts` 193-345 (the loop's hooks and injected functions) show *where* the legacy loop asks its host for something | nothing as a signature | New interfaces. The legacy hooks are in-process functions; the ports are calls to services |
| `proto/`, `gen/` | none | nothing | New |
| `dialect` (`api.go`) | `ai/types.ts` 425-668: roles `system`, `user`, `assistant`, `toolResult`; content `text` (with signature), `thinking` (with signature, `redacted`), `toolCall`, `image` | The vocabulary: every legacy role and content kind has a block kind; signatures are opaque bytes that are never re-encoded; tool names keep the legacy form, `mcp__<server>__<tool>` included | DV-16: the image block is a reference (section 7) |
| `dialect/stepwire` | none | nothing | New |

### 3.2 Request families

| Package | Legacy sources | Exact | Changed or new |
| --- | --- | --- | --- |
| `dialect/openaichat` | `ai/api/openai-completions.ts` (1,784), `ai/providers/compat-schema.ts` (721), `ai/api/transform-messages.ts` (256), `ai/utils/transcript.ts` (263), `ai/utils/sanitize-unicode.ts` | Request bodies for the conversations of `conformance/dialect/` (JSON-equal after the listed transport fields are removed), under the compatibility flags `thinkingFormat`, `promptCacheKeyMode`, `maxTokensField`, `supportsStrictMode`, `sendSessionAffinityHeaders` only; history repair (section 4.2); the texts of `conformance/texts/dialect/` | The legacy adapter builds the body through a vendor SDK each turn; the family writes bytes itself and fixes key order. A system or tool change is appended, never folded into the first message. Surrogate cleanup runs once per piece. Cache key and session affinity are on from the connection record (TS8). Other flags and the other 42 providers: dropped (section 6) |
| `dialect/anthropic` | `ai/api/anthropic-messages.ts` (2,019), `ai/api/transform-messages.ts`, `ai/utils/transcript.ts` | Request bodies of `conformance/dialect/`; cache mark placement (system prompt, last tool, newest message, previous turn; at most 4); thinking-signature replay; the deferred placeholder tool (`conformance/texts/dialect/deferred_placeholder_*.txt`); error results with images split as `image_after_results.txt` and `image_error_caption.txt` | As above. Subscription sign-in mode, message threads, federation and server-side fallback models: dropped |
| `dialect/sse` | `ai/api/anthropic-messages.ts` 637-806 (own stream parser), the stream handling of `ai/api/openai-completions.ts`, `ai/utils/streaming-json.ts` (559), `ai/utils/json-parse.ts` (149) | Every recorded stream of `conformance/dialect/` gives the recorded events when it is cut at every byte; the partial tool-argument results of `conformance/json/` | The events are the engine's neutral events, not the legacy `AssistantMessageEvent` objects |
| Error classes (in `dialect`) | `ai/utils/overflow.ts` (195), `ai/utils/retry.ts` 1-157 (patterns) | The table "error text to class" of `conformance/dialect/` | DV-09: when a call is repeated |

### 3.3 Prompt, tools, loop

| Package | Legacy sources | Exact | Changed or new |
| --- | --- | --- | --- |
| `prompt` | `ca/core/system-prompt.ts` (228), `ca/core/skills.ts` 358-397, `ai/utils/text.ts` 15-40, `ai/utils/transcript.ts`, `agent/agent-loop.ts` 335-400 (tool declaration changes) | Section texts and order (`conformance/prompt/`, `conformance/texts/prompt/`, FG17); section patches arrive as later messages; tool order is stable; old messages are never rewritten | DV-07: two part lists (server, command line). New: the fixed prefix built once, pieces encoded once, cache marks, tool loading forms (FG20, RC91) |
| `toolcall` | `agent/agent-loop.ts` 480-780 (batch, prepare, execute, finish), `agent/types.ts` 58-160, 424-511 | Results in call order; an answer cut by the output limit runs no call and each call gets `loop/output_limit_skipped.txt`; unknown tool gives `loop/tool_not_found.txt`; a blocked call gives its reason or `loop/blocked.txt`; a batch ends the run only when every result says `terminate` | DV-01, DV-03, DV-15. New: keys, digests, the change-row flow, the match of a second attempt |
| `toolcall/schema` | `schema/coerce.ts` (590), `schema/checks.ts`, `schema/explain.ts`, `ai/utils/validation.ts` (69), `ai/utils/json-parse.ts`, `ai/utils/streaming-json.ts` | The coercion and validation tables of `conformance/schema/` (a number sent as text, one value for an array, `null` for a left-out optional property); the error line `loop/validation_error_line.txt`; `loop/invalid_arguments.txt`. Arguments are validated on a copy; a change made by the before-call hook is not validated again | DV-05. A `pattern` of a tool's schema is matched with Go's `regexp` only |
| `engine` | `agent/agent-loop.ts` (952), `agent/agent.ts` (623), `agent/types.ts` (551) | Event order and transcript of `conformance/loop/`: start, turn start, message pairs, tool events, results in call order, turn end, end; steering is read at the start, after each turn and once more after the next turn was prepared; follow-ups only when the run would stop; an `error` or `aborted` answer ends the run and leaves the queues; "Operation aborted" results keep the transcript complete (`loop/aborted.txt`) | DV-01 to DV-04, DV-09 to DV-13. A message is held once as its encoded piece; messages have ids, object identity is never used |
| `engine/lifecycle`, `engine/recovery`, `engine/sandbox`, `engine/external` | none (the legacy run lives in memory: `agent/agent.ts` 195-236) | nothing | New |
| `engine/compact`, `engine/compact/policy` | `ca/core/compaction/compaction.ts` (1,104), `ca/core/compaction/utils.ts` (164), `ca/core/messages.ts` 11-17, 176-183, `ca/core/agent-session.ts` 877, 939, 3175 (where it starts) | Cut points for a given threshold; keep the last 20,000 tokens; reserve 16,384; a tool result is cut to 2,000 characters in the text to summarize; one summary call, two when the cut falls inside a turn; the summary prompts and frames (`conformance/texts/compaction/`); the file lists appended to a summary; one compact-and-retry per user message after an overflow | DV-08, DV-02. TS5: the summary may continue the cached prefix. The estimate is calibrated from reported usage (FG21, TS9); legacy: reported usage plus characters divided by 4 (`compaction.ts` 298-344) |
| `ee/saving` | `ee/src/token-saving/context.ts` (186), `read-cache.ts` (103), `trim.ts` (113), `routing.ts` (97), `text.ts`, `index.ts` | Pruning stages at 50% and 75% of the limit; keep share 40%; results under 200 tokens and the last 2 results are never pruned; a batch must free `max(1000, 5% of the limit)` tokens and, in stage 1, 2 times what must be cached again; read cache: the second identical read gives the note, the third the body; trimming from 60 lines, last 20 lines and at most 30 error lines kept; the note texts (section 4.4); `conformance/context/` | The legacy read cache and trimmer read the local disk. Here the content hash comes from the tool host's result and the full output is a reference. Trimming applies to every tool, not only to the shell. Under the `ee` licence |

### 3.4 Storage and state

| Package | Legacy sources | Exact | Changed or new |
| --- | --- | --- | --- |
| `journal`, `journal/mem` | `ca/core/session-manager.ts` 41-180 (entry types) | An entry body can carry each of the eleven session entry types (section 4.1), so that a run record exports to a session file | New: positions, epochs, sealing, `Fold`, `Pack`, `Unpack` |
| `runstate`, `runstate/mem`, `shard` | none | nothing | New |
| `session` | `ca/core/session-manager.ts` (2,051), `packages/coding-agent/docs/session-format.md`, `ca/core/messages.ts` 76-183 | Session file version 3, read and written byte for byte; versions 1 and 2 migrated while reading (`session-manager.ts` 341); unknown `custom` entries survive; the projection: `context_edit` and `compaction` entries applied, `bashExecution`, `branchSummary`, `compactionSummary` and `custom` messages turned into user messages with the texts of `conformance/texts/session/` and `compaction/*_prefix.txt`, `*_suffix.txt`; `conformance/session/` | New: `FromRunRecord`. `Raw` is never re-encoded |

### 3.5 Hosts

| Package | Legacy sources | Exact | Changed or new |
| --- | --- | --- | --- |
| `rpc` | `ca/modes/rpc/managed/` (14 files; `managed-rpc-server.ts` 1,852, `contract-schemas.ts` 3,174, `approvals.ts` 340, `checkpoints.ts` 195, `path-policy.ts` 110), `packages/coding-agent/docs/rpc-managed.md`, `ca/modes/rpc/jsonl.ts` | Protocol `veyra.fingers.rpc.v1`: the messages of `contract-schemas.ts`; the golden transcripts of `conformance/rpc/` (approval rules, checkpoint fork, cost limit, model error, relay of memory and telemetry as far as kept); the denial texts `conformance/texts/loop/denied*.txt` | DV-14. Process exits only in `cmd/` |
| `local` | `ca/core/sdk.ts`, `ca/core/model-registry.ts` (how a model and its key are found), `ai/env-api-keys.ts` | A connection names an environment variable; the key is read per call | New. No sign-in flows, no key chain, no model catalogue |
| `cmd/fingers` | `ca/modes/print-mode.ts` (184), `ca/modes/json-event.ts` (61), `ca/modes/rpc/managed/`, `ca/core/resource-loader.ts` (loading of `AGENTS.md` and `SKILL.md` as text) | `run --json` emits the event order of the loop corpus; `rpc --managed`; session files | New small command line: `run`, `rpc --managed`, `chat`, `session show`, `session export`. Settings come from flags and one file. Everything else of the legacy command line: dropped (section 6) |
| `cmd/fingers-dev`, `cmd/fingers-sim`, `server` | none | nothing | New |
| `fake` | `ai/providers/faux.ts` (732): the scripted provider | The meaning of a scripted answer (text, tool call, stop reason, error) as the scenarios of `conformance/loop/` use it | New: a player for scenario files; in-memory ports |
| `sim/*`, `bench/*` | none | nothing | New |

### 3.6 Rust crates

| Crate, module | Legacy sources | Exact | Changed or new |
| --- | --- | --- | --- |
| `fingers-tools` `text` | `ca/core/tools/truncate.ts` (302), `output-accumulator.ts` (260), `ca/core/bash-executor.ts` | Head and tail truncation at 2,000 lines or 50 KiB (51,200 bytes), whichever comes first; a first line above the byte limit; the partial last line of a tail; the size texts; the rolling tail; never a split UTF-8 sequence | One implementation in place of three legacy copies of output capture. ANSI sequences are removed (TS7) |
| `fingers-tools` `edit` | `ca/core/tools/edit.ts` (221), `edit-diff.ts` (732) | Matching: exact first, then the fuzzy form (`edit-diff.ts` 71-98: NFKC, trailing white space of each line removed, typographic quotes, dashes and spaces made ASCII); every edit matches the original file, not the result of an earlier edit; unique and non-overlapping; a byte order mark and the line endings of untouched lines are kept; the old single-edit arguments `oldText`, `newText` at the top level are accepted (`edit.ts` 98-129); diff text with 4 context lines; all texts of `conformance/texts/tools/edit/` | nothing |
| `fingers-tools` `search_format` | `ca/core/tools/grep.ts` 220-317, `find.ts` 146-170, 321-343, `ls.ts` 108-161 | Line forms, limits (100 matches, 1,000 results, 500 entries; a limit below 1 counts as 1), lines cut at 500 characters, notices and their frame, the byte limit, the empty results | DV-06 (both forms are implemented) |
| `fingers-tools` `policy` | `ca/modes/rpc/managed/path-policy.ts` (110), `ca/core/tools/path-utils.ts` (118) | The allow rules and the two refusal texts; a path is checked logically and after links are resolved | Check and use are one step: a file is opened relative to a directory handle, with no second lookup by name |
| `fingers-tools` `read`, `write`, `ls` | `ca/core/tools/read.ts` (363), `write.ts` (96), `ls.ts` (175) | Arguments, output text and notes (`conformance/tools/`, `conformance/texts/tools/`); `read` counts lines as a split at line feeds; an offset beyond the end is an error; `write` creates parent folders; `ls` sorts without case, marks folders with `/`, lists dot files | `read` of a window does not load the whole file. Images: section 7 |
| `fingers-tools` `grep`, `find` | `ca/core/tools/grep.ts` (337), `find.ts` (368) | The results that `rg` and `fd` give today with the legacy arguments: hidden files searched, ignore files honoured, no user configuration, a leading `./` of a glob dropped, literal and case options, context lines | The search runs in the process with the search libraries; no child process. The legacy errors about a missing or failing `rg` or `fd` do not exist |
| `fingers-tools` `bash` | `ca/core/tools/bash.ts` (476), `output-accumulator.ts` | Output capture and notes; the status texts; a non-zero exit code is an error result with the output; `(no output)`; a timeout in seconds, checked as legacy | The child's environment is an allow list. The whole process group is ended. Results are stored per id. `powershell.ts` and Windows paths: dropped |
| `fingers-toolhost` | none | nothing | New: `toolhost.v1` |

## 4. What is carried over exactly

### 4.1 Formats

| Format | Legacy source | Carried by |
| --- | --- | --- |
| Message roles and content kinds | `ai/types.ts` 425-668 | `dialect`, `session` |
| Provider signatures on text and thinking, kept as opaque bytes | `ai/types.ts` 425-668 | `dialect`, `session`, `journal` |
| System messages as state: `content`, named `sections`, `toolsAdded`, `toolsRemoved`; replay gives the prompt and the tool list | `ai/types.ts` 570, `ai/utils/transcript.ts` | `prompt`, `session` |
| Session file version 3: one JSON object per line; header `session`; entry types `message`, `thinking_level_change`, `model_change`, `usage`, `compaction`, `branch_summary`, `custom`, `label`, `session_info`, `custom_message`, `context_edit` | `ca/core/session-manager.ts` 41-180, `packages/coding-agent/docs/session-format.md` | `session`, `journal` |
| Tool contract: any JSON Schema as arguments; `content` for the model; `details` and `structuredContent` for programs; `isError`; `terminate` | `agent/types.ts` 424-511 | `toolcall`, `port` |
| Event order of a run | `agent/types.ts` 528-551 | `engine`, `rpc`, `cmd/fingers` |
| Managed RPC v1 messages | `ca/modes/rpc/managed/contract-schemas.ts` | `rpc` |
| Tool names: `bash`, `read`, `edit`, `write`, `grep`, `find`, `ls`; gateway tools as `mcp__<server>__<tool>` | `ca/core/tools/index.ts` | `toolcall`, `fingers-tools` |

### 4.2 Behaviour that is easy to lose

- **History repair** (`ai/api/transform-messages.ts` 91-256): reasoning of another model is dropped; tool-call
  ids are made valid for the target; failed turns are skipped; a tool call without a result gets the result
  `conformance/texts/dialect/no_result.txt` as an error, per request, and a system message that falls between
  a call and its results is sent after the results.
- **Images for a model without image input** are replaced by `image_omitted_user.txt` or
  `image_omitted_tool.txt`; a run of images gives one placeholder.
- **Arguments are coerced before validation**, and the tool gets the coerced copy.
- **A truncated answer runs no tool.**
- **Queues survive** an error and an end decision.
- **The edit tool matches against the original file**, so the order of edits in a call does not matter.
- **The line count of `read`** is the count of a split at line feeds: a file that ends with a line feed has
  one more (empty) line.
- **Sizes round ties upward** (`ca/core/tools/truncate.ts` 61-69): one decimal place, and an exact tie goes up.
  1,280 bytes is `1.3KB`. Go's `%.1f` and Rust's `{:.1}` round a tie to even and would write `1.2KB`.

### 4.3 Constants

Each value is a default that the port keeps. "Home" is where it lives after the port.

| Constant | Value | Legacy source | Home |
| --- | --- | --- | --- |
| Output lines kept | 2,000 | `ca/core/tools/truncate.ts` 11 | `fingers-tools` |
| Output bytes kept | 50 KiB (51,200) | `ca/core/tools/truncate.ts` 12 | `fingers-tools` |
| Length of a search line | 500 UTF-16 code units, a surrogate pair is never split (a cut that would split one keeps one unit less) | `ca/core/tools/truncate.ts` 13, 279-285 | `fingers-tools` |
| Default limits: grep, find, ls | 100, 1,000, 500 | `ca/core/tools/grep.ts` 45, `find.ts` 42, `ls.ts` 22 | `fingers-tools` |
| Structured shell output | 1 MiB | `ca/core/tools/bash.ts` 23 | `fingers-tools` |
| Longest shell timeout | 2,147,483.647 s | `ca/core/tools/bash.ts` 21-24 | `fingers-tools` |
| Context lines of an edit diff | 4 | `ca/core/tools/edit-diff.ts` 409 | `fingers-tools` |
| Compaction reserve | 16,384 tokens | `ca/core/settings-defaults.ts` 10 | `engine/compact/policy` (DV-08) |
| Tokens kept after a compaction | 20,000 | `ca/core/settings-defaults.ts` 11 | `engine/compact/policy` |
| Tool result in the text to summarize | 2,000 UTF-16 code units, a surrogate pair is never split (a cut that would split one keeps one unit less) | `ca/core/compaction/utils.ts` 95, 101-104 | `engine/compact/policy` |
| Estimate without usage | characters / 4 (compaction), characters / 3.5 and 4,800 characters per image (requests) | `ca/core/compaction/compaction.ts` 276, 311; `ai/utils/estimate.ts` 15-16 | `core.TokenCounter` default, then calibrated (FG21) |
| Pruning stages | 50% and 75% of the limit | `ee/src/token-saving/context.ts` 38-41 | `ee/saving` |
| Pruning: keep share, smallest result, last results kept | 40%, 200 tokens, 2 | `ee/src/token-saving/context.ts` 44, 47, 49 | `ee/saving` |
| Pruning: rewrite factor | 2 | `ee/src/token-saving/context.ts` 61 | `ee/saving` |
| Pruning: smallest batch | max(1,000 tokens, 5% of the limit) | `ee/src/token-saving/context.ts` 64-66 | `ee/saving` |
| Trimming: from, tail kept, error lines kept | 60 lines, 20, 30 | `ee/src/token-saving/trim.ts` 19-21 | `ee/saving` |
| Children of one sub-agent call, at once | 8, 4 | `ee/src/subagents/engine.ts` 47-48 | none: sub-agents in the process are dropped. Recorded so that a later sub-job tool can keep the bound of 8 per call |
| Task and summary text of a child | 4,000 characters each | `ee/src/subagents/engine.ts` 50-51 | none, as above |
| Session file version | 3 | `ca/core/session-manager.ts` 41 | `session` |
| Cache marks per request (`anthropic_messages`) | at most 4 | `ai/api/anthropic-messages.ts` | `dialect/anthropic` |

Old names that stay, because they are part of cached prompts or of stored turns: the tool name
`__pi_deferred_placeholder__` (`ai/api/anthropic-messages.ts` 223). The prefixes `pi_tool_load_` and `msg_pi_`
(`ai/api/openai-responses-shared.ts` 251, 342) belong to a request family that is not ported; if it is ported
later, they stay too.

### 4.4 Texts outside `conformance/texts/`

The token-saving notes have their source under the `ee` licence. They are ported with `ee/saving`, as data
files in that folder, byte for byte, by the job that ports the code (FX-20):

| Text | Legacy source |
| --- | --- |
| Note that replaces a pruned tool result | `ee/src/token-saving/context.ts` 86-102 |
| Note for a repeated read of an unchanged file | `ee/src/token-saving/read-cache.ts` 35-37 |
| Note of a trimmed shell output | `ee/src/token-saving/trim.ts` 99 |

## 5. What changes on purpose

The list is [`conformance/DEVIATIONS.md`](../../conformance/DEVIATIONS.md). In one line each:

| Id | Change | Reaches |
| --- | --- | --- |
| DV-01 | Reads together, at most 10; changes alone, in call order | `toolcall`, `engine` |
| DV-02 | A stop acts within 2 s; no compaction or model call after it | `engine`, `engine/compact` |
| DV-03 | Limits in the loop: 200 turns, repeated calls (3rd warns, 5th stops), a notice at 80% | `engine`, `toolcall` |
| DV-04 | All queued steering messages together | `engine` |
| DV-05 | Short validation errors | `toolcall/schema` |
| DV-06 | Search results grouped by file | `fingers-tools` |
| DV-07 | Server prompt without documentation pointers and environment hint | `prompt` |
| DV-08 | Compaction threshold from the model record | `engine/compact` |
| DV-09 | Retry only before the first part of an answer | `engine`, `local` |
| DV-10 to DV-13 | The legacy faults F1, F2, F4, F5 are not ported (F3 is DV-02) | `engine` |
| DV-14 | The sub-agent transcript of managed RPC is not replayed | `rpc` |
| DV-15 | Errors from outside a tool reach the model as fixed texts | `toolcall` |
| DV-16 | Images stored once and referenced | `dialect`, `journal`, `session` |

## 6. What is dropped

Dropped parts are not ported and have no corpus. Their tests are dropped with them (D4).

| Dropped | Legacy paths | Note |
| --- | --- | --- |
| Terminal UI library and interactive mode | `packages/tui/`, `ca/modes/interactive/` | A Go terminal UI is not scheduled |
| Extension API and loader, package manager, prompt templates, themes, HTML export | `ca/core/extensions/`, `ca/core/package-manager.ts`, `ca/core/prompt-templates.ts`, `ca/core/export-html/` | |
| 42 of 44 providers and their request forms | `ai/providers/` except what `openai-completions` and `anthropic-messages` need; `ai/api/openai-responses*.ts`, `openai-codex-responses.ts`, `bedrock-converse-stream.ts`, `google-*.ts`, `mistral-conversations.ts`, `fingers-messages.ts`, classifiers, image models | More families come later as their own jobs |
| Sign-in flows, subscription logins, key chain, model catalogue and its generator | `ai/auth/`, `ai/cli.ts`, `ca/core/auth-storage.ts`, `ca/core/keychain-auth-storage.ts`, `ca/core/os-keychain.ts`, `packages/ai/catalog/`, `packages/ai/scripts/` | A connection names an environment variable |
| MCP client | `packages/mcp/` | Tools of other servers reach a run through the tool gateway. For the gateway's owner: the legacy cases worth keeping are the tool name form `mcp__<server>__<tool>`, the per-server approval rule, and that server headers never reach the model or a log unredacted (`packages/coding-agent/test/`, the MCP tests) |
| Code mode | `packages/codemode/`, `agent/` examples | Later, as a script engine inside the tool host (TL18). For that job: a script may call tools, at most 200 tool calls per script; the programmatic result shapes of `bash` and `read` (`ca/core/tools/bash.ts` 55-61, `read.ts` 33-36) are the legacy contract for scripts |
| Sub-agents in the process, with git worktrees | `ca/core/subagents/`, `ca/extensions/subagents/`, `ee/src/subagents/`, `ca/modes/rpc/managed/subagents.ts` | DV-14 |
| Sandbox mode of the earlier product, entitlement gate, organization hooks, tier matrix, memory and observability providers, permission manifest | `ca/modes/hands/`, `ca/core/veyra/`, `ca/core/edition/`, `ca/core/memory/`, `ee/src/brain/`, `ee/src/eyes/`, `ee/src/org-hooks/`, `ee/src/tier-matrix.ts`, `manifest/` | |
| Plain RPC mode and its client | `ca/modes/rpc/rpc-mode.ts`, `rpc-client.ts`, `rpc-types.ts` | Managed RPC v1 is the one program interface |
| Branch summaries (writing them) and tree navigation | `ca/core/compaction/branch-summarization.ts` | Reading stays: a `branch_summary` entry of an old session is projected (`session`). The two prompt texts are kept in `conformance/texts/compaction/` with no user |
| Shell tool for Windows, Windows paths | `ca/core/tools/powershell.ts` | |
| Image resizing in `read` | `ca/utils/image-process.ts` | Section 7 |
| The model proxy stream | `agent/proxy.ts` | No caller in the legacy tree |
| Telemetry package, evals, browser tools, cache warmer, savings ledger and report, bug report, crash log | `packages/telemetry/`, `packages/evals/`, `ca/core/browser/`, `ca/core/cache-warmer.ts`, `ca/core/savings-*.ts`, `ca/core/bug-report.ts`, `ca/core/crash-log.ts` | The engine's observability is new |
| Release, packaging and container scripts | `scripts/`, `docker/` | |

## 7. Images in history

Settled by this job. It binds `dialect`, `journal`, `session`, `prompt` and the tool host.

1. **In a run's transcript an image is a reference**, never its bytes:

   | Field | Meaning |
   | --- | --- |
   | media type | as the legacy `mimeType`, for example `image/png` |
   | size | bytes of the image |
   | hash | SHA-256 of the image bytes |
   | locator | where the host keeps the bytes; the default locator is the hash itself |

   The bytes are stored once per run, keyed by the run and the hash. Two blocks of one run with the same bytes
   share them. The store key always includes the run; bytes are never shared between runs or organizations by
   hash alone.
2. **A request is unchanged.** At the place of the block the family writes what the legacy adapter writes:
   the standard base64 text of the bytes, with padding and without line breaks, in the provider's image
   form. The text is the same in every turn, so the cached prefix holds. The engine writes it from the
   stored bytes at request time and does not keep it between requests.
3. **The engine does not look inside an image.** The media type comes from the producer: the tool host for
   `read`, the caller for a person's message. Size and SHA-256 are computed by the component that stores the
   bytes, and a mismatch with a stated hash is an error.
4. **A model without image input** gets the placeholder texts of section 4.2 instead, as legacy.
5. **Session files keep the legacy inline form** (`{"type":"image","data":"<base64>","mimeType":"..."}`),
   read and written byte for byte. `session.FromRunRecord` writes the inline form; reading a session into a
   run stores the bytes and writes the reference.
6. **`read` of an image** returns the note `tools/read/image_note.txt` and the image. The legacy tool resizes
   large images and adds hints to the note; the port does not resize. An image above the size the tool host
   allows gives the text result `tools/read/image_note_failed.txt` with the reason as message.
7. **Old images are not removed by rule.** Whether token saving may replace an old image by a one-line
   reference is a lever of the saver, decided by measurement, not here.

## 8. Open points

| Id | Point | In force until settled |
| --- | --- | --- |
| O-1 | DV-04 has no decision code | DV-04 as written |
| O-2 | The `docs` section names features the Go command line does not have (extensions, themes, the terminal UI) | The command-line part list keeps the section only when the three paths are configured; no default paths are set |
| O-3 | How a caller chooses the search form (DV-06) and whether the host may set an upper time limit for `bash` when the call gives none are fields of the tool host protocol | Proposal to `tools/PROTOCOL.md`; until then the grouped form is the default and a call without a timeout has none |
| O-4 | The order of keys inside the argument schemas as sent | Fixed by the request bodies of `conformance/dialect/`, not by `conformance/texts/` |
| O-5 | The two fixed error texts of DV-15 and the warning and notice texts of DV-03 are new wording | DV-15 as written; DV-03 texts by the owning job |
| O-6 | Largest image the tool host returns from `read` | Set by the tool host's limits; no legacy value |
