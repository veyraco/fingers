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
- With `AdaptiveThinking` the request has a `thinkingLevel`, and "off" becomes `low`; without it a `thinkingBudget`.
- Every reason of a safety filter, and a blocked request, is `StopRefused`. Calls are ended only after `STOP`.

## How it is tested

`go test ./dialect/geminigenerate/`: request bytes against the golden file, an answer of another family, the options,
the refusals, the reasons to stop, errors inside the stream, and both streams cut at every byte.

## Not covered

- No request has been sent to the provider: no call and no key.
- The path of the model, the headers and the credential belong to the hop that sends the request.
- `dialect` has no constant for the name yet; it is `geminigenerate.Name`.
- The engine keeps the signature of a reasoning part only. A signature on a text part or a function call is emitted
  by the reader but not yet put into the transcript (`engine/read.go`).
- Strict tools (the `VALIDATED` mode), server-side tools, files by reference and image output are not built.
