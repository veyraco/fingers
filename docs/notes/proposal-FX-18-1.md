# Proposal FX-18-1: DV-42, the diff of an edit compares only what is near it

**Status: proposed.** Contract file touched: `conformance/DEVIATIONS.md`. The code of FX-18 already works this way;
nothing in this pull request changes the file.

## What differs

The diff in `details` is for a person. The model does not see it.

- The old code compared the whole file before and after. The port compares the lines around each edit, 32 on each side.
  The result differs when a change can slide along equal lines for more than 32 lines: when one of 100 equal lines is
  removed, the old code shows the last of them as removed, and the port shows one nearer to the edit. Both diffs are
  right.
- The old code always looked for the shortest diff. Its time grows with the square of the number of changed lines, so one
  call that replaces a large file can take minutes. The port stops at 4,000 changed lines and then shows everything
  between the equal lines at the start and at the end as removed and added.

## The entry

```md
## DV-42

**The diff of an edit compares only the lines near it, and is not always the shortest.** Decision: FX-18.

- Legacy (`packages/coding-agent/src/core/tools/edit-diff.ts`): the whole content before and after goes through
  jsdiff, whatever its size.
- Engine: 32 lines on each side of an edit are compared. With more than 4,000 removed and added lines, all lines
  between the equal start and the equal end are shown as removed and added.
- Unchanged: the form of the diff, its 4 lines around a change, the file, and what the model receives.
- Corpus: no vector reaches either case.
```

## Who is affected

A person who reads the diff of a very large edit, or of an edit inside many equal lines. `firstChangedLine` follows the
diff, so in the second case it is nearer to the edit too.

## If it is refused

The first point goes away by comparing the whole content in `edit/diff.rs`, at the price of a pass over the file. The
second needs a limit in any case, because nothing can stop the search from outside.
