# NEU-25: the request family `openai_responses`

For `dialect/v0.6.0`. A third format beside `openai_chat` and `anthropic_messages`: the Responses format of OpenAI.
The contracts of `dialect` do not change, and the bytes of the other families do not change.

## What was built

In `dialect/openairesponses`: `openairesponses.go` (the prefix and the tools), `piece.go` (the items of a block),
`frame.go` (`Assemble`, `Frame`, `CheckOptions`), `reader.go` (the stream), `json.go` and `schema.go` (copies of the
helpers of `openaichat`).

| Rule | Tested by |
| --- | --- |
| The bytes of a request, for each switch and option that the family reads | `TestTheRequestsOfTheFamily` with `testdata/v0.6.0/*.json` |
| `"store": false` in every request, whatever `NoStore` says, and no `previous_response_id` | `TestNothingIsStoredAtTheProvider` |
| A later request is the earlier one with more at its end | `TestTheRequestOnlyGrows` |
| The sealed reasoning goes back as it came, only in front of a text or a call | the golden file `history.json` |
| Reasoning of another format is left out | `foreign_reasoning.json` |
| An id that the format does not take stays one pair of call and result | `TestALongCallIDStaysOnePair` |
| What is refused: another family, a deferred tool, stop sequences and so on | `TestWhatTheFamilyRefuses` |
| The events of a stream, whole, cut in two at every byte and byte by byte | `TestTheStreamsOfTheFamily` with `testdata/v0.6.0/*.sse` and `*.events` |
| A chunk that is not JSON is a fault to try again | `TestAChunkThatIsNotJSON` |

Events of a type that the reader does not know are passed over (`response.created`,
`response.function_call_arguments.done` and the like in the golden streams). An answer that is "incomplete" comes out
with the common stop reasons (largest output, refused, time limit, other), not as an error.

Red seen in CI before the code: run 51902940730 (golden files and tests against an empty family).

## The public pages this relies on

Read on 2026-12-26:

- `developers.openai.com/api/reference/resources/responses/methods/create`
- `developers.openai.com/api/reference/resources/responses/streaming-events`
- `developers.openai.com/api/docs/guides/reasoning`
- `developers.openai.com/api/docs/guides/function-calling`

No call to a provider was made: the golden files are written from these pages.

## What is missing

- **Nothing uses the family yet.** No program, `local/` or `stepclient` registers it, and `dialect` has no constant
  for its name beside `Name` of the package. See [proposal-NEU-25-1](../notes/proposal-NEU-25-1.md).
- **No summary of the reasoning is asked for**, so a model of this format shows no reasoning text. The reader takes
  the summary when a provider sends it.
- **The `phase` of a message is not sent back**: the engine does not keep what a provider puts on a text.
- **`prompt_cache_retention` is called deprecated** by the provider, in favour of `prompt_cache_options`. `24h` is
  still taken.
- **A largest output below 16** is sent as it is; the provider refuses it.
- **A provider without this format's sealed reasoning** may refuse `include`; no switch leaves it out.
