# Proposal FX-16-2: DV-54, a system change never edits the start of a request

**Status: proposed.** Contract file touched: `conformance/DEVIATIONS.md`. The code of FX-16 already works this way;
nothing in this pull request changes the file.

## What differs

Some providers take no system message in the middle of a conversation (`Switches.SystemInMessages` is false). For them
the old code writes the change into the system prompt at the start and drops the later message. That changes the first
bytes of the request, so the provider's cache is lost. FG18 forbids it.

## The entry

```md
## DV-54

**A system change for a provider without system messages in a conversation arrives as a notice.** Decisions: FG18, FX-16.

- Legacy (`packages/ai/src/utils/transcript.ts`, `collapseSystemMessages`): all system messages are folded into the
  first one, and the later ones are left out.
- Engine (`prompt`): the prefix stays as it is. The change is appended where it happened, with the texts
  `prompt/section_updated.txt` and `prompt/section_removed.txt`, as a notice. A change of tools has no text: the tool
  list of the prefix counts, and it holds the tools the run has.
- Unchanged: providers that take system messages in a conversation, the texts, the order of the changes.
- Corpus: the vectors of `prompt/patches.json` hold for both ways.
```

## Who is affected

Sessions in which sections of the system prompt change, on a provider without such messages. A job order does not change
its sections during a run.

## If it is refused

The engine has to build the prefix again after every such change, and pays for a cold cache each time.
