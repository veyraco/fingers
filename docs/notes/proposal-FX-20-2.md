# Proposal FX-20-2: DV-50 to DV-53, where the context policy differs from the old code

**Status: proposed.** Contract file touched: `conformance/DEVIATIONS.md`. The code of FX-20 already works this way;
nothing in this pull request changes the file. Two vectors of `conformance/context/` are affected; the tests name them
with the entry.

## The entries

```md
## DV-50

**A repeated read is known by the hash of the file, and by its arguments.** Decision: FX-20 (specification of the job).

- Legacy (`ee/src/token-saving/read-cache.ts` 60-98, `index.ts` 74): a file is unchanged when its time, its size and the text of the
  read are the same. The code looks the file up on the local disk. Two spellings of one path are one file. A pruned
  read makes the other reads of its file new.
- Engine: a file is unchanged when the content hash that the tool host sends with the result, and the text of the read,
  are the same. The engine reads no file. The range is known by the digest of the arguments, so a second spelling of the
  path is another read and gets the text. A changed time alone does not make a file new. A pruning makes the reads of
  every file new, because the policy does not see which files it took out.
- Unchanged: the second identical read gives the note, the third the text; a change by `write` or `edit` makes the reads
  of that file new, a compaction those of every file; a text shorter than the note, a failed read and an image are
  passed on.
- Corpus: `context/read-cache.json`, `same-file-other-spelling` gives the text. In the other vectors the time and the
  size stand for the content.

## DV-51

**Long output is trimmed for every tool, by lines and by bytes, and only when the whole of it can be fetched.**
Decision: FX-20 (specification of the job).

- Legacy (`ee/src/token-saving/trim.ts` 23, 57-113): only `bash` and `powershell`, only by lines. Without a file of the
  tool the code writes one.
- Engine: every tool except `read`, whose text the model asked for as it is. After the cut by lines, output that is
  still longer than 16 KiB loses the middle of its longest lines, with the mark `… N bytes …`. Output without a
  reference to the whole of it is not trimmed: the engine writes no file.
- Unchanged: the 60 lines, the last 20, the first 30 error lines, what an error line is, and the texts.
- Corpus: no vector differs. `context/trim.json` holds no output above 16 KiB, and its `other-tool` is a `read`.

## DV-52

**After a failed attempt the last question stays word for word.** Decision: FG26, FG31.

- Legacy (`packages/coding-agent/src/core/compaction/compaction.ts` 818-843): when an edit took a failed answer out and
  the question before it alone reaches the tokens to keep, the cut moves behind the question, and the question is
  summarized as the start of a split turn.
- Engine: a failed answer never becomes a piece, so the cut does not know of one. It stays in front of the question.
- Corpus: `context/cut-points.json`, `omitted-attempt`: kept from `e3`, no split turn. The older turns are summarized
  as recorded.

## DV-53

**An answer without text is no summary.** Decision: FG26.

- Legacy (`packages/coding-agent/src/core/compaction/compaction.ts` 585-593, 742-752): an answer that failed, was cut by
  the output limit or calls a tool is refused. An empty answer is stored, and the older turns are lost.
- Engine: an answer without text is refused as well, and so is every answer that did not end by itself (refused, stopped,
  out of time).
- Corpus: no vector reaches this case.
```

## Who is affected

- DV-50: a model that reads one file under two spellings gets the text twice, as without token saving.
- DV-51: long output of search, fetch and other tools is shorter than before.
- DV-52: a last question of more than 20,000 tokens stays whole. When it does not fit the window together with the fixed
  prompt, a compaction cannot help, and the run has to say so.
- DV-53: a run that would have gone on without its history makes no compaction instead.

## If it is refused

DV-50 needs the resolved path and the range in `compact.ToolCallInfo`. For DV-51 the byte rule and the list of tools are
each one place in `ee/saving/trim.go` and `ee/saving/saving.go`. DV-52 needs a kind of piece that stands for a failed
answer. DV-53 is one case in `SummaryPart.Text`.
