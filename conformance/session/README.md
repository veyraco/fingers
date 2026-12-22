# Session files

What the frozen TypeScript code makes of a session file, in the versions 1 to 3. A session is a file of JSON lines: a
header, then entries that form a tree. The active branch ends at the last entry of the file.

| File of a case | Holds |
| --- | --- |
| `case.json` | What the case is for; `leaves` names other entries to look at the conversation from |
| `session.jsonl` | The file before it is opened. It is the input and is byte exact: some have no final line feed |
| `opened.jsonl` | The file after it was opened. It is missing when the file is refused |
| `expect.json` | What a program reads from it, or the `error` |

In `expect.json`:

| Field | Means |
| --- | --- |
| `leaf`, `name` | The active entry and the name of the session |
| `projections` | One for the active entry (`leaf` is `null`) and one for each of `leaves` |
| `entries` | Ids of the entries on the way, in the order of the conversation, and how many messages each one gives |
| `messages` | The conversation |
| `model_messages` | The same as a model gets it: commands, notes and summaries have become messages of the user |

- Version 1 has no ids. The old code gives random ones; here they are `00000001`, `00000002` and so on. The port may
  choose others, but they must form the same chain.
- A file of version 1 or 2 is written again as version 3. The order of the keys in `opened.jsonl` is the old one and is
  no rule for the port.
- Lines that are not JSON are skipped.
- A file of version 3 is not written again, and its lines stay as they are, also the ones that are skipped. Opening
  makes one change only: it adds a line feed when the last line has none (cases `v3-no-final-newline` and
  `v3-half-last-line`).
- The conversations are made up. The long transcripts in the tests of the frozen tree are left out on purpose: they
  look like the real work of a developer.
