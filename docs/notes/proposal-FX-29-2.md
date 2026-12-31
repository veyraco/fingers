# Proposal FX-29-2: tool calls of a script in the sandbox

**Status: decided, the first way** (entries of their own in the journal, kind `script_calls`). Built: [FX-54](../built/FX-54.md). The
text below is the proposal as it was written.

## The question

A script that runs in the sandbox may call the tools of the run (TL18), at most 200 times, through the same request as an
external loop. The script is itself a tool call of the run. So its calls are calls inside a call that has no result yet.
Three things have no form for that today:

- **The journal.** `Answer` holds the calls of a turn and `Results` their results, by number. A call that comes later,
  while the turn is open, has no place; a second `answer` entry would make the reader refuse the results of the first one
  (`engine/convert.go`, `history`; `session/journal.go`).
- **The tool key.** Its last part is the number of the call within the turn. Numbers for calls of a script must not meet
  those of the answer, and must be the same when a request is repeated.
- **The task of the run.** It waits for the script (`engine/calls.go`, `hand`), and it is the only one that may write the
  journal.

A fourth thing is missing in the request: `engine.ExternalCall` does not say which script the call comes from. So the call
that it belongs to is not known, and 200 calls for each script cannot be counted.

## Two ways

1. **Entries of their own.** A `script_calls` entry names the call it belongs to, the external id and the plan; its result
   is an entry of the same kind. The task of the run serves requests while it waits for a tool. Every reader learns the new
   kind.
2. **Rows only.** Changes get their rows as always, with numbers from 1,001 on. The journal keeps nothing; the script's
   own result tells the model what happened. After the death of a copy a repeated request finds its row for a change, and
   a reading call runs again.

## Recommendation

The first way: FG8 asks for the first result of a repeated request, and the second way cannot give it for reading calls.
It belongs together with the sandbox session, which starts the scripts.
