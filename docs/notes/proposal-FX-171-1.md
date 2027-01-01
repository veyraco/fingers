# Proposal FX-171-1: a deviation for a tool call at a reached limit

**Status: open.** The job has no range of deviation ids, so the entry has none yet. The next free one is asked for.

## The entry

**After a limit of the run no tool call runs.**

- Legacy: the calls of the answer that reached a limit still ran when the rules allowed them.
- Fingers: every call after the limit is refused with `loop/denied_stopped.txt`, also an allowed or an approved one.
- Corpus: `conformance/rpc/limit-max-cost.jsonl` shows its `read` call as run. The recording stays as it is; the replay
  tests of `rpc` and `cmd/fingers` expect the refusal instead.

## Who is affected

A host of the managed mode: it sees `tool_execution_end` with `isError` for these calls. The protocol does not change.
