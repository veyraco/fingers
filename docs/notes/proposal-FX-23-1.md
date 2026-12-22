# Proposal FX-23-1: the texts that no recorded answer has

**Status: accepted (GR679, GR680).** Applied by FX-47 with changes: the texts are files under `conformance/texts/`, and a
tool that panicked answers with `engine/tool_internal_error.txt`. `not a regular file` stays in the code. The text for the
time limit of a file tool was ruled before (GR663). The page below is as it was proposed.

The old tools had no limit of time except for `bash`, never kept a result by id, and called other programs. So some
answers of the port have no text to copy. Each one stands in one constant and is easy to change.

## The time limit of a tool other than `bash`

**Ruled (GR663).** `limits.timeoutMs` applies to every tool (GR618). The text is
`conformance/texts/engine/tool_timeout.txt`, and `fingers-tools/src/tools/stop.rs` reads it from there:

```text
Operation timed out after {{timeout_seconds}} seconds
```

- The number is the limit in seconds, written like the one of `bash`, for example `120` or `0.5`.
- It is the whole answer. What was found before is not shown.
- For `write` and `edit` the limit counts only until the file is replaced, so the text always means that no file was
  changed. `tools/PROTOCOL.md` says it too.
- When a call is cancelled and late at once, it says `Operation aborted`.

## The other texts

| When | Text | Where |
| --- | --- | --- |
| The result of a finished call was dropped (`tools/PROTOCOL.md`, One id runs once) | `The result of this call is no longer available. The call was not run again.` | `RESULT_DROPPED` in `fingers-toolhost/src/serve.rs` |
| 256 calls, or 64 MiB of arguments, already wait for a worker | `Too many tool calls are waiting. The call was not run.` | `TOO_MANY_CALLS`, same file |
| A tool panicked | `The tool failed because of an internal error.` | `TOOL_FAILED`, same file |
| The path is a pipe, a socket or a device | `not a regular file`, with the operation and the path where an error of the system has them too | `regular` in `fingers-tools/src/tools/disk.rs` |
| The complete output of a command could not be written to a file | `could not be saved` in the place of the path, so the note ends with `Full output: could not be saved]` | `NOT_SAVED` in `fingers-tools/src/tools/bash.rs` |

## A frozen text that is wrong

`conformance/texts/tools/write/success.txt` holds the single word `text`. The recorded answers in
`conformance/tools/write.json` and the old code (`core/tools/write.ts`) say:

```text
Successfully wrote to {{path}}
```

It looks like a mistake when the texts were extracted (FX-06). The port uses the recorded answer, as the constant
`SUCCESS` in `fingers-tools/src/tools/write.rs`. Proposed: put the right text into the file, and then read it with
`frozen!` like all others.

## Who is affected

The model, which reads these texts in the rare calls they are for. No client may depend on them: `tools/PROTOCOL.md`
says that the wording is not a part of the protocol.

## If it is refused

Another wording means changing the constant.
