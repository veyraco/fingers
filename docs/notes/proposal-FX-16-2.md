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
  `prompt/section_updated.txt` and `prompt/section_removed.txt`, as a notice. A change of tools has no text and is left
  out: the tool list of the prefix counts, and it still holds the tools from before the change. So the engine has to
  build a new prefix, with the tools that `Replay` gives, after such a change. The same holds for a provider that takes
  system messages but no tool changes in a conversation.
- Unchanged: providers that take system messages in a conversation, the texts, the order of the changes.
- Corpus: the vectors of `prompt/patches.json` hold for both ways. Six files of `dialect/requests/` hold the legacy
  result, the folded form, for the connections that take no system messages in a conversation: `system-message-later`,
  `system-sections`, `tools-added`, `tools-added-between-call-and-result`, `tools-removed` and `tools-redefined`. They
  stay as they are. A family never folds, so the test of a family gives it the folded form for such a connection: the
  state of all system messages, as `Replay` gives it, goes into a new prefix, the later system messages are left out,
  and the request must equal the recorded one. For connections with both switches the test sends the changes as system
  blocks. The notice itself is tested in `prompt`.
```

## Who is affected

Sessions in which sections of the system prompt or the tools change, on a provider without such messages. A job order
changes neither during a run.

## If it is refused

The engine has to build the prefix again after every such change, and pays for a cold cache each time.
