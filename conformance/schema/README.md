# Corpus: arguments against their schema

Recorded from the frozen TypeScript code by the workflow `legacy-extract`, area `dialect`. The inputs are in
`legacy/ts/extract/dialect/cases/schema.mjs`.

| File | One case |
| --- | --- |
| `coerce-grid.json` | Each simple schema applied to each simple value: the coerced value and whether it is valid |
| `coerce.json` | The same for nested schemas: references, unions, tuples, optional nulls, pattern properties |
| `convert.json` | The conversion step alone, taken from the legacy copy of the TypeBox tests while they run |
| `validate.json` | A call as the tool loop checks it: the arguments the tool gets, or the error the model reads |

- Coercion has three steps: drop a null of an optional property, convert, then coerce single values and types.
  `convert.json` covers the second step only, so its results can differ from those of the other files.
- `errors` name only the failing paths, as JSON Pointers. `failing_paths` in `validate.json` are the same paths as the
  model reads them: joined with dots, `root` for the whole value.
- `coerced` is recorded also when the value stays invalid.
- Cases of the TypeBox tests that JSON cannot say (`undefined`, bigint, symbol, `-0`) are left out.

The cases of `convert.json` come from the tests of TypeBox, under the MIT licence in
[THIRD_PARTY_NOTICES/typebox-LICENSE](THIRD_PARTY_NOTICES/typebox-LICENSE).
