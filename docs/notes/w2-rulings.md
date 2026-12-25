# The rulings GR600 to GR639 in this repository

Forty points were open after the first jobs of the rewrite were merged: about the module layout and the tags, the
contracts, the porting map, the tool host, the corpus, and how jobs share files. Each was ruled under a code. This
page says what each ruling changed **in this repository** and which job made the change. It holds no text of a ruling:
the decision record is not public, and a code is cited by its number only. Where a ruling shows in a document, that
document is the text to read.

"Later" names a job that is not merged yet. "Nothing" means that the ruling accepted what was merged, or that it is
about the order of work and changes no file.

| Code | What changed here | Job |
| --- | --- | --- |
| GR600 | `dialect/LICENSE`, a copy of `LICENSE`. The tag `dialect/v0.1.0` stands on the merge commit of FX-08. A run of CI on `main` is neither cancelled nor replaced (`.github/workflows/ci.yml`) | FX-08; the tag by the maintainers |
| GR601 | A `go.mod` without a `module` line in the old tree, until the tree was removed; the rule `layout` of `ci/repocheck`; `CONTRIBUTING.md`, rule 8 and "Versions" | FX-08, FX-09; FX-36 |
| GR602 | The root `go.mod` requires `dialect v0.1.0`; the `replace` to the folder stayed until FX-36, which removed it and added the rule "no `replace` in the root `go.mod`" | FX-08, FX-36 |
| GR603 | `tools/PROTOCOL.md` is frozen from the tag `tools-v0.1.0` on | FX-38 |
| GR604 | `tools/PROTOCOL.md`: the `id` of a call is the text form of the engine's tool key. No code | FX-38 |
| GR605 | The two bounds of the header `Veyra-Options` in `dialect/stepwire`; `docs/architecture/model-step.md`; the number in `limits-and-clock.md` | FX-39 (code), FX-09 (pages) |
| GR606 | Nothing | - |
| GR607 | `dialect/fit.go`: `Fit` and `FitTexts`; the map, sections 3.2, 3.7 and 4.2; `model-step.md` | FX-39 (code), FX-09 (pages) |
| GR608 | The entry DV-19; the map row "Estimate without usage"; three numbers in `limits-and-clock.md`. The code that uses one learned counter per organization comes later | FX-09; later FX-20, FX-22 |
| GR609 | Nothing | - |
| GR610 | Nothing | - |
| GR611 | Three comments in `core/enums.go` and `port/run.go` | FX-08 |
| GR612 | The rule on time of `ci/repocheck` also finds the four functions of `context` that start a timer; `CONTRIBUTING.md`, rule 6. The entry DV-21, the text `engine/arguments_too_large.txt`, the two caps in `limits-and-clock.md`. The check itself comes later | FX-08, FX-09; later FX-17 |
| GR613 | Nothing, but one test: the round trip of journal entries of kind 10 | FX-10 |
| GR614 | The map: section 3.7 "The model step", the pointers from the rows of the families, `prompt`, `engine` and `local`, the row DV-09 of section 5 | FX-09 |
| GR615 | The entry DV-01 (planning, and the check before the start) and the new entry DV-22; the map rows `toolcall`, `toolcall/schema` and `engine`; `docs/architecture/tools-and-changes.md`. The schedule, the field `Deps.Check` and the changed scenario 009 come later | FX-09; later FX-17, FX-22 |
| GR616 | The decision code of the entry DV-04; the point O-1 of the map | FX-09 |
| GR617 | The cap in the entry DV-08; the row "Compaction" in `limits-and-clock.md`. The threshold function comes later | FX-09; later FX-20 |
| GR618 | The request field `searchForm` in `tools/PROTOCOL.md` and its types. The last paragraph of DV-06, the new entry DV-20, the point O-3 of the map, the time limits in `limits-and-clock.md`. Both search forms and the limit itself come later | FX-38, FX-09; later FX-18, FX-23 |
| GR619 | `conformance/texts/engine/` with six texts, their index entries and placeholder descriptions, the check (`check.py` today) for a text without a legacy source, the README of the folder; the entries DV-03 and DV-15; `CONTRIBUTING.md`; the point O-5 of the map | FX-09 |
| GR620 | The points O-2, O-4 and O-6 of the map; the wording of DV-07 and DV-16; the limit `limits.maxImageBytes` in `tools/PROTOCOL.md` and its default in `limits-and-clock.md` | FX-09, FX-38 |
| GR621 | The new entries DV-17 and DV-18. The recorder of the area `dialect` does not count the hand-written files of `conformance/dialect/engine/`. Those files come later | FX-09, FX-08; later FX-13, FX-14 |
| GR622 | `dialect/jsonstring.go`: `AppendJSONString`; the map row of it; two placeholder descriptions in `conformance/texts/index.json` | FX-39, FX-09 |
| GR623 | Nothing yet: three kinds of tests that the family jobs add | Later FX-13, FX-14 |
| GR624 | `tools/PROTOCOL.md` and its types: `images`, `details.diff`, `details.diffTruncated`, `details.firstChangedLine`, the sizes of a line, the ranges of two limits; the numbers in `limits-and-clock.md` | FX-38, FX-09 |
| GR625 | The map rows `fingers-tools` `edit` and `toolcall`; `tools-and-changes.md`. The repair table and the canonical form of `edit` come later | FX-09; later FX-17, FX-18 |
| GR626 | `tools/PROTOCOL.md`: a relative `cwd`, "the same `args`", a name twice in `args`; the host answers a relative `cwd` with an error result; the request type keeps the text of `args`. The stored hash comes later | FX-38; later FX-23 |
| GR627 | Nothing in the tree: the checks `lint`, `test`, `build` and `tools` are required on `main` | The maintainers |
| GR628 | `conformance/rpc/mapping.json` is removed; `TestTranscriptsAreTheLegacyOnes` compares eight transcripts; three lines of `docs/built/FX-03.md` | FX-08 |
| GR629 | `NOTICE` and `README.md` name the folder `ee/` and its licence. `ee/LICENSE` comes with the first file there | FX-09; later FX-20 |
| GR630 | `conformance/counts.json` and the test that notices a lost file. The first vectors that name a deviation come later | FX-08; later FX-18 |
| GR631 | The Go package `conformance/texts` (`texts.Get`); the copies in `dialect/texts`; the map, section 4.5 | FX-08, FX-39, FX-09 |
| GR632 | A shared file has one writer at a time; the reserved ids at the top of `conformance/DEVIATIONS.md`; the proposal rule in `CONTRIBUTING.md`, "Contracts"; the proposal table in [README.md](README.md) | FX-09 |
| GR633 | `CONTRIBUTING.md`, "Contracts": a new dependency is asked for by a proposal | FX-09 |
| GR634 | Nothing | - |
| GR635 | Nothing in the tree | The maintainers |
| GR636 | `dialect/sse`: the splitter of server-sent events; the map row `dialect/sse`, which names no argument parser any more; the constant in `limits-and-clock.md` | FX-39, FX-09 |
| GR637 | Four gaps of `ci/check-public.sh` closed, each with samples | FX-08 |
| GR638 | `ci/breaking.sh`, in `ci/lint.sh`: `buf breaking` against the newest tag `vX.Y.Z` of the root module. It says so and passes while there is none | FX-36 |
| GR639 | Two placeholder descriptions in `conformance/texts/index.json`; the first sentence of "What must never be committed" in `CONTRIBUTING.md`; `--protect` in `tools/PROTOCOL.md`; three lines of `docs/built/FX-03.md` | FX-09, FX-38, FX-08 |
