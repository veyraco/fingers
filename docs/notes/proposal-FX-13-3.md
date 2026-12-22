# Proposal FX-13-3: DV-31 to DV-33, three differences of the family `openai_chat`

**Status: proposed.** Contract file touched: `conformance/DEVIATIONS.md`. The code of FX-13 already works this way;
nothing in this pull request changes the file. Each entry can be decided alone.

## What differs

- **DV-31.** A cache mark with the long lifetime costs more to write. FG18 asks for it on the stable marks only. The
  recorded request `cache-long` has it on the moving marks too. It is the rule of DV-34, which FX-14 proposes for the
  family `anthropic_messages`.
- **DV-32.** In two places the legacy code asks for the provider's name. The engine has no branch on a provider's name: what a
  provider needs stands in its catalogue record, and neither a piece nor an error text comes with one.
- **DV-33.** The legacy code has no reason to stop for an answer that the provider's filter ended, so it reports an error.
  The contract has one, `StopRefused`.

## The entries

```md
## DV-31

**The moving cache marks of `openai_chat` keep the provider's default lifetime.** Decision: FG18, WI36, FX-13.

- Legacy (`packages/ai/src/api/openai-completions.ts` 1068-1090): when the long lifetime is asked for, every mark of the
  request has it.
- Engine: only the marks of the prefix have it, and a block that asks for it, the memory core. The marks on the newest
  message and on the last message before the newest answer have the default lifetime. A block that asks for the long
  lifetime gets the default when the prefix has no long mark, or when a mark with the default lifetime stands before it.
- Unchanged: the places of the marks, at most four of them, and the order that a provider wants: long ones first.
- Corpus: `conformance/dialect/requests/cache-long.json` stays. The test takes `ttl` from the marks behind the system
  text before it compares.

## DV-32

**The family `openai_chat` has no branch on a provider's name.** Decision: FX-13.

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

**An answer that the provider's filter stopped ends as refused, not as an error.** Decision: FX-13.

- Legacy (`packages/ai/src/api/openai-completions.ts` 1619-1620): the finish reason `content_filter` ends the answer with
  the error "Provider finish_reason: content_filter".
- Engine: it ends the answer with `StopRefused`, and `Complete` is true: the provider finished the stream. No tool call of
  such an answer ends.
- Unchanged: the text that arrived before, and the usage.
- Corpus: `conformance/dialect/streams/openai-content-filter.json` stays. The test expects the stop in place of the error.
```

## Who is affected

- DV-31: the cost of a run with long marks. A pause of more than the default lifetime writes the conversation part of the
  cache again; the stable part stays.
- DV-32: a provider that hides data in a long id loses it. A conversation that is too long for the one provider ends with
  an error instead of a compaction, when the provider sends no text.
- DV-33: the engine sees a refusal, which it does not ask again, instead of a failed answer.

## If it is refused

- DV-31: `placeMarks` gives every mark the one of the prefix.
- DV-32: `EncodePiece` and `Classify` would need the model record or the provider's name, so the contract would have to
  change.
- DV-33: the case `content_filter` in `dialect/openaichat/reader.go` becomes a `StreamError`.
