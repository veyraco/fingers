# Texts the model sees

This folder holds every text that Fingers puts in front of a model and that the old TypeScript code fixed:
system prompt sections, summary prompts, tool descriptions and argument schemas, truncation notes, error
wordings and the repair text for a tool call without a result. Each text is one file with the exact bytes of
the legacy text. The folder `engine/` holds the texts that the old code did not have (see "New texts"
below). Go reads the files through the package `conformance/texts` (`texts.Get`), which embeds this folder;
the module `dialect` holds checked copies of `dialect/`; Rust includes the files (`include_str!`). No Go or
Rust source repeats one of these texts as a string of its own, with one exception: `session/texts.go` holds the
texts around a session entry cut at their placeholders; `TestTexts` compares them with the files.

The wording is behaviour that models were evaluated with, and some of it is part of prompts that providers
cache and of turns that sessions store. Do not improve it. A changed byte is a change of behaviour and needs
an entry in [`../DEVIATIONS.md`](../DEVIATIONS.md).

## Format `fingers.texts.v1`

- **One text, one file.** The file holds the UTF-8 bytes of the text and nothing else: no added line feed at
  the end, no byte order mark. A file that ends with a line feed does so because the text does
  (`compaction/summary_prefix.txt`). Line endings are line feeds.
- **Placeholders.** Where the legacy text is a template, each `${...}` expression is written as
  `{{name}}`, with lower-case letters, digits and `_` in the name. No text holds `{{` or `}}` for any other
  reason. Fill a placeholder by replacing every `{{name}}` with its value, once and without reading the
  result again: a value that holds `{{` stays as it is.
- **Constants** are placeholders whose value never changes at run time (`{{max_lines}}` is `2000`).
  `index.json` lists them under `constants` with value and source file. A text with only constant
  placeholders has one fixed rendered form, which is what the model sees.
- **Runtime placeholders** are listed under `runtime` with what they stand for.
- **Argument schemas** (`tools/<tool>/schema.json`) are JSON Schema documents. They are written from the
  schema builder calls of the legacy tool, not copied from a literal, so they are compared **as JSON values**,
  not as bytes: the property order follows the declaration, the order of keys inside an object is not
  fixed here. The bytes a request carries are fixed by the request bodies of `conformance/dialect/`.
- **`index.json`** lists every file:

  | Field | Meaning |
  | --- | --- |
  | `file` | Path below this folder |
  | `source` | Where the text comes from: `PI v1.6.0: <file>`, the file of the project that Fingers is derived from; `scenario <area>/<file>`, the file under `conformance/` that shows it; or `Fingers, kept only here`, a text that PI does not have and that no other file shows. `null`: the old code had no such text ("New texts") |
  | `decision` | Only with `"source": null`: the code of the decision that fixed the wording |
  | `kind` | `schema` for an argument schema; absent for a text |
  | `bytes`, `sha256` | Size and SHA-256 of the file |
  | `users` | The Go packages and Rust crates that use the text. Empty: kept for reference, no user planned |
  | `note` | What a reader must know before using it |

## What the model sees is the composed text

A file is a piece. Several pieces make one tool result or one prompt, and the rule that joins them is
behaviour, fixed by the vectors of `conformance/tools/`, `conformance/prompt/` and `conformance/context/`,
not by this folder. The rules below are stated here so that a reader can place each file.

| Composed text | Pieces and joins | Source |
| --- | --- | --- |
| System prompt | `prompt/preamble.txt`, then each section as `prompt/section_wrapper.txt`, all joined by an empty line. Section order: `tools`, `rules`, `docs`, `addendum`, `project_context`, `skills`, `cwd`, then custom sections | `core/system-prompt.ts` 128-192, `ai/utils/text.ts` 15-21 |
| Section `tools` | `prompt/tools_section.txt` with one `prompt/tool_line.txt` per tool that has a snippet, in the order of the selected tools; `prompt/tools_none.txt` when there is none | `core/system-prompt.ts` 157-160 |
| Section `rules` | One `prompt/rule_line.txt` per rule, joined by a line feed. Order: `rule_bash_file_ops.txt` (only when bash is selected and none of grep, find, ls), the guidelines of each selected tool in tool order, extra guidelines, `rule_concise.txt`, `rule_paths.txt`. A rule is trimmed; a repeated rule is written once | `core/system-prompt.ts` 88-125 |
| Section `project_context` | `prompt/project_context_header.txt` and one `prompt/project_instructions.txt` per file, joined by an empty line | `core/system-prompt.ts` 79-86 |
| Section `skills` | `skills_intro.txt`, one of `skills_use_*.txt`, `skills_resolve.txt`, an empty line, `skills_open.txt`, one `skill_item.txt` per skill, `skills_close.txt`, joined by a line feed; the result is trimmed | `core/skills.ts` 358-388 |
| A later change of a section | `prompt/section_updated.txt` or `prompt/section_removed.txt` per section, joined by an empty line | `ai/utils/text.ts` 28-40 |
| Tool result with notices (grep, find, ls) | the output, then `notices_frame.txt` with the notices joined by a full stop and a space | `core/tools/grep.ts` 299-317 |
| Shell result with a status | the output (or nothing), an empty line, the status text | `core/tools/bash.ts` 386 |
| A size | `tools/common/size_bytes.txt` below 1,024 bytes, `size_kb.txt` below 1,048,576 bytes, else `size_mb.txt` | `core/tools/truncate.ts` 61-69 |
| Summary request | `compaction/conversation_frame.txt`, then `previous_summary_frame.txt` when a summary exists, then `summarize.txt` or `update.txt`, extended by `focus.txt` when a focus was given; system prompt `compaction/system.txt` | `core/compaction/compaction.ts` 714-730 |
| Stored summary shown to the model | `compaction/summary_prefix.txt`, the summary, `compaction/summary_suffix.txt` | `core/messages.ts` 11-17, 176-183 |

Paths in the last column are files of PI v1.6.0 below `packages/coding-agent/src/`, or below `packages/ai/src/` when they
start with `ai/`. The line numbers are those of the copy that Fingers was ported from; in PI they can be a little off.

## New texts: `engine/`

A text that the engine shows a model and that the legacy code never had is a data file under `engine/`, with
the same format as every other file here: placeholders as `{{name}}`, no line feed at the end. Its entry in
`index.json` has `"source": null`, and a `decision`.
The file is its own source: the check compares it with the size and SHA-256 of the index and proves that
every placeholder in it is described under `runtime` or `constants`.

| File | Used for | Deviation |
| --- | --- | --- |
| `engine/tool_service_failed.txt` | The result of a call whose owner did not answer | DV-15 |
| `engine/tool_internal_error.txt` | The result of a call that failed for any other reason than an error the tool reports, a panic of the tool included | DV-15 |
| `engine/repeat_warning.txt` | Appended, after two line feeds, to the result of a call that repeats the calls before it | DV-03 |
| `engine/limit_notice.txt` | One message when a run reaches the notice share of a limit; `{{limit}}` is `turn`, `time`, `token` or `budget` | DV-03 |
| `engine/finish_smaller.txt` | One message when a run that waited for a new quote goes on at the approved size; `{{bound}}` is that size, as the host words it | none, RC80 |
| `engine/output_limit_notice.txt` | One message after an answer that reached a limit inside a tool call | DV-17 |
| `engine/arguments_too_large.txt` | The result of a call whose arguments are above a cap | DV-21 |
| `engine/tool_timeout.txt` | The whole result of `read`, `write`, `edit`, `ls`, `grep` or `find` when its time limit ended the call; no file was changed | DV-20 |
| `engine/memory_late.txt` | One message when the memory core did not arrive in time and the run started without it | none, GR649 |
| `engine/sandbox_replaced.txt` | One message each time a new sandbox took the place of the one the run had | none, GR649 |
| `engine/session_result_missing.txt` | Stands in a session made from a run, for a result that the journal only names | DV-46 |
| `engine/session_image_missing.txt` | Stands in a session made from a run, for an image that the journal only names | DV-46 |
| `engine/earlier_change.txt` | Appended, after two line feeds, to the result of a change that an earlier attempt made to the same target with other arguments; the call itself is not run | none, GR651 |
| `engine/earlier_payment.txt` | The result of a call that moves money and that no person approved, after an earlier attempt made payments that this attempt has not repeated | none, FG58 |
| `engine/tool_result_dropped.txt` | The result of a call that is asked for again after the tool host had to drop its stored result; the call is not run a second time | none, GR679 |
| `engine/tool_calls_waiting.txt` | The result of a call that came while too many others waited in the tool host; the call has not run | none, GR679 |
| `engine/output_not_saved.txt` | Stands in the notes of `bash` in the place of the path, when the complete output could not be written to a file | none, GR679 |
| `engine/edit_not_utf8.txt` | The whole result of `edit` for a file that is not UTF-8; the file was not changed | DV-66 |
| `engine/loop_continues.txt` | The prompt of an external loop that goes on from its mirrored session when nobody said anything | none, FG8 |
| `engine/proof_missing.txt` | The first line of the message when a check found that the job is not done; the missing points follow, one per line | none, FG12 |
| `engine/answer_unfinished.txt` | The missing point when the last answer was cut off and the proof of the job comes later | none, FG12 |
| `engine/compaction_plan.txt` | The plan of the job, behind the summary of a compaction | none, GR658 |
| `engine/compaction_open_points.txt` | What the last check of the result found missing, behind the summary; one line for each point | none, GR658 |
| `engine/grep_literal_hint.txt` | Second line of the error for a pattern of `grep` that would run as plain text | DV-74 |
| `engine/grep_bad_cursor.txt` | The error for a cursor `after` of `grep` without a line number | DV-74 |
| `engine/more_matches.txt` | The notice of a page of `grep` that has a next one; `{{count}}` matches are known | DV-74 |
| `engine/more_results.txt` | The same for `find` | DV-74 |
| `engine/more_entries.txt` | The same for `ls` | DV-74 |
| `engine/no_more_results.txt` | The answer to a cursor that nothing follows | DV-74 |
| `engine/edit_inside_character_single.txt` | The error for a loose match of `edit` that begins or ends inside one character; `{{there}}` is what stands there | DV-76 |
| `engine/edit_inside_character.txt` | The same for one of several edits | DV-76 |
| `engine/grep_schema.json` | The argument schema of `grep`, with `after` | DV-74 |
| `engine/find_schema.json` | The argument schema of `find`, with `after` | DV-74 |
| `engine/ls_schema.json` | The argument schema of `ls`, with `after` | DV-74 |
| `engine/bash_schema.json` | The argument schema of `bash` for a host that limits the time of a command | DV-74 |
| `engine/bash_limits.txt` | Behind the description of `bash` on such a host | DV-74 |
| `engine/tools_similar.txt` | Behind `loop/tool_not_found.txt` when tools have a near name | DV-74 |
| `engine/tool_search_hint.txt` | Behind it when the run has a search tool with something to find | DV-74 |
| `engine/compaction_changes_made.txt` | The changes of the run, behind the summary; one line for each | none, GR658 |
| `engine/compaction_change_times.txt` | Ends the line of a change that was made several times | none, GR658 |
| `engine/compaction_change_unknown.txt` | Ends the line of a change whose outcome nobody knows | none, GR658 |
| `engine/compaction_changes_left_out.txt` | The first line when there are more changes than the model gets | none, GR658 |
| `engine/sandbox_result_unknown.txt` | The result of a call that changes something in the sandbox and got no answer, when a second run could do harm | none, FG33 |
| `engine/sub_job_ended.txt` | One message when a run that waited for its sub-jobs goes on and all of them have ended | none, FG49 |
| `engine/change_not_made.txt` | The result of a call of which a person said that its change was not made | none, FG33 |
| `engine/change_confirmed.txt` | The stored result of a change that a person said was made | none, FG33 |

A new text is added the same way, in the pull request that needs it: the file, its entry with the decision
code, and a description of each new placeholder. The wording of these texts is a first version; it changes
only by a decision, like any other text here.

## Old names stay

Some texts carry the name of the project Fingers is derived from, or other old names:
`dialect/deferred_placeholder_name.txt`, and the identifier prefixes listed in
[`../../docs/port/MAP.md`](../../docs/port/MAP.md), section 4.3. They are part of cached prompts and of stored
turns. Renaming one breaks the cache of every running conversation and the replay of stored sessions, so
they stay byte for byte.

## Not in this folder

- Texts of the token-saving code (the note that replaces a pruned result, the note for a repeated read, the
  note of a trimmed shell output). They are under the `ee` licence, and this folder is MIT.
  They are ported with `ee/saving` and live there. `docs/port/MAP.md`, section 4.4, lists them.
- The wording that classifies provider errors (overflow, retry). It is input the engine matches, not text
  the model sees: `conformance/dialect/`.
- Texts of dropped features: `docs/port/MAP.md`, section 6.
- The grouped search output of DV-06. It is a form, not a text: `../DEVIATIONS.md` defines it and the vectors
  of `conformance/tools/` fix it.

## The check

```sh
python3 conformance/texts/check.py
```

It runs in the `lint` job. It compares every file with its size and SHA-256 in `index.json` and checks that every file is
listed, that every placeholder is described, that a schema is JSON, and that a text has a source or a decision. The texts were
once read out of the old code by a program; that code is not in this repository any more, so the index is what holds their
bytes.

For a new text under `engine/`, write the file and its entry, then run the script with `--write`: it computes `bytes` and
`sha256`. It refuses to do so for a recorded text whose bytes changed.

Go code of the root module reads a text with `texts.Get("<path below this folder>")`; the package embeds the
whole folder, so a new file needs no change of `texts.go`.
