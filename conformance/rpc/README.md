# Managed RPC transcripts

What a host and `fingers --mode rpc --managed` say to each other, line by line, for typical runs. The Go command
line is tested against these files. Eight of them are copies of the golden transcripts of the old TypeScript code, which
is not in this repository any more; `compaction.jsonl` and `limit-picture.jsonl` were written for this program.

| File | Shows |
| --- | --- |
| `managed-run.jsonl` | A complete run: handshake, configuration, credentials, tools, a steering message, the result |
| `approval.jsonl` | Calls that wait for the host's approval, one of them of an MCP tool |
| `approval-rules.jsonl` | Approval rules for a kind of call and for one tool |
| `limit-max-cost.jsonl` | A run that stops at its cost limit |
| `limit-picture.jsonl` | A picture goes in with the prompt, the answer reaches the cost limit, and its tool call is refused |
| `compaction.jsonl` | A second message needs a summary first, and the result of the compaction names the model and its use |
| `checkpoint-fork.jsonl` | Export of a checkpoint, and a new session that starts from it |
| `memory-telemetry-relay.jsonl` | Memory requests and telemetry spans that the host relays |
| `model-error.jsonl` | A run that ends because the model fails |
| `subagents.jsonl` | Sub-agents, told apart by `agent_id` |

`contract.json` holds the contract of the protocol: a JSON Schema for each kind of record, `command`, `response` and
`event`, and what they share, `common`. The references among them go by the `$id` of each. It was moved here
from the old code, and the text of the schemas did not change. `rpc/contract_test.go` holds the package `rpc` against it.

## Format

One JSON object per line: `{ "dir": "in" | "out", "record": { … } }`. `in` is a command of the host, `out` a record that
Fingers writes.

## What differs from the originals

This is about the eight copies.

- Two internal host names are replaced by `model-proxy.example.com` and `mcp.example.com`.

`conformance/format_test.go` proves that nothing else differs: it turns the names back and compares the SHA-256 of each
file with the one of its original. Keys and tokens in the files are made up.

## How a replay is compared

The transcripts were written by hand, not recorded, so a replay is not compared byte by byte. The rules are those of the
old test. That test replayed six of the files; the
old code was tested against `model-error.jsonl` and `subagents.jsonl` only in parts, by other tests.

- The host sends each `in` record when the `out` record before it has arrived. The answers of the model are the
  `message_end` records of the assistant; an answer that is an error is a failing model.
- The same types of records come in the same order. These are left out of the comparison: `message_update`,
  `tool_execution_update`, and `message_start` and `message_end` of system messages and tool results.
- `seq` starts at 1 and grows by exactly 1 with every record that is not a `response`.
- Every command gets exactly one `response`, with the same `command` and `success`; for `credentials`, `prompt` and
  `steer` also with the same data. `approval_response` and `memory_response` are answers themselves and get none.
- Equal: call id, tool name, error flag and error text of `tool_execution_end`; `file_changed` without its `seq`;
  provider, model, tokens and costs of `usage`; level and code of `notice`; `aborted` of `agent_settled`; status, stop
  reason, text, turns, failure code and usage of `result`. Costs may differ by 1e-9.
- The replay puts its own workspace, checkpoint folder, address, expiry and checkpoint hash in place of the written
  ones. Ids of approvals are matched by their order.
- A tool of an MCP server is written `<server>__<tool>` in the transcripts. Fingers calls it `mcp__<server>__<tool>`.
- `hello` may announce more than the transcript, because a capability was added later (`approval_rules`).
- No credential of the transcript appears on standard output, on standard error or in a session file.
