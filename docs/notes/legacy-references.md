# Where references to the old TypeScript tree went

Fingers was ported from a TypeScript program that stood in this repository until [FX-36](../built/FX-36.md). Tests, code and
documents named files of it. Each of these references now names one of three things:

1. **A file of PI v1.6.0**, the upstream project (https://github.com/earendil-works/pi), when that version has the file.
2. **A file of the corpus or the id of a scenario**, when PI does not have what is meant. `conformance/loop/identity-081.json`
   names its own scenario for this reason.
3. **`Fingers, kept only here`**, for 25 texts that are neither in PI nor in a scenario: the 22 files of
   `conformance/texts/tools/memory/`, and `denied_expired.txt`, `denied_stopped.txt` and `denied_not_approved.txt` in
   `conformance/texts/loop/`. The files themselves are the only record.

v1.6.0 was found by comparison and not recorded at the time: of all versions of PI it shares the most files byte for byte with
the source that was brought in ([NOTICE](../../NOTICE)).

## What "state" means

| State | Meaning | Files |
| --- | --- | --- |
| same | The old tree and v1.6.0 have the same bytes. Line numbers in the documents are those of v1.6.0 | 39 |
| changed | v1.6.0 has the file, and Fingers had changed it. Line numbers are those of the old copy, so search for the name | 75 |
| not in PI | Fingers had written it. No reference names the file any more; the corpus files beside it, or words, stand there | 26 |

## The files

The paths are those inside the old tree. The last column says where the reference stood; the new one stands at the same place.
For `conformance/loop/` it gives the ids of the scenarios.

| File | State | Referred to in |
| --- | --- | --- |
| `ee/src/subagents/engine.ts` | not in PI | `docs/port/MAP.md` |
| `ee/src/tier-matrix.ts` | not in PI | `docs/port/MAP.md` |
| `ee/src/token-saving/context.ts` | not in PI | `conformance/context/prune.json`, `conformance/context/savings.json`, `docs/port/MAP.md` |
| `ee/src/token-saving/diff-edit.ts` | not in PI | `docs/built/FX-20.md` |
| `ee/src/token-saving/index.ts` | not in PI | `conformance/DEVIATIONS.md`, `docs/built/FX-20.md`, `docs/notes/proposal-FX-20-2.md`, `docs/port/MAP.md` |
| `ee/src/token-saving/read-cache.ts` | not in PI | `conformance/DEVIATIONS.md`, `conformance/context/read-cache.json`, `docs/notes/proposal-FX-20-2.md`, `docs/port/MAP.md` |
| `ee/src/token-saving/routing.ts` | not in PI | `conformance/context/routing.json`, `docs/port/MAP.md` |
| `ee/src/token-saving/text.ts` | not in PI | `docs/port/MAP.md` |
| `ee/src/token-saving/trim.ts` | not in PI | `conformance/DEVIATIONS.md`, `conformance/context/error-lines.json`, `conformance/context/trim.json`, `docs/notes/proposal-FX-20-2.md`, `docs/port/MAP.md` |
| `ee/test/routing.test.ts` | not in PI | `conformance/context/routing.json` |
| `ee/test/save-context.test.ts` | not in PI | `conformance/context/prune.json`, `conformance/context/savings.json` |
| `ee/test/token-saving.test.ts` | not in PI | `conformance/context/read-cache.json`, `conformance/context/trim.json` |
| `packages/agent/src/agent-loop.ts` | changed | `conformance/DEVIATIONS.md`, `conformance/loop/`: 092, 093, 094, 096, 097, 098, 099, 100, 101, `conformance/texts/index.json`, `docs/port/MAP.md` |
| `packages/agent/src/agent.ts` | changed | `conformance/DEVIATIONS.md`, `conformance/loop/`: 095, `docs/built/FX-06.md`, `docs/port/MAP.md` |
| `packages/agent/src/proxy.ts` | changed | `docs/port/MAP.md` |
| `packages/agent/src/types.ts` | changed | `docs/port/MAP.md` |
| `packages/agent/test/agent-loop.test.ts` | changed | `conformance/loop/`: 001, 002, 003, 004, 005, 006, 007, 008, 009, 010, 011, 012, 013, 014, 015, 016, 017, 018, 019, 020, 021, 022, 023, 024, 025, 026, 027, 028, 029, 030, 031, 032, 033, 034, 035, 036, 037, 038, 039, 040 |
| `packages/agent/test/agent.test.ts` | changed | `conformance/loop/`: 041, 042, 043, 044, 045, 046, 047, 048, 049, 050, 051, 052, 053, 054, 055, 056, 057, 058, 059, 060, 061, 062, 063, 064, 065, 066, 067, 068, 069, 070, 071, 072, 073, 074, 075, 076, 077, 078, 079, 080, 081 |
| `packages/agent/test/e2e.test.ts` | changed | `conformance/loop/`: 082, 083, 084, 085, 086, 087, 088, 089, 090, 091 |
| `packages/ai/catalog/providers/anthropic.ts` | same | `conformance/dialect/connections.json` |
| `packages/ai/catalog/providers/qwen.ts` | not in PI | `conformance/dialect/connections.json` |
| `packages/ai/src/api/anthropic-messages.ts` | changed | `conformance/DEVIATIONS.md`, `conformance/dialect/connections.json`, `conformance/dialect/errors.json`, `conformance/dialect/engine/anthropic-broken-in-tool-call.json`, `conformance/dialect/engine/anthropic-crlf.json`, `conformance/dialect/requests/`: 11 files, `conformance/dialect/streams/`: 11 files, `conformance/texts/index.json`, `dialect/anthropic/tools.go`, `docs/notes/proposal-FX-14-1.md`, `docs/port/MAP.md` |
| `packages/ai/src/api/bedrock-converse-stream.ts` | changed | `docs/port/MAP.md` |
| `packages/ai/src/api/constrained-sampling.ts` | same | `conformance/dialect/requests/strict-tools-unsupported-schema.json`, `conformance/dialect/requests/strict-tools.json`, `dialect/anthropic/tools.go`, `dialect/openaichat/tools.go` |
| `packages/ai/src/api/fingers-messages.ts` | not in PI | `docs/port/MAP.md` |
| `packages/ai/src/api/mistral-conversations.ts` | same | `docs/port/MAP.md` |
| `packages/ai/src/api/openai-codex-responses.ts` | changed | `docs/port/MAP.md` |
| `packages/ai/src/api/openai-completions.ts` | changed | `conformance/DEVIATIONS.md`, `conformance/dialect/connections.json`, `conformance/dialect/errors.json`, `conformance/dialect/engine/openai-broken-in-tool-call.json`, `conformance/dialect/engine/openai-output-limit-in-tool-call.json`, `conformance/dialect/requests/`: 5 files, `conformance/dialect/streams/`: 9 files, `conformance/texts/index.json`, `docs/notes/proposal-FX-13-2.md`, `docs/notes/proposal-FX-13-3.md`, `docs/port/MAP.md` |
| `packages/ai/src/api/openai-responses-shared.ts` | changed | `docs/port/MAP.md` |
| `packages/ai/src/api/simple-options.ts` | same | `conformance/DEVIATIONS.md`, `conformance/dialect/requests/thinking-low.json`, `conformance/dialect/requests/thinking-medium.json`, `conformance/dialect/requests/thinking-xhigh.json`, `dialect/limits.go`, `docs/notes/proposal-FX-14-1.md`, `docs/port/MAP.md` |
| `packages/ai/src/api/transform-messages.ts` | same | `conformance/dialect/requests/`: 14 files, `conformance/texts/index.json`, `docs/port/MAP.md` |
| `packages/ai/src/cli.ts` | changed | `docs/port/MAP.md` |
| `packages/ai/src/env-api-keys.ts` | changed | `docs/port/MAP.md` |
| `packages/ai/src/models.ts` | changed | `conformance/dialect/requests/thinking-medium.json`, `conformance/dialect/requests/thinking-xhigh.json` |
| `packages/ai/src/providers/compat-schema.ts` | changed | `conformance/dialect/connections.json`, `docs/port/MAP.md` |
| `packages/ai/src/providers/faux.ts` | same | `docs/port/MAP.md` |
| `packages/ai/src/types.ts` | changed | `conformance/DEVIATIONS.md`, `docs/port/MAP.md` |
| `packages/ai/src/utils/error-body.ts` | same | `conformance/dialect/streams/anthropic-broken-reset.json`, `conformance/dialect/streams/openai-broken-error-event.json`, `conformance/dialect/streams/openai-broken-reset.json` |
| `packages/ai/src/utils/estimate.ts` | same | `conformance/DEVIATIONS.md`, `docs/port/MAP.md` |
| `packages/ai/src/utils/hash.ts` | same | `dialect/openaichat/text.go` |
| `packages/ai/src/utils/json-parse.ts` | same | `conformance/DEVIATIONS.md`, `conformance/dialect/engine/openai-output-limit-in-tool-call.json`, `conformance/dialect/requests/tool-call-without-arguments.json`, `conformance/dialect/streams/openai-output-limit-in-tool-call.json`, `conformance/dialect/streams/openai-tool-malformed-arguments.json`, `conformance/dialect/streams/openai-tool-without-arguments.json`, `conformance/json/arguments-final.json`, `conformance/json/repair.json`, `dialect/anthropic/json.go`, `docs/notes/proposal-FX-17-2.md`, `docs/port/MAP.md` |
| `packages/ai/src/utils/overflow.ts` | same | `conformance/DEVIATIONS.md`, `conformance/dialect/errors.json`, `dialect/fault.go`, `docs/notes/proposal-FX-13-3.md`, `docs/port/MAP.md` |
| `packages/ai/src/utils/provider-retry.ts` | same | `conformance/dialect/errors.json`, `local/model.go` |
| `packages/ai/src/utils/retry.ts` | same | `conformance/DEVIATIONS.md`, `conformance/dialect/errors.json`, `dialect/fault.go`, `docs/notes/proposal-FX-14-1.md`, `docs/port/MAP.md` |
| `packages/ai/src/utils/sanitize-unicode.ts` | same | `conformance/dialect/requests/lone-surrogates.json`, `conformance/json/surrogates.json`, `dialect/surrogates.go`, `docs/port/MAP.md` |
| `packages/ai/src/utils/streaming-json.ts` | same | `conformance/json/arguments-streamed.json`, `conformance/json/incomplete.json`, `docs/port/MAP.md` |
| `packages/ai/src/utils/text.ts` | same | `conformance/dialect/requests/system-message-later.json`, `conformance/dialect/requests/system-sections.json`, `conformance/prompt/patches.json`, `conformance/texts/index.json`, `conformance/texts/README.md`, `docs/port/MAP.md` |
| `packages/ai/src/utils/transcript.ts` | same | `conformance/DEVIATIONS.md`, `conformance/dialect/requests/`: 5 files, `docs/notes/proposal-FX-16-2.md`, `docs/port/MAP.md` |
| `packages/ai/src/utils/validation.ts` | changed | `conformance/DEVIATIONS.md`, `conformance/schema/validate.json`, `conformance/texts/index.json`, `docs/notes/proposal-FX-17-2.md`, `docs/port/MAP.md` |
| `packages/ai/test/anthropic-sse-parsing.test.ts` | changed | `conformance/dialect/engine/anthropic-content-in-block-start.json`, `conformance/dialect/engine/anthropic-crlf.json`, `conformance/dialect/requests/thinking-with-signature.json`, `conformance/dialect/streams/`: 6 files |
| `packages/ai/test/cache-retention.test.ts` | changed | `conformance/dialect/requests/cache-long.json`, `conformance/dialect/requests/cache-none.json` |
| `packages/ai/test/constrained-sampling.test.ts` | changed | `conformance/dialect/requests/strict-tools-unsupported-schema.json`, `conformance/dialect/requests/strict-tools.json` |
| `packages/ai/test/data/json-test-suite.json` | same | `conformance/json/suite.json` |
| `packages/ai/test/fixtures/provider-conformance.ts` | not in PI | `conformance/dialect/streams/`: 7 files |
| `packages/ai/test/image-tool-result.test.ts` | changed | `conformance/dialect/requests/image-in-failed-tool-result.json`, `conformance/dialect/requests/image-in-tool-result.json` |
| `packages/ai/test/json-parse.test.ts` | same | `conformance/dialect/streams/openai-tool-malformed-arguments.json`, `conformance/json/arguments-final.json` |
| `packages/ai/test/openai-completions-cache-control-format.test.ts` | changed | `conformance/dialect/connections.json`, `conformance/dialect/requests/cache-short.json` |
| `packages/ai/test/openai-completions-empty-tools.test.ts` | changed | `conformance/dialect/requests/`: 4 files |
| `packages/ai/test/openai-completions-non-null-assistant-content.test.ts` | same | `conformance/dialect/requests/tool-call-without-text.json` |
| `packages/ai/test/openai-completions-prompt-cache.test.ts` | changed | `conformance/dialect/connections.json`, `conformance/dialect/requests/cache-key-too-long.json`, `conformance/dialect/requests/cache-long.json`, `conformance/dialect/requests/cache-none.json` |
| `packages/ai/test/openai-completions-raw-stop-reason.test.ts` | same | `conformance/dialect/streams/openai-content-filter.json` |
| `packages/ai/test/openai-completions-reasoning-details.test.ts` | changed | `conformance/dialect/engine/openai-reasoning-details.json`, `conformance/dialect/requests/thinking-in-reasoning-details.json`, `conformance/dialect/requests/thinking-in-reasoning-field.json`, `conformance/dialect/streams/openai-reasoning-details.json` |
| `packages/ai/test/openai-completions-tool-choice.test.ts` | changed | `conformance/dialect/connections.json`, `conformance/dialect/requests/`: 8 files, `conformance/dialect/streams/`: 6 files |
| `packages/ai/test/openai-completions-tool-result-images.test.ts` | changed | `conformance/dialect/requests/`: 6 files |
| `packages/ai/test/overflow.test.ts` | same | `conformance/dialect/errors.json` |
| `packages/ai/test/prompt-cache-breakpoints.test.ts` | not in PI | `conformance/dialect/requests/`: 4 files |
| `packages/ai/test/retry.test.ts` | same | `conformance/dialect/errors.json` |
| `packages/ai/test/streaming-json.test.ts` | same | `conformance/json/arguments-streamed.json`, `conformance/json/incomplete.json` |
| `packages/ai/test/system-message-replay.test.ts` | changed | `conformance/dialect/requests/system-message-later.json`, `conformance/dialect/requests/system-sections.json` |
| `packages/ai/test/tool-call-without-result.test.ts` | changed | `conformance/dialect/requests/one-tool-call.json`, `conformance/dialect/requests/orphan-among-parallel-calls.json`, `conformance/dialect/requests/orphan-tool-call.json` |
| `packages/ai/test/transcript-tool-changes.test.ts` | same | `conformance/dialect/requests/`: 4 files |
| `packages/ai/test/unicode-surrogate.test.ts` | changed | `conformance/dialect/requests/lone-surrogates.json`, `conformance/dialect/requests/unicode-text.json` |
| `packages/ai/test/validation.test.ts` | changed | `conformance/schema/validate.json` |
| `packages/coding-agent/src/core/agent-session-runtime.ts` | same | `conformance/DEVIATIONS.md`, `docs/notes/proposal-FX-31-2.md` |
| `packages/coding-agent/src/core/agent-session.ts` | changed | `conformance/DEVIATIONS.md`, `docs/built/FX-06.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/auth-storage.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/bash-executor.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/bug-report.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/cache-warmer.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/compaction/branch-summarization.ts` | changed | `conformance/context/branches.json`, `conformance/context/summaries.json`, `conformance/texts/index.json`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/compaction/compaction.ts` | changed | `conformance/DEVIATIONS.md`, `conformance/context/cut-points.json`, `conformance/context/estimates.json`, `conformance/context/summaries.json`, `conformance/texts/index.json`, `conformance/texts/README.md`, `docs/notes/proposal-FX-20-1.md`, `docs/notes/proposal-FX-20-2.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/compaction/utils.ts` | changed | `conformance/context/summaries.json`, `conformance/texts/index.json`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/crash-log.ts` | same | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/keychain-auth-storage.ts` | not in PI | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/memory/extension.ts` | not in PI | `conformance/DEVIATIONS.md`, `conformance/texts/index.json` |
| `packages/coding-agent/src/core/messages.ts` | changed | `conformance/texts/index.json`, `conformance/texts/README.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/model-registry.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/os-keychain.ts` | not in PI | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/package-manager.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/prompt-templates.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/resource-loader.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/sdk.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/session-manager.ts` | changed | `docs/port/MAP.md`, `session/session.go` |
| `packages/coding-agent/src/core/settings-defaults.ts` | changed | `conformance/DEVIATIONS.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/skills.ts` | changed | `conformance/prompt/system-prompt.json`, `conformance/texts/index.json`, `conformance/texts/README.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/system-prompt.ts` | changed | `conformance/DEVIATIONS.md`, `conformance/prompt/patches.json`, `conformance/prompt/system-prompt.json`, `conformance/texts/index.json`, `conformance/texts/README.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/bash.ts` | changed | `conformance/DEVIATIONS.md`, `conformance/texts/index.json`, `conformance/texts/README.md`, `conformance/tools/bash.json`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/edit-diff.ts` | changed | `conformance/DEVIATIONS.md`, `conformance/texts/index.json`, `conformance/tools/edit.json`, `docs/notes/proposal-FX-18-1.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/edit.ts` | same | `conformance/DEVIATIONS.md`, `conformance/texts/index.json`, `conformance/tools/edit.json`, `docs/notes/proposal-FX-23-4.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/find.ts` | changed | `conformance/DEVIATIONS.md`, `conformance/texts/index.json`, `conformance/tools/find.json`, `docs/notes/proposal-FX-23-2.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/grep.ts` | same | `conformance/DEVIATIONS.md`, `conformance/texts/index.json`, `conformance/texts/README.md`, `conformance/tools/grep.json`, `docs/notes/proposal-FX-23-2.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/index.ts` | changed | `conformance/prompt/tools.json`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/ls.ts` | same | `conformance/texts/index.json`, `conformance/tools/ls.json`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/output-accumulator.ts` | changed | `conformance/tools/bash.json`, `conformance/tools/output.json`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/path-utils.ts` | same | `conformance/tools/paths.json`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/powershell.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/read.ts` | changed | `conformance/DEVIATIONS.md`, `conformance/texts/index.json`, `conformance/tools/read.json`, `docs/notes/proposal-FX-23-2.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/truncate.ts` | same | `conformance/texts/index.json`, `conformance/texts/README.md`, `conformance/tools/grep.json`, `conformance/tools/truncate.json`, `docs/port/MAP.md` |
| `packages/coding-agent/src/core/tools/write.ts` | same | `conformance/DEVIATIONS.md`, `conformance/texts/index.json`, `conformance/tools/write.json`, `docs/notes/proposal-FX-23-1.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/modes/json-event.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/modes/print-mode.ts` | changed | `conformance/DEVIATIONS.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/modes/rpc/jsonl.ts` | same | `docs/port/MAP.md` |
| `packages/coding-agent/src/modes/rpc/managed/approvals.ts` | not in PI | `conformance/DEVIATIONS.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/modes/rpc/managed/checkpoints.ts` | not in PI | `docs/port/MAP.md` |
| `packages/coding-agent/src/modes/rpc/managed/managed-rpc-server.ts` | not in PI | `conformance/DEVIATIONS.md`, `conformance/texts/index.json`, `docs/notes/proposal-FX-31-2.md`, `docs/port/MAP.md` |
| `packages/coding-agent/src/modes/rpc/managed/path-policy.ts` | not in PI | `conformance/DEVIATIONS.md`, `conformance/texts/index.json`, `conformance/tools/policy.json`, `docs/port/MAP.md` |
| `packages/coding-agent/src/modes/rpc/managed/subagents.ts` | not in PI | `docs/port/MAP.md` |
| `packages/coding-agent/src/modes/rpc/rpc-client.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/modes/rpc/rpc-mode.ts` | same | `docs/port/MAP.md` |
| `packages/coding-agent/src/modes/rpc/rpc-types.ts` | changed | `docs/port/MAP.md` |
| `packages/coding-agent/src/utils/ansi.ts` | same | `conformance/tools/ansi.json` |
| `packages/coding-agent/src/utils/image-process.ts` | changed | `conformance/texts/index.json`, `docs/port/MAP.md` |
| `packages/coding-agent/src/utils/image-resize.ts` | same | `conformance/DEVIATIONS.md`, `docs/notes/proposal-FX-23-2.md` |
| `packages/coding-agent/src/utils/paths.ts` | changed | `conformance/tools/paths.json` |
| `packages/coding-agent/src/utils/shell.ts` | changed | `conformance/DEVIATIONS.md`, `docs/notes/proposal-FX-23-2.md` |
| `packages/coding-agent/test/ansi-utils.test.ts` | changed | `conformance/tools/ansi.json` |
| `packages/coding-agent/test/compaction.test.ts` | changed | `conformance/context/cut-points.json`, `conformance/context/estimates.json` |
| `packages/coding-agent/test/edit-tool-legacy-input.test.ts` | changed | `conformance/tools/edit.json` |
| `packages/coding-agent/test/managed-rpc-golden.test.ts` | not in PI | `conformance/rpc/README.md` |
| `packages/coding-agent/test/managed-rpc-units.test.ts` | not in PI | `conformance/tools/policy.json` |
| `packages/coding-agent/test/path-utils.test.ts` | changed | `conformance/tools/paths.json` |
| `packages/coding-agent/test/system-prompt-updates.test.ts` | changed | `conformance/prompt/patches.json` |
| `packages/coding-agent/test/system-prompt.test.ts` | changed | `conformance/prompt/system-prompt.json` |
| `packages/coding-agent/test/tools.test.ts` | changed | `conformance/tools/`: 8 files |
| `packages/coding-agent/test/truncate-surrogates.test.ts` | changed | `conformance/tools/truncate.json` |
| `packages/schema/src/checks.ts` | changed | `docs/port/MAP.md` |
| `packages/schema/src/coerce.ts` | same | `conformance/schema/coerce-grid.json`, `conformance/schema/coerce.json`, `conformance/schema/convert.json`, `docs/port/MAP.md` |
| `packages/schema/src/explain.ts` | same | `docs/port/MAP.md` |
| `packages/schema/test/coerce-typebox.test.ts` | changed | `conformance/schema/convert.json` |
| `packages/schema/test/coerce.test.ts` | changed | `conformance/schema/coerce.json` |

Four references named a folder and not a file: `conformance/texts/README.md` (`packages/ai/src/` and
`packages/coding-agent/src/`), `dialect/fault.go` (`packages/ai/src/utils/`) and `session/session.go`
(`packages/coding-agent`). They name the same folders of PI v1.6.0.

## Other references

| What | What stands there now |
| --- | --- |
| The commit that brought the PI source into this repository, in `NOTICE` | The upstream version |
| The tag of the last commit with the old tree, in `docs/port/MAP.md` | A sentence that the source is gone |
| The schemas of managed RPC, `contract-schemas.ts` | `conformance/rpc/contract.json`, since FX-31c |
| The recorders and the recording workflow, in `conformance/` and `docs/built/` | A sentence that they are gone |
| The licence of the enterprise files in the old tree, in `NOTICE`, `README.md`, `ci/check-public.sh` | `ee/LICENSE`, whose SHA-256 the script pins |
| The folders of the old tree that PI does not have (managed RPC, sub-agents, memory, the packages under `ee/`), in `docs/port/MAP.md`, section 6 | "Not in PI" |
