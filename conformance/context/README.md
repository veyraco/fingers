# Vectors for keeping a conversation small

What the frozen TypeScript code does when a conversation grows: where it is cut, what the summary call is asked, and
the steps that save tokens before that. Each file explains its results in `about`. The written form of texts and the
fields `about`, `expect` and `deviation` are described in [the tool vectors](../tools/README.md).

| File | Holds | Vectors |
| --- | --- | --- |
| `estimates.json` | Tokens of a message and of the context | 12 |
| `cut-points.json` | Where a conversation is cut, and what is summarized | 29 |
| `summaries.json` | The requests of a summary, word for word, and the summary that is stored | 18 |
| `branches.json` | What the summary of a branch that is left covers | 5 |
| `prune.json` | Old tool results replaced by a note, at 50 and at 75 percent of the limit | 19 |
| `trim.json`, `error-lines.json` | A long shell output cut to its error lines and its last 20 lines | 59 |
| `read-cache.json` | A second identical read gives a note, a third the text | 15 |
| `routing.json` | The cheaper model of a sub-task | 23 |
| `savings.json` | The lines about saved tokens | 10 |

- The entries are those of a [session file](../session/README.md), on one branch, with the ids `e1`, `e2` and so on.
- `keepRecentTokens` is 20,000 when a vector does not set it.
- **When** a conversation is compacted is not in the corpus. The old rule (the window less 16,384 tokens) is not the
  rule of the port. The stages of `prune.json` are parts of `limit`, whatever limit the port has.
- In `prune.json` a batch of the first stage must free twice the tokens behind it that the provider then has to cache
  again (the rewrite factor); the second stage does not ask. `rewrite-just-worth-it` and `rewrite-just-not` lie on the
  two sides of that border.
- `price` in `routing.json` is a mix of the prices in the vector. No price here is the price of a real model.
