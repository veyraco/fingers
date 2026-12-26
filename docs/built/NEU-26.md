# NEU-26: the request family gemini_generate

## What was built

`dialect/geminigenerate`: the family for `generateContent` of the Gemini API, streamed as server-sent events.

| File | Holds |
| --- | --- |
| `gemini.go` | The name, `Family`, `EncodePrefix`: tools (`parametersJsonSchema`) and `systemInstruction` |
| `piece.go` | `EncodePiece`: contents of the user and of the model, function responses, images, thought signatures |
| `frame.go` | `Assemble`, `Frame`, `CheckOptions`: `generationConfig`, `toolConfig` |
| `reader.go` | The stream reader: text, thoughts, function calls, usage, reasons to stop, errors |
| `testdata/v0.7.0/` | Golden files: one request and two streams with their events |

## What was read

Public pages under `https://ai.google.dev`, read on 2026-12-26; the pages showed no date of their own.

- "Generating content", the API reference of `generateContent` (`/api/generate-content`)
- "Caching", for the `Content` and `Part` types (`/api/caching`)
- "Thought signatures", generateContent form (`/gemini-api/docs/generate-content/thought-signatures`)
- "Thinking", generateContent form (`/gemini-api/docs/generate-content/thinking`)
- "Function calling", generateContent form (`/gemini-api/docs/generate-content/function-calling`)
- "Troubleshooting" (`/gemini-api/docs/troubleshooting`)

## What was decided

- A signature stays on the part that carried it and goes back only in an answer whose author is this family.
- The first function call of an answer without such a signature carries `skip_thought_signature_validator`, the value
  that the provider documents for calls it did not write. Without it a run that changes family inside a tool loop is
  refused.
- A call for which the provider sent no id gets one that starts with `gemini-noid-`; it is never sent back.
- No cache marks: the format has none. A system block and a deferred tool are refused.
- With `AdaptiveThinking` the request has a `thinkingLevel` of `low`, `medium` or `high`: "off" and `minimal` become
  `low`, `xhigh` and `max` become `high`, because the "Thinking" page does not list the other levels for every Gemini 3
  model. Without it the request has a `thinkingBudget`.
- `CONTINUATION` is `StopMaxOutput`, like `MAX_TOKENS`: the answer was cut at a limit of tokens.
- Every reason of a safety filter, and a blocked request, is `StopRefused`. Calls are ended only after `STOP`.

## How it is tested

`go test ./dialect/geminigenerate/`: request bytes against the golden file, an answer of another family, the options,
the refusals, the reasons to stop, errors inside the stream, and both streams cut at every byte.

Red runs seen in CI, each with a commit marked PROOF that was taken back:

- run 51902957311 (commit 295112e): `TestRequestBytes` and `TestStreamsCutAtEveryByte` failed;
- run 51905152933 (commit b002b95, the tests of the review): `TestRequestBytes` (signatures of text parts dropped),
  `TestOptions` (thinking levels) and `TestStops` (`CONTINUATION`) failed.

Run 51903898605 (commit 82546e6) was green before the changes of the review.

## Not covered

- No request has been sent to the provider: no call and no key.
- Open: to send `xhigh` or `minimal` to a model that takes it, the catalogue needs a switch that names the levels of the
  model. It is not added here.
- Open: not every model takes all of `low`, `medium` and `high`; the image models have no `low`, which "off" and
  `minimal` still write. The same switch would settle it.
- The path of the model, the headers and the credential belong to the hop that sends the request.
- `dialect` has no constant for the name yet; it is `geminigenerate.Name`.
- The engine keeps the signature of a reasoning part only. A signature on a text part or a function call is emitted
  by the reader but not yet put into the transcript (`engine/read.go`).
- Strict tools (the `VALIDATED` mode), server-side tools, files by reference and image output are not built.
