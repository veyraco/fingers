# Porting map

Fingers is ported to Go and Rust from a TypeScript program that began as the PI coding agent, version 1.6.0. This map says,
for every Go package and Rust crate of the target layout, which files of that program it comes from, what it carries
over exactly, what it changes on purpose and what is dropped. A job reads its row before it writes code.

Related files:

- [`conformance/DEVIATIONS.md`](../../conformance/DEVIATIONS.md): every intended difference, numbered `DV-nn`.
- [`conformance/texts/`](../../conformance/texts/README.md): the texts the model sees, byte for byte.
- `conformance/<area>/`: recorded legacy behaviour that the Go and Rust tests replay.

## 1. How to read this map

- Paths are files of PI v1.6.0 (https://github.com/earendil-works/pi). Short forms: `agent/` = `packages/agent/src/`, `ai/` =
  `packages/ai/src/`, `ca/` = `packages/coding-agent/src/`, `schema/` = `packages/schema/src/`.
  Numbers after a file are its length or its lines in the copy that Fingers was ported from. They equal v1.6.0 only for
  a file that [`docs/notes/legacy-references.md`](../notes/legacy-references.md) calls "same". What PI does not have is
  named by the corpus file that recorded it.
- **Exact** means: the format, text, constant or edge case must come out the same, and a corpus or a text
  file proves it. **Changed** names a deviation. **New** means the legacy code has nothing like it; the
  design of the engine defines it and the legacy code is not a source.
- Port behaviour, not structure. The legacy code is one process for one person: objects shared by
  identity, hooks that are functions in the process, a local disk. The engine keeps none of that. Where a
  legacy function exists only because of that shape, it has no row.
- Decision codes (`FG22`, `RC74`, `S-099`, `TL18`) and labels (`D4`, `TS6`) are cited by number only.
- The TypeScript source left this repository with FX-36, after the Go command line had passed the corpus.

## 2. Jobs and their rows

| Job | Rows of section 3 |
| --- | --- |
| FX-08 Module layout guard and repository hygiene | none; it built the Go package `conformance/texts`, through which the root module reads every text (section 4.5) |
| FX-09 Rulings into the map, the deviations and the texts | none; it wrote section 3.7, closed the points of section 8 and added `conformance/texts/engine/` |
| FX-10 Journal core | `journal` |
| FX-11 Run state rules and memory twin | `runstate` |
| FX-12 Simulator kernel | `sim/kernel` |
| FX-13 Family `openai_chat` | `dialect/openaichat`, error classes; section 3.7 |
| FX-14 Family `anthropic_messages` | `dialect/anthropic`, error classes; section 3.7 |
| FX-15 Fakes and recorded model | `fake` |
| FX-16 Prompt builder | `prompt`; section 3.7 |
| FX-17 Tool call planning, validation | `toolcall`, `toolcall/schema` |
| FX-18 Tools, pure parts | `fingers-tools` (text, edit, search_format, policy) |
| FX-19 Session codec | `session` |
| FX-20 Context policy | `engine/compact/policy`, `ee/saving` |
| FX-21 Shard ownership | `shard` |
| FX-22 Run actor and the turn | `engine`; section 3.7 |
| FX-23 Tools on disk and the tool host | `fingers-tools` (read, write, edit, ls, grep, find, bash), `fingers-toolhost` |
| FX-24 Local adapters | `local`; section 3.7 |
| FX-25 Life cycle | `engine/lifecycle` |
| FX-26 Recovery | `engine/recovery` |
| FX-27 Context control and token saving | `engine/compact`, `engine/compact/control`, `engine/compact/facts` |
| FX-28 Sandbox session | `engine/sandbox` |
| FX-29 External loop | `engine/external` |
| FX-30 Server and `fingers-dev` | `server`, `cmd/fingers-dev`, `cmd/fingers-sim` |
| FX-31 Command line and managed RPC | `rpc`, `cmd/fingers` |
| FX-38 `toolhost.v1` amendments | `fingers-toolhost` (the protocol: `tools/PROTOCOL.md`) |
| FX-39 `dialect`: the parts both families share | `dialect/sse`, `dialect` (`fit.go`, `jsonstring.go`), `dialect/texts`, `dialect/stepwire` (the two bounds of its options) |
| FX-45 The rulings of wave 3 | `dialect` (`fault.go`, `limits.go`, `surrogates.go`), `dialect/texts`; the changed rows of section 3, section 4.5, the rows DV-30 to DV-54 of section 5 |
| FX-46 The rulings of wave 3 that touch `toolcall` | `toolcall`; the rows `toolcall` and `toolcall/schema` of section 3.3, section 4.5, the rows DV-38 to DV-40 of section 5 |
| FX-36 The end of the TypeScript tree | none; it wrote the paths of every row anew |

## 3. Packages and crates

### 3.1 Contract packages

| Package | Legacy sources | Exact | Changed or new |
| --- | --- | --- | --- |
| `core` | none | nothing | New: ids, keys, digests, the clock and runtime. The legacy code has no run identity (`agent/types.ts` 107, 495, 514, 528 carry none) |
| `port` | `agent/types.ts` 193-345 (the loop's hooks and injected functions) show *where* the legacy loop asks its host for something | nothing as a signature | New interfaces. The legacy hooks are in-process functions; the ports are calls to services |
| `proto/`, `gen/` | none | nothing | New |
| `dialect` (`api.go`) | `ai/types.ts` 425-668: roles `system`, `user`, `assistant`, `toolResult`; content `text` (with signature), `thinking` (with signature, `redacted`), `toolCall`, `image` | The vocabulary: every legacy role and content kind has a block kind; signatures are opaque bytes that are never re-encoded; tool names keep the legacy form, `mcp__<server>__<tool>` included | DV-16: the image block is a reference (section 7) |
| `dialect/stepwire` | none | nothing | New (section 3.7). The value of the options header has a largest size (`docs/architecture/limits-and-clock.md`), and an option string that is not valid UTF-8 is refused, not sent with a replacement character |

### 3.2 Request families

| Package | Legacy sources | Exact | Changed or new |
| --- | --- | --- | --- |
| `dialect/openaichat` | `ai/api/openai-completions.ts` (1,784), `ai/providers/compat-schema.ts` (721), `ai/api/transform-messages.ts` (256), `ai/utils/transcript.ts` (263), `ai/utils/sanitize-unicode.ts` | Request bodies for the conversations of `conformance/dialect/` (JSON-equal after the listed transport fields are removed), under the compatibility flags `thinkingFormat`, `promptCacheKeyMode`, `maxTokensField`, `supportsStrictMode`, `sendSessionAffinityHeaders` only; history repair (section 4.2) through `dialect.Fit`, with tool-call ids made valid in `EncodePiece`; the texts of `conformance/texts/dialect/`, read from `dialect/texts`; the argument schemas in the key order of the recorded bodies, an empty `required` included; every recorded stream of the family in `conformance/dialect/streams/` gives the recorded events when it is cut at every byte; where `conformance/dialect/engine/<stream name>.json` exists, that file holds the expected events (DV-17, DV-18) | **The model step, section 3.7.** The legacy adapter builds the body through a vendor SDK each turn; the family writes bytes itself, through `dialect.AppendJSONString` for every string, and fixes key order. A system or tool change is appended, never folded into the first message. Surrogate cleanup runs once per piece. Cache key and session affinity are on from the connection record (TS8). DV-17 in its reader. Other flags and the other 42 providers: dropped (section 6) |
| `dialect/anthropic` | `ai/api/anthropic-messages.ts` (2,019), `ai/api/transform-messages.ts`, `ai/utils/transcript.ts` | Request bodies of `conformance/dialect/`; cache mark placement (system prompt, last tool, newest message, previous turn; at most 4); thinking-signature replay; the deferred placeholder tool (`conformance/texts/dialect/deferred_placeholder_*.txt`); error results with images split as `image_after_results.txt` and `image_error_caption.txt`; every recorded stream of the family in `conformance/dialect/streams/` gives the recorded events when it is cut at every byte; where `conformance/dialect/engine/<stream name>.json` exists, that file holds the expected events (DV-17, DV-18) | As above, and section 3.7. DV-17, DV-18 in its reader. Subscription sign-in mode, message threads, federation and server-side fallback models: dropped |
| `dialect/sse` | `ai/api/anthropic-messages.ts` 637-806 (own stream parser), the stream handling of `ai/api/openai-completions.ts` | Every recorded stream of `conformance/dialect/streams/` gives the same server-sent events when it is fed cut at every byte as when it is fed whole | New: one splitter of server-sent events for both families, and nothing else. DV-18: a line ends with LF, CR LF or CR, and a CR at the end of a piece waits for the next piece. It reads no arguments: a reader hands on the pieces of the arguments as they came. The engine's neutral events are made by the reader of each family, not here, and are not the legacy `AssistantMessageEvent` objects |
| `dialect` (`fit.go`) | `ai/api/transform-messages.ts` 91-256 | History repair (section 4.2), as four rules of `dialect.Fit`: reasoning of another model is dropped; an image for a model without image input becomes its placeholder text, one per run of images; a tool call without a result gets `no_result.txt` as an error; a system change between a call and its results moves behind the results | New: one function for both families, run by the caller (`prompt`) before `EncodePiece`. It returns its input slice when nothing changes. A failed answer never reaches it: the engine throws it away and the session projection leaves it out. Making tool-call ids valid stays in each family |
| `dialect` (`fault.go`, `limits.go`, `surrogates.go`) | `ai/utils/overflow.ts`, `ai/utils/retry.ts`, `ai/api/simple-options.ts`, `ai/utils/sanitize-unicode.ts` | The class of every text of `conformance/dialect/errors.json`; the largest output that the context window leaves; halves of surrogate pairs left out (`conformance/json/surrogates.json`) | New: `dialect.Classify`, `dialect.LimitOutput` and `dialect.StripLoneSurrogates`, one of each for both families (GR662). DV-32: one text of the errors |
| `dialect` (`jsonstring.go`) | none as a file: the bytes that JavaScript's `JSON.stringify` writes for a string | Every string in the request bodies of `conformance/dialect/`, and the values of `loop/validation_failed.txt` and `compaction/serialize_argument.txt`: no escaping of `<`, `>`, `&`; U+2028 and U+2029 raw; control characters as the short escapes or `\u00XX` in lower case; a lone surrogate as a lower-case `\udXXX` escape | New: `dialect.AppendJSONString`, the one writer. No package writes bytes that a corpus compares with Go's `encoding/json` |
| `dialect/texts` | `conformance/texts/dialect/` | Copies of its ten files, byte for byte; a test of the package compares them with the folder | New: `dialect` is a module without a requirement and cannot read a file outside itself |
| Error classes (in `dialect`) | `ai/utils/overflow.ts` (195), `ai/utils/retry.ts` 1-157 (patterns) | The table "error text to class" of `conformance/dialect/` | DV-09: the families and the reader classify an error and never repeat a call; only `engine` does (section 3.7) |

### 3.3 Prompt, tools, loop

| Package | Legacy sources | Exact | Changed or new |
| --- | --- | --- | --- |
| `prompt` | `ca/core/system-prompt.ts` (228), `ca/core/skills.ts` 358-397, `ai/utils/text.ts` 15-40, `ai/utils/transcript.ts`, `agent/agent-loop.ts` 335-400 (tool declaration changes) | Section texts and order (`conformance/prompt/`, `conformance/texts/prompt/`, FG17); section patches arrive as later messages; tool order is stable; old messages are never rewritten | DV-07: two part lists (server, command line). The caller of `dialect.Fit`, also when the model of a run changes and the pieces are built again from the journal. New: the fixed prefix built once, pieces encoded once, cache marks, tool loading forms (FG20, RC91) |
| `toolcall` | `agent/agent-loop.ts` 480-780 (batch, prepare, execute, finish), `agent/types.ts` 58-160, 424-511, `ca/core/tools/edit.ts` 98-129 (the repair of the `edit` arguments) | Results in call order; an answer cut by the output limit runs no call and each call gets `loop/output_limit_skipped.txt`; unknown tool gives `loop/tool_not_found.txt`; a blocked call gives its reason or `loop/blocked.txt`; a batch ends the run only when every result says `terminate`; the three odd forms of the `edit` arguments are repaired as legacy: `edits` sent as a JSON string, one edit object in place of the list, `oldText` and `newText` at the top level | DV-01, DV-03, DV-15, DV-21, DV-22, DV-38, DV-40. **Planning** of every call of an answer, in call order, before journal write 1: repair, coercion, validation, the argument caps (DV-21), the plan of the tool's owner, the key and the digest. The repair is one table "tool name to repair function", applied before coercion and validation; today it has the one entry `edit`; tools of the tool gateway have none. The repaired arguments are what is validated, digested, journaled and sent. **The schedule** of the groups runs inside `Deps.Run`, one call of `Run` per answer; the check before the start of each group is the field `Deps.Check`, which the engine supplies and which cannot change arguments. The texts of DV-03, DV-15 and DV-21 come from `conformance/texts/engine/`. New: keys, digests, the change-row flow, the match of a second attempt |
| `toolcall/schema` | `schema/coerce.ts` (590), `schema/checks.ts`, `schema/explain.ts`, `ai/utils/validation.ts` (69), `ai/utils/json-parse.ts` (149), `ai/utils/streaming-json.ts` (559) | The coercion and validation tables of `conformance/schema/` (a number sent as text, one value for an array, `null` for a left-out optional property); the partial tool-argument results of `conformance/json/`; the error line `loop/validation_error_line.txt`; `loop/invalid_arguments.txt`. Arguments are validated on a copy; a before-call check never changes arguments (DV-22) | DV-05, DV-38, DV-39, DV-40. The incremental parser of tool arguments lives here: it gets the pieces of the arguments as the reader handed them on. The arguments in `loop/validation_failed.txt` are written with `dialect.AppendJSONString`. A `pattern` of a tool's schema is matched with Go's `regexp` only |
| `engine` | `agent/agent-loop.ts` (952), `agent/agent.ts` (623), `agent/types.ts` (551) | Event order and transcript of `conformance/loop/`: start, turn start, message pairs, tool events, results in call order, turn end, end; steering is read at the start, after each turn and once more after the next turn was prepared; follow-ups only when the run would stop; an `error` or `aborted` answer ends the run and leaves the queues; "Operation aborted" results keep the transcript complete (`loop/aborted.txt`) | DV-01 to DV-04, DV-09 to DV-13, DV-17. The only place that repeats a model call (section 3.7). It supplies `toolcall.Deps.Check` (the lease, then the before-call hook) and builds no schedule of its own. A message is held once as its encoded piece; messages have ids, object identity is never used. **Built** by FX-22: [turn.md](../architecture/turn.md) says how it works |
| `engine/lifecycle`, `engine/recovery`, `engine/sandbox`, `engine/external` | none (the legacy run lives in memory: `agent/agent.ts` 195-236) | nothing | New. **Built** by FX-25, FX-26, FX-28 and FX-29: [turn.md](../architecture/turn.md), [ownership.md](../architecture/ownership.md), [sandbox.md](../architecture/sandbox.md) and [external-loop.md](../architecture/external-loop.md) say how they work |
| `engine/compact`, `engine/compact/policy`, `engine/compact/control`, `engine/compact/facts` | `ca/core/compaction/compaction.ts` (1,104), `ca/core/compaction/utils.ts` (164), `ca/core/messages.ts` 11-17, 176-183, `ca/core/agent-session.ts` 877, 939, 3175 (where it starts) | Cut points for a given threshold; keep the last 20,000 tokens; reserve 16,384; a tool result is cut to 2,000 characters in the text to summarize; one summary call, two when the cut falls inside a turn; the summary prompts and frames (`conformance/texts/compaction/`); the file lists appended to a summary; one compact-and-retry per user message after an overflow | DV-08, DV-02, DV-19, DV-52, DV-53. The reserve is the smaller of 16,384 tokens and a quarter of the window, and what stays is 40% of the threshold when that is less than 20,000 tokens (`policy.KeepTokens`, DV-08). TS5: the summary may continue the cached prefix. The estimate is calibrated from reported usage (FG21, TS9), with one learned counter per organization (DV-19); legacy: reported usage plus characters divided by 4 (`compaction.ts` 298-344). The arguments in `compaction/serialize_argument.txt` are written with `dialect.AppendJSONString`. New: `engine/compact/facts` puts what code knows behind a summary: the files, the plan, the open points and the changes (GR658). `engine/compact/control`, **built** by FX-27, asks the model and writes the journal: [compaction.md](../architecture/compaction.md) |
| `ee/saving` | Not in PI. Recorded in `conformance/context/`: `prune.json`, `savings.json`, `read-cache.json`, `trim.json`, `error-lines.json`, `routing.json` | Pruning stages at 50% and 75% of the limit; keep share 40%; results under 200 tokens and the last 2 results are never pruned; a batch must free `max(1000, 5% of the limit)` tokens and, in stage 1, 2 times what must be cached again; read cache: the second identical read gives the note, the third the body; trimming from 60 lines, last 20 lines and at most 30 error lines kept; the note texts (section 4.4); `conformance/context/` | The legacy read cache and trimmer read the local disk. Here the content hash comes from the tool host's result and the full output is a reference. Trimming applies to every tool except `read`, not only to the shell (DV-50, DV-51). Under the `ee` licence. Not ported, until somebody asks: the guidelines on saving in the prompt, and the ledger of saved tokens |

### 3.4 Storage and state

| Package | Legacy sources | Exact | Changed or new |
| --- | --- | --- | --- |
| `journal`, `journal/mem` | `ca/core/session-manager.ts` 41-180 (entry types) | An entry body can carry each of the eleven session entry types (section 4.1), so that a run record exports to a session file | New: positions, epochs, sealing, `Fold`, `Pack`, `Unpack` |
| `runstate`, `runstate/mem`, `shard` | none | nothing | New |
| `session` | `ca/core/session-manager.ts` (2,051), `packages/coding-agent/docs/session-format.md`, `ca/core/messages.ts` 76-183 | Session file version 3, read and written byte for byte; versions 1 and 2 migrated while reading (`session-manager.ts` 341); unknown `custom` entries survive; the projection: `context_edit` and `compaction` entries applied, `bashExecution`, `branchSummary`, `compactionSummary` and `custom` messages turned into user messages with the texts of `conformance/texts/session/` and `compaction/*_prefix.txt`, `*_suffix.txt`; `conformance/session/` | New: `FromRunRecord`. `Raw` is never re-encoded |

### 3.5 Hosts

| Package | Legacy sources | Exact | Changed or new |
| --- | --- | --- | --- |
| `rpc` | Managed RPC is not in PI: `conformance/rpc/contract.json` and the transcripts beside it, `conformance/tools/policy.json`. From PI: `ca/modes/rpc/jsonl.ts` | Protocol `veyra.fingers.rpc.v1`: the messages of `conformance/rpc/contract.json`; the golden transcripts of `conformance/rpc/` (approval rules, checkpoint fork, cost limit, model error, relay of memory and telemetry as far as kept); the denial texts `conformance/texts/loop/denied*.txt`; the path policy, `conformance/tools/policy.json` and the refusal texts `conformance/texts/tools/common/path_*.txt` | **Built** by FX-31, without the command that runs it. DV-14, DV-68 to DV-72. The agent is an interface, `rpc.Host`: the package calls no model and runs no tool. New: the checkpoint format `fingers.session.v1`, a session file of version 3 without damaged lines and without the secrets of the caller; the memory of another run is taken out of every import (`conformance/texts/tools/memory/foreign_result.txt`). Process exits only in `cmd/` |
| `local` | `ca/core/sdk.ts`, `ca/core/model-registry.ts` (how a model and its key are found), `ai/env-api-keys.ts` | A connection names an environment variable; the key is read per call | New. `NewModelStepper` makes one attempt per call and returns the typed error; it never repeats a call (section 3.7). No sign-in flows, no key chain, no model catalogue |
| `cmd/fingers` | `ca/modes/print-mode.ts` (184), `ca/modes/json-event.ts` (61), `conformance/rpc/`, `ca/core/resource-loader.ts` (loading of `AGENTS.md` and `SKILL.md` as text) | `run --json` emits the event order of the loop corpus; `rpc --managed`; session files | New small command line: `run`, `rpc --managed`, `chat`, `session show`, `session export`. Settings come from flags and one file. Everything else of the legacy command line: dropped (section 6) |
| `cmd/fingers-dev`, `cmd/fingers-sim`, `server` | none | nothing | New |
| `fake` | `ai/providers/faux.ts` (732): the scripted provider | The meaning of a scripted answer (text, tool call, stop reason, error) as the scenarios of `conformance/loop/` use it | New: a player for scenario files; in-memory ports |
| `sim/*`, `bench/*` | none | nothing | New. **Built**: `sim/kernel` by FX-12; `bench/turns`, `bench/waiting` and `bench/prefix` by FX-33, `bench/lang` with its Rust twin by FX-35: [the benchmarks](../notes/bench/README.md) |

### 3.6 Rust crates

| Crate, module | Legacy sources | Exact | Changed or new |
| --- | --- | --- | --- |
| `fingers-tools` `text` | `ca/core/tools/truncate.ts` (302), `output-accumulator.ts` (260), `ca/core/bash-executor.ts` | Head and tail truncation at 2,000 lines or 50 KiB (51,200 bytes), whichever comes first; a first line above the byte limit; the partial last line of a tail; the size texts; the rolling tail; never a split UTF-8 sequence | One implementation in place of three legacy copies of output capture. Terminal codes stay in the output, as recorded (`colour-codes` in `conformance/tools/bash.json`). `strip_ansi` and `split_unfinished_ansi` exist for a viewer; no tool calls them |
| `fingers-tools` `edit` | `ca/core/tools/edit.ts` (221), `edit-diff.ts` (732) | Matching: exact first, then the fuzzy form (`edit-diff.ts` 71-98: NFKC, trailing white space of each line removed, typographic quotes, dashes and spaces made ASCII); every edit matches the original file, not the result of an earlier edit; unique and non-overlapping; a byte order mark and the line endings of untouched lines are kept; diff text with 4 context lines; all texts of `conformance/texts/tools/edit/` | The crate accepts the canonical arguments only: `{path, edits: [{oldText, newText}]}`. The odd forms that the legacy tool accepted (`edit.ts` 98-129) are repaired before validation by `toolcall` (section 3.3), so the tool host never sees them (`tools/PROTOCOL.md`: the client has already checked and repaired the arguments). The diff and the first changed line go into `details` of the answer |
| `fingers-tools` `search_format` | `ca/core/tools/grep.ts` 220-317, `find.ts` 146-170, 321-343, `ls.ts` 108-161 | Line forms, limits (100 matches, 1,000 results, 500 entries; a limit below 1 counts as 1), lines cut at 500 characters, notices and their frame, the byte limit, the empty results | DV-06: both forms are implemented; the request field `searchForm` chooses, and an absent field means grouped |
| `fingers-tools` `policy` | `conformance/tools/policy.json` (not in PI), `ca/core/tools/path-utils.ts` (118) | The allow rules and the two refusal texts; a path is checked logically and after links are resolved | Check and use are one step: a file is opened relative to a directory handle, with no second lookup by name |
| `fingers-tools` `read`, `write`, `ls` | `ca/core/tools/read.ts` (363), `write.ts` (96), `ls.ts` (175) | Arguments, output text and notes (`conformance/tools/`, `conformance/texts/tools/`); `read` counts lines as a split at line feeds; an offset beyond the end is an error; `write` creates parent folders; `ls` sorts without case, marks folders with `/`, lists dot files | `read` of a window does not load the whole file. Images: section 7. DV-20: the caller's time limit |
| `fingers-tools` `grep`, `find` | `ca/core/tools/grep.ts` (337), `find.ts` (368) | The results that `rg` and `fd` give today with the legacy arguments: hidden files searched, ignore files honoured, no user configuration, a leading `./` of a glob dropped, literal and case options, context lines | The search runs in the process with the search libraries; no child process. The legacy errors about a missing or failing `rg` or `fd` do not exist |
| `fingers-tools` `bash` | `ca/core/tools/bash.ts` (476), `output-accumulator.ts` | Output capture and notes; the status texts; a non-zero exit code is an error result with the output; `(no output)`; a timeout in seconds, checked as legacy | DV-20: the caller always sends an upper time limit, the smaller of it and the model's `timeout` wins, and a call that the caller's limit ends gets the legacy timeout text with that limit in seconds. The child's environment is an allow list. The whole process group is ended. Results are stored per id. `powershell.ts` and Windows paths: dropped |
| `fingers-toolhost` | none | nothing | New: `toolhost.v1` (`tools/PROTOCOL.md`). The `id` of a call is the text form of the engine's tool key |

### 3.7 The model step

How a model call is built and sent differs from the legacy shape in five ways. The rows of `dialect/openaichat`,
`dialect/anthropic`, `prompt`, `engine` and `local` follow this section. A port of the legacy shape (one body
per turn, a retry inside the adapter) is a fault.

| # | The legacy code does | The port does |
| --- | --- | --- |
| 1 | The adapter builds one request body per turn, with the options inside it (`ai/api/openai-completions.ts`, `ai/api/anthropic-messages.ts`) | `EncodePrefix` once per manifest and `EncodePiece` once per block turn the content into finished bytes. `Assemble` returns the named sections (`tools`, `system` where the family has one, `messages`) and writes no option. `Frame` writes the body around the sections at the last hop and only concatenates |
| 2 | Model id, largest output, thinking, sampling and cache key are fields of that body | They travel in headers of `dialect/stepwire` (`Veyra-Options`, `Veyra-Max-Output`), never in a section. No hop before the last one reads the content |
| 3 | A failed call is repeated by the retry helper around the adapter (`ai/utils/retry.ts` 158-289) | Retry lives in `engine` only (DV-09). `local.NewModelStepper` makes one attempt per call and returns the typed error. The families and the reader classify an error; they never repeat a call |
| 4 | The answer ends with the provider's stop reason, and a half tool call is ended like a whole one | The reader reports why an answer ended: end of turn, tool calls, largest output, the provider's time limit, refused. A tool call that the answer did not finish is dropped (DV-17) |
| 5 | The adapter learns from the role of a message what it is | A family gets no role hint. What a block is stands in `Block.Kind` and `Block.Author` |

Before a block is encoded, `dialect.Fit` makes it fit the model (section 3.2). When the model of a run changes,
the pieces are built again from the journal through `Fit`; the prefix is built again then anyway. The lifetime
of a cache mark is fixed when the prefix is built and changes only when the prefix is built again.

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
| Managed RPC v1 messages | `conformance/rpc/contract.json` (not in PI) | `rpc` |
| Tool names: `bash`, `read`, `edit`, `write`, `grep`, `find`, `ls`; gateway tools as `mcp__<server>__<tool>` | `ca/core/tools/index.ts` | `toolcall`, `fingers-tools` |

### 4.2 Behaviour that is easy to lose

- **History repair** (`ai/api/transform-messages.ts` 91-256): reasoning of another model is dropped; tool-call
  ids are made valid for the target; failed turns are skipped; a tool call without a result gets the result
  `conformance/texts/dialect/no_result.txt` as an error, per request, and a system message that falls between
  a call and its results is sent after the results. In the port: `dialect.Fit` for all of it except two
  points. The ids are made valid by each family's `EncodePiece`. A failed turn never becomes a block: the
  engine throws a failed answer away, and `session` leaves a failed turn out when it reads an old session.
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
| Longest shell timeout | 2,147,483.647 s | `ca/core/tools/bash.ts` 21-24 | `fingers-tools`; the command line sends it as the caller's limit, 2,147,483,647 ms (DV-20) |
| Context lines of an edit diff | 4 | `ca/core/tools/edit-diff.ts` 409 | `fingers-tools` |
| Compaction reserve | 16,384 tokens | `ca/core/settings-defaults.ts` 10 | `engine/compact/policy` (DV-08: at most a quarter of the window) |
| Tokens kept after a compaction | 20,000 | `ca/core/settings-defaults.ts` 11 | `engine/compact/policy` (DV-08: at most 40% of the threshold) |
| Tool result in the text to summarize | 2,000 UTF-16 code units, a surrogate pair is never split (a cut that would split one keeps one unit less) | `ca/core/compaction/utils.ts` 95, 101-104 | `engine/compact/policy` |
| Estimate without usage | characters / 4 (compaction), characters / 3.5 and 4,800 characters per image (requests) | `ca/core/compaction/compaction.ts` 276, 311; `ai/utils/estimate.ts` 15-16 | Not carried as numbers (DV-19). `core.TokenCounter`: bytes divided by a factor that starts at 4.0 bytes per token and is learned from reported usage (FG21), one `core.LearnedCounter` per organization; an image counts as 1,400 tokens until usage is reported (`engine/compact/policy`). The division by 3.5 is dropped. `conformance/context/estimates.json` keeps the legacy estimate (UTF-16 code units / 4); the test of the structure uses a test counter that counts that way |
| Pruning stages | 50% and 75% of the limit | `conformance/context/prune.json` (not in PI) | `ee/saving` |
| Pruning: keep share, smallest result, last results kept | 40%, 200 tokens, 2 | `conformance/context/prune.json` (not in PI) | `ee/saving` |
| Pruning: rewrite factor | 2 | `conformance/context/prune.json` (not in PI) | `ee/saving` |
| Pruning: smallest batch | max(1,000 tokens, 5% of the limit) | `conformance/context/prune.json` (not in PI) | `ee/saving` |
| Trimming: from, tail kept, error lines kept | 60 lines, 20, 30 | `conformance/context/trim.json` (not in PI) | `ee/saving` |
| Children of one sub-agent call, at once | 8, 4 | Not in PI and not in the corpus | none: sub-agents in the process are dropped. Recorded so that a later sub-job tool can keep the bound of 8 per call |
| Task and summary text of a child | 4,000 characters each | Not in PI and not in the corpus | none, as above |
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
| Note that replaces a pruned tool result | `conformance/context/prune.json` (not in PI) |
| Note for a repeated read of an unchanged file | `conformance/context/read-cache.json` (not in PI) |
| Note of a trimmed shell output | `conformance/context/trim.json` (not in PI) |

### 4.5 Texts and corpus files in code

- Go packages of the root module read a text with `texts.Get("<path>")` of the package `conformance/texts`,
  which embeds the whole folder. No package embeds a text file itself or repeats a text as a string.
- The module `dialect` reads the copies in `dialect/texts`. `dialect.FitTexts` is filled by the caller.
- Rust includes a text with `include_str!` and a path relative to the source file.
- Tests read corpus files by a relative path from their package folder. No corpus file is part of a binary.
- A text with no legacy source is a data file under `conformance/texts/engine/`, listed in the index with its
  decision code: the two error texts of DV-15, the warning and the notice of DV-03, the notice of DV-17, the
  error text of DV-21, the time limit of a file tool (DV-20, GR663), the notices "memory was late" and "sandbox was
  replaced" (GR649), the two texts of a session made from a run (DV-46, GR658), the note on a change of an
  earlier attempt (`engine/earlier_change.txt`, GR651), the three texts of the tools and their host (GR679), the
  refusal of `edit` (DV-66, GR684), the prompt of an external loop that goes on (`engine/loop_continues.txt`, FG8), the
  six texts around the facts behind a summary (`engine/compaction_*.txt`, GR658), the two texts about a job that is
  not done yet (`engine/proof_missing.txt`, `engine/answer_unfinished.txt`, FG12), the result of a payment that no person
  approved after one of an earlier attempt (`engine/earlier_payment.txt`, FG58), the notice that the sub-jobs of a run
  have ended (`engine/sub_job_ended.txt`, FG49), and the two about a change that a person answered for
  (`engine/change_not_made.txt`, `engine/change_confirmed.txt`, FG33).
- `dialect/anthropic` also holds copies of `prompt/section_updated.txt` and `prompt/section_removed.txt`; a test
  compares them.
- `session/texts.go` holds the texts around a session entry cut at their placeholders; `TestTexts` compares them
  with the files.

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
| DV-08 | Compaction threshold from the model record; 20,000 tokens stay word for word, or 40% of the threshold when that is less | `engine/compact`, `engine/compact/policy` |
| DV-09 | Retry only before the first part of an answer | `engine` (repeats); `dialect`, `local` (classify only) |
| DV-10 to DV-13 | The legacy faults F1, F2, F4, F5 are not ported (F3 is DV-02) | `engine` |
| DV-14 | The sub-agent transcript of managed RPC is not replayed | `rpc` |
| DV-15 | Errors from outside a tool reach the model as fixed texts | `toolcall` |
| DV-16 | Images stored once per run and referenced | `dialect`, `journal`, `session` |
| DV-17 | A tool call that the answer did not finish is never handed on | `dialect/openaichat`, `dialect/anthropic`, `engine` |
| DV-18 | Two faults of the legacy stream reader are not ported | `dialect/sse`, `dialect/anthropic` |
| DV-19 | Token estimate: bytes with a learned factor, per organization and model | `engine/compact/policy`, `engine` |
| DV-20 | A tool call always has an upper time limit | `fingers-tools`, `fingers-toolhost`, `engine/sandbox`, `local` |
| DV-21 | The arguments of a tool call have a largest size | `toolcall` |
| DV-22 | A before-call check never changes the arguments | `toolcall`, `engine` |
| DV-30 | A signature of reasoning that arrives without a text is kept | `dialect/openaichat` |
| DV-31 | The moving cache marks of `openai_chat` keep the default lifetime | `dialect/openaichat` |
| DV-32 | No branch on a provider's name: ids of tool calls, one error text | `dialect`, `dialect/openaichat` |
| DV-33 | A stop reason of the provider is a stop, not an error | `dialect/openaichat`, `dialect/anthropic`, `engine`, `engine/compact` |
| DV-34 | The moving cache marks of `anthropic_messages` keep the default lifetime | `dialect/anthropic` |
| DV-35 | A user message is always a list of blocks; a blank text beside an image is left out | `dialect/anthropic` |
| DV-36 | A thinking budget is part of the largest output; a forced tool switches it off | `dialect/anthropic` |
| DV-37 | An `api_error` inside a stream is one to repeat | `dialect/anthropic` |
| DV-38 | Arguments without a canonical form are refused; an error about arguments does not repeat them | `toolcall`, `toolcall/schema` |
| DV-39 | A pattern that Go cannot express is not checked; formats beyond ASCII are checked loosely | `toolcall/schema` |
| DV-40 | The schema check has limits and one reading for every schema | `toolcall/schema`, `toolcall` |
| DV-42 | The diff of a very large edit is not always the shortest | `fingers-tools` |
| DV-46 | A session made from a run names what the journal does not hold | `session` |
| DV-50 | A repeated read is known by the hash of the file and by its arguments | `ee/saving` |
| DV-51 | Long output is trimmed for every tool except `read`, by lines and by bytes, when the whole can be read again | `ee/saving` |
| DV-52 | The cut sees only what the model sees | `engine/compact/policy` |
| DV-53 | An answer without text is no summary | `engine/compact/policy` |
| DV-54 | A system change for a provider without system messages in a conversation arrives as a notice | `prompt`, `engine` |
| DV-62 | A picture is sent as it is, or not at all: at most 8,000 pixels on a side | `fingers-tools` |
| DV-63 | A BMP is not sent | `fingers-tools` |
| DV-64 | A command sees only a fixed list of variables | `fingers-tools`, `fingers-toolhost` |
| DV-65 | A search depends on the project alone, and its answer has one order | `fingers-tools` |
| DV-66 | `edit` refuses a file that is not UTF-8 | `fingers-tools` |
| DV-67 | A `write` or `edit` that has begun to replace its file is not cancelled | `fingers-tools`, `fingers-toolhost`, `engine` |
| DV-68 | Managed RPC does the commands one after the other, and what waits is bounded | `rpc` |
| DV-69 | After a limit no command of managed RPC makes a model work, and nobody is asked about a call | `rpc` |
| DV-70 | Managed RPC refuses, or asks about, what two readers could understand differently | `rpc` |
| DV-71 | Forks and checkpoints need a session that stands still, and an import has no memory of another run | `rpc` |
| DV-72 | What managed RPC tells its caller: no piece of a secret in a stream, fewer numbers | `rpc` |
| DV-73 | What the program `fingers` leaves out or does in another way | `cmd/fingers`, `rpc` |

## 6. What is dropped

Dropped parts are not ported and have no corpus. Their tests are dropped with them (D4).

| Dropped | Legacy paths | Note |
| --- | --- | --- |
| Terminal UI library and interactive mode | `packages/tui/`, `ca/modes/interactive/` | A Go terminal UI is not scheduled |
| Extension API and loader, package manager, prompt templates, themes, HTML export | `ca/core/extensions/`, `ca/core/package-manager.ts`, `ca/core/prompt-templates.ts`, `ca/core/export-html/` | |
| 42 of 44 providers and their request forms | `ai/providers/` except what `openai-completions` and `anthropic-messages` need; `ai/api/openai-responses*.ts`, `openai-codex-responses.ts`, `bedrock-converse-stream.ts`, `google-*.ts`, `mistral-conversations.ts`, `fingers-messages.ts`, classifiers, image models | More families come later as their own jobs |
| Sign-in flows, subscription logins, key chain, model catalogue and its generator | `ai/auth/`, `ai/cli.ts`, `ca/core/auth-storage.ts`, a key chain that PI does not have, `packages/ai/catalog/`, `packages/ai/scripts/` | A connection names an environment variable |
| MCP client | `packages/mcp/` | Tools of other servers reach a run through the tool gateway. For the gateway's owner: the legacy cases worth keeping are the tool name form `mcp__<server>__<tool>`, the per-server approval rule, and that server headers never reach the model or a log unredacted (`packages/coding-agent/test/`, the MCP tests) |
| Code mode | `packages/codemode/`, `agent/` examples | Later, as a script engine inside the tool host (TL18). For that job: a script may call tools, at most 200 tool calls per script; the programmatic result shapes of `bash` and `read` (`ca/core/tools/bash.ts` 55-61, `read.ts` 33-36) are the legacy contract for scripts |
| Sub-agents in the process, with git worktrees | Not in PI. One transcript is left: `conformance/rpc/subagents.jsonl` | DV-14 |
| Sandbox mode of the earlier product, entitlement gate, organization hooks, tier matrix, memory and observability providers, permission manifest | Not in PI | |
| Plain RPC mode and its client | `ca/modes/rpc/rpc-mode.ts`, `rpc-client.ts`, `rpc-types.ts` | Managed RPC v1 is the one program interface |
| Branch summaries (writing them) and tree navigation | `ca/core/compaction/branch-summarization.ts` | Reading stays: a `branch_summary` entry of an old session is projected (`session`). The two prompt texts are kept in `conformance/texts/compaction/` with no user |
| Shell tool for Windows, Windows paths | `ca/core/tools/powershell.ts` | |
| Image resizing in `read` | `ca/utils/image-process.ts` | Section 7 |
| The model proxy stream | `agent/proxy.ts` | No caller in the old program |
| Telemetry package, evals, browser tools, cache warmer, savings ledger and report, bug report, crash log | `packages/telemetry/`, `packages/evals/`, `ca/core/cache-warmer.ts`, `ca/core/bug-report.ts`, `ca/core/crash-log.ts` | The engine's observability is new |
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
   large images and adds hints to the note; the port does not resize. The largest image is the limit
   `limits.maxImageBytes` that the caller sends with every call (`tools/PROTOCOL.md`). An image above it,
   one with a side above 8,000 pixels, or one whose size cannot be read gives the text result
   `tools/read/image_note_failed.txt` with the reason as message. The image goes to the run's store by reference
   (point 1), never into a journal entry.
7. **Old images are not removed by rule.** Whether token saving may replace an old image by a one-line
   reference is a lever of the saver, decided by measurement, not here.

## 8. Open points

None is open. Every point that this map raised is closed; the table keeps what was settled.

| Id | Point | State | Settled as |
| --- | --- | --- | --- |
| O-1 | DV-04 had no decision code | closed, GR616 | DV-04 as written; its decision is GR616 |
| O-2 | The `docs` section names features the Go command line does not have (extensions, themes, the terminal UI) | closed, GR620 | The command-line part list keeps the section only when the three paths are configured; no default paths are set. The server list never has it (DV-07) |
| O-3 | How a caller chooses the search form (DV-06), and whether the host may set an upper time limit for `bash` when the call gives none | closed, GR618 | The request field `searchForm` of `toolhost.v1`: `grouped` or `lines`, absent means grouped; the engine and the command line leave it out. Every call has an upper time limit that the caller sets, and for `bash` the smaller of it and the model's `timeout` wins (DV-20) |
| O-4 | The order of keys inside the argument schemas as sent | closed, GR620 | Fixed by the request bodies of `conformance/dialect/`: the families write the schema bytes in the order of the recorded bodies, an empty `required` included. `conformance/texts/tools/*/schema.json` fixes the content |
| O-5 | The two fixed error texts of DV-15 and the warning and notice texts of DV-03 were new wording | closed, GR619 | Data files under `conformance/texts/engine/`, listed in the index with their decision code (section 4.5) |
| O-6 | Largest image the tool host returns from `read` | closed, GR620 | The limit `limits.maxImageBytes`, which the caller always sends; the default and the bound are in `docs/architecture/limits-and-clock.md`. A larger file gives `tools/read/image_note_failed.txt` |
