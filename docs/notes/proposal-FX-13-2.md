# Proposal FX-13-2: DV-30, a signature that arrives alone is kept

**Status: proposed.** Contract file touched: `conformance/DEVIATIONS.md`. The code of FX-13 follows the legacy code;
nothing in this pull request changes the file or the behaviour.

## What is wrong

A router sends the reasoning of a Claude model as `reasoning_details`: pieces with a text, and at the end one entry with
the signature and no text. The legacy reader takes an entry of the type `reasoning.text` only when it has a text, so it
drops the signature. The recorded stream `openai-reasoning-details` shows it: `sig/+=` is in the stream and not in the
answer. The next request then gives the reasoning back without its signature, and a provider that checks signatures
may refuse it. This was not tried against a server.

## The entry

```md
## DV-30

**A signature of reasoning that arrives without a text is kept.** Decision: FX-13.

- Legacy (`packages/ai/src/api/openai-completions.ts`, the reader of `reasoning_details`; recorded as
  `openai-reasoning-details`): an entry of the type `reasoning.text` without a text is dropped, and its signature with it.
- Engine: when the entry before it is of the same type, the entry gives it the members it does not have yet (`id`, `format`,
  `index`, `signature`). Without such an entry it is dropped as before.
- Unchanged: the text that a person sees, and entries of every other kind.
- Corpus: `conformance/dialect/engine/openai-reasoning-details.json` holds the answer with the signature.
```

## The change in the code

`readDetail` accepts such an entry with an empty text, and `detailList.add` uses it only while an entry of the same type
is open. The file in `engine/` is added in the same pull request.

## Who is affected

Runs with a Claude model behind a router that use tools with thinking switched on.

## If it is refused

The reasoning goes back without its signature, as in the legacy code.
