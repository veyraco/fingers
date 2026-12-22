# Proposal FX-23-1: the texts that no recorded answer has

**Status: proposed.** Contract files touched: new files under `conformance/texts/tools/`, and the broken
`conformance/texts/tools/write/success.txt`. The code of FX-23 already says these texts; nothing in this pull request
changes the folder.

The old tools had no limit of time except for `bash`, never kept a result by id, and called other programs. So some
answers of the port have no text to copy. Each one stands in one constant and is easy to change.

## The time limit of a tool other than `bash`

`limits.timeoutMs` applies to every tool (GR618). The suggested text:

```text
Operation timed out after {{timeout_seconds}} seconds
```

It follows the two texts that exist: `Operation aborted` for a cancelled file tool, and
`Command timed out after {{timeout_seconds}} seconds` for `bash`. The number is the limit in seconds, written like the
one of `bash`, for example `120` or `0.5`.

- Where: `OUT_OF_TIME` in `tools/crates/fingers-tools/src/tools/stop.rs`.
- Suggested file: `conformance/texts/tools/common/timeout.txt`.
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
