# Proposal FX-14-1: DV-34 to DV-37, four differences of the family `anthropic_messages`

**Status: proposed.** Contract file touched: `conformance/DEVIATIONS.md`. The code of FX-14 already works this way;
nothing in this pull request changes the file. Each entry can be decided alone.

## What differs

- **DV-34.** A cache mark with the long lifetime costs more to write. FG18 asks for it on the marks of the stable part
  only. The recorded request `cache-long` has it on the moving marks too.
- **DV-35.** With the cache off, the legacy code sends a user message as a plain string. A piece is encoded once and
  without knowing the model, so it always has the form that can take a mark.
- **DV-36.** The legacy code adds the thinking budget on top of the largest output that was asked for. In the engine
  every hop may lower that number, so nothing may raise it again behind them.
- **DV-37.** The legacy code repeats a call after an `api_error` only when the message has one of the known words.

## The entries

```md
## DV-34

**The moving cache marks keep the provider's default lifetime.** Decision: FG18, WI36, FX-14.

- Legacy (`packages/ai/src/api/anthropic-messages.ts` 92-107, 1418-1645): when the long lifetime is asked for, every mark
  of the request has it.
- Engine: only the marks of the stable part and of the memory core have it. The marks on the newest message and on the
  turn before have the default lifetime.
- Unchanged: the places of the marks, at most four of them, and the order that the provider wants: long ones first.
- Corpus: `conformance/dialect/requests/cache-long.json` stays. The test takes `ttl` from the marks inside `messages`
  before it compares.

## DV-35

**A user message is always a list of blocks.** Decision: FG18, FG19, FX-14.

- Legacy (`packages/ai/src/api/anthropic-messages.ts` 1735-1747): with the cache off, a user message that is one text is
  sent as a plain string.
- Engine: it is sent as a list with one text block, as with the cache on. The provider reads both alike.
- Unchanged: the text, and every request with the cache on.
- Corpus: `conformance/dialect/requests/cache-none.json` stays. The test writes the string as a list before it compares.

## DV-36

**A thinking budget is part of the largest output, never added to it.** Decision: FP2, FX-14.

- Legacy (`packages/ai/src/api/simple-options.ts`): `max_tokens` is the largest output that was asked for plus the
  budget, up to the largest output of the model.
- Engine: `max_tokens` is the number the last hop was given. The budget is the one of the level, lowered so that 1,024
  tokens stay for the answer. Below the provider's least budget of 1,024, thinking is off.
- Unchanged: the budgets of the levels (1,024, 2,048, 8,192, 16,384), and models that take an effort.
- Corpus: the recorded requests stay. The test gives `Frame` the recorded `max_tokens`.

## DV-37

**An unexpected fault of the provider inside a stream is one to repeat.** Decision: RC74, FX-14.

- Legacy (`packages/ai/src/utils/retry.ts`): an error event is repeated only when its text has one of the listed words.
  An `api_error` with another message ends the run.
- Engine: an `api_error` is classified as `FaultRetry` whatever its message says, unless the text speaks of a limit of
  the account. The provider documents the type as an internal fault, with the status 500.
- Unchanged: every other type, and the classes of `conformance/dialect/errors.json`.
- Corpus: no vector reaches this case.
```

## Who is affected

- DV-34: the cost of a run with long marks. A pause of more than the default lifetime writes the conversation part of the
  cache again; the stable part stays.
- DV-35: nobody can see it.
- DV-36: a caller that asks for a small output together with thinking gets a shorter answer than before.
- DV-37: a run that ended with an error now asks again, inside the limits of DV-09.

## If it is refused

- DV-34: `Assemble` needs to know the lifetime. `Prefix` has no field for it, so the contract would have to change.
- DV-35: `EncodePiece` would need to know whether the provider takes marks.
- DV-36: `Frame` would have to know the largest output of the model.
- DV-37: one line goes from `dialect/anthropic/fault.go`.
