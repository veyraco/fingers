# Proposal FX-18-1: DV-42, the diff of a very large edit is not always the shortest

**Status: proposed.** Contract file touched: `conformance/DEVIATIONS.md`. The code of FX-18 already works this way;
nothing in this pull request changes the file.

## What differs

The diff in `details` is for a person. The model does not see it.

The old code always looked for the shortest diff. Its time grows with the square of the number of changed lines, so one
call that replaces a large file can take minutes. The port stops at 4,000 changed lines and then shows everything
between the equal lines at the start and at the end as removed and added.

## The entry

```md
## DV-42

**The diff of a very large edit is not always the shortest.** Decision: FX-18.

- Legacy (`packages/coding-agent/src/core/tools/edit-diff.ts`): the lines around each edit, 32 on each side, go through
  jsdiff, which always looks for the shortest diff.
- Engine: the same window. When one window needs more than 4,000 removed and added lines, everything between its equal
  start and its equal end is shown as removed and added.
- Unchanged: the form of the diff, its 4 lines around a change, the file, and what the model receives.
- Corpus: no vector reaches this case.
```

## Who is affected

A person who reads the diff of a very large edit.

## If it is refused

The search needs a limit in any case, because nothing can stop it from outside.
