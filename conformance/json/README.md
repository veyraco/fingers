# Corpus: JSON that is still arriving

Recorded from the frozen TypeScript code by the workflow `legacy-extract`, area `dialect`. The inputs are in
`legacy/ts/extract/dialect/cases/json.mjs`. Lone halves of a surrogate pair are written as `\ud83d` escapes; a reader
that replaces them (Go's `encoding/json` does) changes those cases.

| File | One case |
| --- | --- |
| `incomplete.json` | Text that may stop anywhere, and the value read so far. `no_value`: no value has begun |
| `suite.json` | The same for the public JSON test suite. Files that are not UTF-8 are listed and left out |
| `arguments-streamed.json` | Arguments that arrive character by character. `steps` has each change of the partial value, with the number of characters (code points) read; `final` is the finished call |
| `arguments-final.json` | The complete text of the arguments, and the arguments or the error |
| `repair.json` | Raw control characters and wrong escapes inside texts, before and after the repair |
| `surrogates.json` | Texts before and after lone halves of a surrogate pair are removed |

- The recorder reads each text of the first two files whole and in pieces of 1, 2 and 3 characters and requires the
  same value.
- `-0` is written as `0`. A number too large for a double is Infinity in the legacy code; the value then holds the text
  `<Infinity>` or `<-Infinity>`, and the case is marked `infinite`.
- A member the legacy parser leaves undefined is absent from `value`.
- `<JSON error of the engine>` stands for the wording of the JavaScript engine. A port writes its own.
- A partial value is only for display. Only `final` decides whether a call may run.

The texts of `suite.json` come from JSONTestSuite, under the MIT licence in
[THIRD_PARTY_NOTICES/JSONTestSuite-LICENSE](THIRD_PARTY_NOTICES/JSONTestSuite-LICENSE).
