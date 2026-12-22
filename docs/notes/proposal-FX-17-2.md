# Proposal FX-17-2: entries DV-38 and DV-39

For the owner of `conformance/DEVIATIONS.md`. The code of both is in `toolcall/schema`.

## DV-38

> ## DV-38
>
> **Arguments that have no canonical form are refused, and an error about arguments does not repeat them.** Decision:
> GR612, GR615, FX-17.
>
> - Legacy (`packages/ai/src/utils/json-parse.ts`, `validation.ts`): what `JSON.parse` accepts is sent to the tool. A
>   number too large for a double becomes `null` when it is written again, half of a surrogate pair is kept, nesting
>   has no limit, and an error about broken JSON ends with the arguments as they were received.
> - Engine: every call is digested and sent in the form of `core.CanonicalJSON`. Arguments with a number outside a
>   double, half of a surrogate pair, or more than 512 levels are an error for the model
>   (`loop/invalid_arguments.txt`), and the call does not run. The error names the place in the text and does not
>   repeat the text, as DV-05 has it for validation errors.
> - Unchanged: which texts are repaired, and the wording "Tool arguments must be a JSON object".
> - Corpus: `json/arguments-final.json` compares the errors up to the received arguments.

## DV-39

> ## DV-39
>
> **A pattern that Go cannot express is not checked, and formats beyond ASCII are checked loosely.** Decision: FX-17.
>
> - Legacy: `pattern` runs as a regular expression of JavaScript, with look-around, back references and a run time
>   that can grow without bound.
> - Engine: a pattern is translated for Go's `regexp`, which runs in linear time. One with look-around, a back
>   reference, half of a surrogate pair, or a repeat above 1,000 cannot be translated: every text fits it. In
>   `patternProperties` such a pattern may mean any name, so `additionalProperties` refuses none.
> - A pattern above 8 KiB, or above 10,000 instructions in its compiled form, is not checked either: a repeated group
>   of a few KB takes more than 100 MB in Go.
> - `idn-hostname`, `idn-email`, `iri` and `iri-reference` accept more than the standards do.
> - The owner of the tool checks the arguments again, so a call that is wrong here is refused there.
> - Corpus: none. `toolcall/schema/schema_test.go` holds the cases.
