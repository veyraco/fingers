# Proposal FX-31-3: open points of managed RPC

**Status: open.** For each point the code takes the careful way or the way of the old code, as written here. None of them stops
the work.

| # | Point | Now | Recommendation |
| --- | --- | --- | --- |
| 1 | A `write` through a link to a file that does not exist, outside the workspace | `rpc/path.go`, `physicalPath`: the call is allowed, because the vector `link-to-nothing` of `conformance/tools/policy.json` records it so. The tool host does not write through the link | Refuse it with "Tool path cannot be resolved" and change the vector: a person should not be asked about a call that cannot run |
| 2 | `compact` after a limit was reached | `rpc/commands.go`, `command`: the caller asks for it itself, so it runs, as before. It costs a model call beyond the limit | Refuse it with `busy`, or say in the contract that a limit holds for runs only |
| 3 | A secret that a stream cuts in two | `rpc/events.go`, `writeRaw`: each record is cleaned alone. A key that a model repeats, half in one `message_update` and half in the next, is not seen. The final `message_end` is clean | Hold back the end of a text that could be the start of a secret. It costs a few characters of delay |
| 4 | `run_ref.app` in the questions to the memory is `hands`, and the key of a kept memory begins with `hands-run:` | `rpc/memory.go`, `origin`, and `rpc/commands.go`, `configure`: the values of the transcript `memory-telemetry-relay.jsonl` and of old sessions | Keep them in v1. They are data that other programs compare |
| 5 | The words around the memory in the prompt, and the texts of the two memory tools | Not in `conformance/texts/`: they belong to the Host, which shows the memory to the model | Part 2 takes them from the old code into the texts |
| 6 | Secrets in a session file | `rpc` takes them out of checkpoints, records and log lines. The file of a running session is written by the Host | Part 2 passes the same secrets to its writer, or keeps the file below a folder that only the caller reads |
