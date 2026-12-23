# Proposal FX-31-2: the entries DV-68 to DV-72, where managed RPC differs from the old code

**Status: accepted with changes, entered by FX-31.** The entries in `conformance/DEVIATIONS.md` are the ones that hold; this page
keeps what was asked. Changed are DV-68 (256 MiB for what waits, a place for an `abort`), DV-69 (`compact` after a limit is
refused, and nobody is asked about a call), DV-70 (a link to nothing; a tool of an unknown server; a page without a host; the
bound of the spellings), DV-71 (the memory of another run is taken out of an import) and DV-72 (no piece of a secret in a stream).

The seven transcripts of `conformance/rpc/` do not show any of these differences. Paths under "Legacy" are below `legacy/ts/`;
`managed/` stands for `packages/coding-agent/src/modes/rpc/managed/`. FX-31 has no range of its own; these ids are the first of
the range that begins at DV-68, and nobody else had taken them when this page was written.

## DV-68

**Commands are done one after the other, and what waits is bounded.** Decision: D4.

- Legacy (`managed/managed-rpc-server.ts`, `WORK_COMMANDS`): `prompt`, `steer`, `follow_up` and `compact` went through a queue of
  their own, so `get_state` could be answered before a `compact` that came earlier. The queue and the length of a line had no
  bound.
- Engine: every command is done and answered in the order in which it came. Only the answers to questions of the program overtake
  them, and an `abort` ends the wait of what came before it. When 256 commands wait, the next one is answered with `busy` at once.
  A line of more than 128 MiB is not kept and is answered with `parse_error`.
- Corpus: no transcript has a command that overtakes another one.

## DV-69

**A message after a limit never reaches a model, whatever command brings it.** Decision: D4.

- Legacy (`managed/managed-rpc-server.ts` 1426): a `prompt` after a limit got a run without a model call. `steer` and
  `follow_up` did not have this check, and did not look for credentials.
- Engine: all three get such a run while nothing is active, with the notice `limit_reached` and a result, and all three need
  credentials.
- Corpus: `limit-max-cost.jsonl` ends with the run that reached the limit.

## DV-70

**The reader refuses what two readers could understand differently, and its errors hold no value.** Decision: D4.

- Legacy: the contract was checked and nothing else. The errors were those of the schema check and of `JSON.parse`, which quote
  the text.
- Engine: refused besides: a port that does not exist or an address in brackets that is none; an address without a host;
  `entry_id` with the mode `resume`; two tool servers where the names of the tools of one could be those of the other
  (`my-docs` and `my_docs`, `a` and `a__b`), because a call would be judged by the approval policy of the wrong server. A problem is
  told by the name of its place. A checkpoint path that is a link to nothing is refused.
- Corpus: no transcript has such a command.

## DV-71

**Forks and checkpoints need a session that stands still, and unknown ids have the code `not_found`.** Decision: D4.

- Legacy: `fork` and `clone` while a run was active stopped it. An unknown `entryId` gave the code `internal`
  (`packages/coding-agent/src/core/agent-session-runtime.ts` 295, 302). The header of a fork had `parentSession`, a path on the old
  machine.
- Engine: `busy` while a run is active; `not_found`; no `parentSession`. The answer of an import names the old session in
  `forked_from`.
- Corpus: `checkpoint-fork.jsonl` forks between runs.

## DV-72

**What is only told and never acted on.** Decision: D4.

- `get_session_stats` has no `contextUsage`: the size of the context is known to the engine and not to this package.
- `file_changed` has no counts for a file of more than 4 MiB or after more than 4,000 changed lines. The old code compared
  files of any size.
- A failed attempt that the program repeats is not reported to the memory as an outcome; only the end of the run is.
- The notice without a memory reads "The memory is unavailable; the run continues without it."; it named a product before.
- A run that ends before it began, because the session gave up after `started`, has the events `agent_start`, `agent_end` and
  `agent_settled` and a result with `agent_error`.
- Corpus: no transcript shows any of it.

## Recommendation

Accept the five entries. They change no message of the contract.
