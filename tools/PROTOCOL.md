# toolhost.v1

The protocol between a program that wants a tool call done (the client) and the process that does it (the host).
Two hosts speak it: `fingers-toolhost`, the child process of the command line, over standard input and output,
and a sandbox runner over its own stream.

This document is frozen from the tag `tools-v0.1.0` on. A change goes through a proposal in `docs/notes/` first. The
Rust form of the messages is `fingers_tools::protocol`, and a test reads every example below with it.

## Framing

- One JSON object per line, UTF-8, ended by a line feed. No byte order mark, no empty lines.
- A request line has at most 4 MiB (4,194,304 bytes) without its line feed. The host skips a longer one without
  storing it.
- An answer line has at most 8 MiB (8,388,608 bytes) without its line feed. The ranges of the limits make every
  valid answer fit, although JSON may write one byte of text as six. A client treats a longer line as a damaged
  stream.
- Bytes after the last line feed may be half a request. The host never runs them.
- Requests are read strictly. A field of the message that is unknown, missing, `null`, out of its range or given
  twice makes the line a fault. Only `searchForm` may be missing. The fields inside `args` belong to the tool; the
  host ignores one it does not know.
- Answers are read loosely. A client ignores fields it does not know.
- Only messages go to standard output. Remarks for a person go to standard error.

## Requests

Every request has `v`, the version (1), and `op`.

### `exec`: run a tool

| Field | Type | Meaning |
| --- | --- | --- |
| `id` | string | The name of the call: 1 to 128 visible ASCII characters without a space. The engine uses the text form of its tool key, at most 104 bytes; a local client may use any id that it never repeats for another call |
| `tool` | string | `bash`, `read`, `edit`, `write`, `grep`, `find` or `ls` |
| `args` | object | The planned arguments, as canonical JSON (RFC 8785). The client has already checked and repaired them against the schema of the tool |
| `cwd` | string | The working folder, absolute. It must lie in the workspace of the host. A call with a relative one cannot run: it gets an `error` result under its own id |
| `searchForm` | `grouped` or `lines`, optional | How `grep` writes its matches: the path of a file once with its lines below it, or the path in front of every line. A missing field means `grouped`. The other tools do not read it |
| `limits.maxBytes` | integer, 1 to 262,144 | The largest size of the shown output. The notes a tool adds, such as `[Showing lines …]`, come on top. For `grep` it counts the text in the form that was asked for; in the grouped form the path lines are included |
| `limits.maxLines` | integer, 1 to 2³²−1 | The largest number of shown lines, for `read` and `bash`. The other tools limit the number of results through `args` |
| `limits.timeoutMs` | integer, 1 to 2³²−1 | The time after which the host stops the call. A shorter `timeout` in the arguments of `bash` wins. A `write` or `edit` that has begun to replace its file is not stopped any more: it finishes and answers with its real result. The time before the host starts the call does not count. |
| `limits.maxImageBytes` | integer, 1 to 4,500,000 | The largest picture `read` returns, in bytes before base64. For a larger one, one with a side above 8,000 pixels, or one whose size cannot be read, the answer is only a text that says so |

The limits have no defaults: the client always sends all four limits. The usual values are 51200, 2000, 120000 and
3750000; a call of `bash` often gets a longer `timeoutMs`.

A client does not send a name twice inside `args`; canonical JSON has no such object. The host does not look for it.
If it happens, the last value counts.

### `cancel`: stop a call

`id` names the call. The message has no answer of its own. A running call is stopped, with every process it
started, and gets its result (status `error`) within 2 seconds. A call that still waits does not run and gets its result
(status `error`) at once. There is one exception: a `write` or `edit` that has begun to replace its file is not stopped any
more. It finishes and answers with its real result, status `ok` when the file was replaced, and on a slow disk that can take
longer. A cancel for a call that is finished or unknown does nothing, and it is not remembered for a later `exec`.

### `close`: end the host

The host reads nothing more, stops the running and the waiting calls, answers them (with the same exception for a
`write` or `edit`), and ends with exit status 0. The end of the standard input means the same. For a runner, a lost
stream is **not** a `close`: a running command goes on, and a client that comes back asks for its result by sending the
same `exec` again.

## Answers

Every answer has `id` and `t`.

### `update`: output while a command runs

Only `bash` sends updates. `chunk` holds the next raw bytes of standard output and standard error in base64 (the
standard alphabet, with padding), at most 32 KiB before encoding. A chunk may end inside a character.

Updates are for a person who watches. The host may leave some out when a command prints faster than the client
reads. The result alone says what the command printed.

### `result`: the end of a call

| Field | Type | Meaning |
| --- | --- | --- |
| `status` | `ok` or `error` | `error` when the tool failed, was stopped, ran out of time, or its command ended with another exit code than 0 |
| `text` | string | Exactly what the model sees. The client changes nothing |
| `truncated` | boolean | `text` leaves out something the call asked for, because a limit was reached. The part of a file that `read` was not asked for does not count |
| `full` | string | The path of a file on the machine of the host with the complete output, or empty when there is none |
| `images` | list | The picture that `read` found, for the model. Each item is `{"mediaType":"image/png","data":"<base64>"}` in the standard alphabet with padding. Only `read` sends it, with at most one item of at most `limits.maxImageBytes`. `text` then says what kind of picture it is |
| `details` | object | Facts for the client. The model does not see them |

`images` is present only when it is not empty; the others are always present. A fact in `details` that a call does not
have is absent, never zero:

| Fact | Sent by | Meaning |
| --- | --- | --- |
| `contentHash` | `read`, `edit`, `write` | SHA-256 of the whole file in 64 lower-case hexadecimal digits: as `read` found it, as `edit` or `write` left it. It does not depend on `offset`, `limit` or a cut |
| `bytes` | all | For those three tools the size of that file, for the others the size of the complete output before anything was cut |
| `exitCode` | `bash` | The exit code of the shell; 128 plus the signal number when a signal ended it. Absent when the command never started |
| `diff` | `edit` | What the edit changed, with 4 lines of context, for a person to read: at most 262,144 bytes. `+` marks an added line, with its number in the new file; `-` marks a removed line and a space an unchanged one, both with their number in the old file. The numbers are padded on the left to one width. A line of spaces and `...` without a number stands where unchanged lines are left out |
| `diffTruncated` | `edit` | `true` when `diff` was cut. It is cut at a line end. Absent when `diff` is complete |
| `firstChangedLine` | `edit` | The first line that changed, counted from 1 in the new file |

A failed call may lack all of them. A picture and a diff never stand in one answer.

## Order

- Calls are independent. The host may run them side by side and answers each one when it is done, so results come
  in any order. A host runs at least 10 calls at once. Further calls wait. A host may refuse a call when too many
  wait: the call gets an `error` result and has not run, and the same `id` may be sent again. The sizes of
  `fingers-toolhost` are in [limits-and-clock.md](../docs/architecture/limits-and-clock.md).
- For one call, updates come before the result, in the order of the output. Nothing follows the result. A result is
  never left out, however slowly the client reads.
- A client that needs one call to see the effect of another waits for the first result. The host keeps no order
  between calls.

## One id runs once

The engine may lose a result and ask again. Therefore:

- Every `exec` line gets exactly one result line.
- The same `id` again, with the same `tool`, `args` and `cwd`, runs nothing. When the call is finished, the host
  sends the stored result. When it still runs, both lines are answered when it ends. New `limits` and another
  `searchForm` are ignored.
- The result of a cancelled call is stored like any other. A refused call (see Order) is not stored.
- "The same `args`" means the same bytes. A client sends canonical JSON, so equal values are equal bytes. The host
  keeps the SHA-256 of the text of `args` with the stored result.
- The same `id` with another `tool`, `args` or `cwd` is a fault, and the first call is not touched.
- Stored results are limited in number and size; the oldest one goes first. When one had to be dropped, the host
  answers its id with an error that says so. It never runs the call a second time.

## Faults

A line that the host cannot read or accept gets a result with the empty `id`, the status `error` and a `text` that
starts with `protocol fault:`. The text of a fault has at most 1 KiB, and its whole line at most 4 KiB; the host cuts
a longer reason. The host then goes on with the next line.

The `id` stays empty even when the broken line had one, because a call of that name may still run and the client
would take the fault for its result. A fault means that the client has a defect or the stream is damaged. The
client ends the host and treats its open calls as unknown. It never shows the text to the model.

A call that is well formed but cannot run, for example an unknown tool, arguments that do not fit, a relative
`cwd`, or a path that is not allowed, is not a fault. It gets an `error` result under its own id.

## Paths

The workspace and the folders in it that stay closed are set when the host starts. No message can change them.
For `fingers-toolhost` the workspace is the folder it is started in. The closed folders are given by the command-line
argument `--protect <path>`, which may be repeated; a path is absolute or relative to the workspace. Without the
argument no folder is closed.

A path that leaves the workspace, also through a symbolic link, is refused. This rule holds for the
file tools. A command of `bash` can reach whatever the sandbox around the host allows.

## Examples

`→` is a request and `←` an answer; the arrows are not part of the message. All examples use a folder with the
file `notes.txt`, which holds `one`, `two` and `three` on three lines, and an empty folder `src`.

The texts show the form of an answer. Their exact wording is not part of this protocol: `conformance/tools/` fixes
it.

### `read`

```jsonl
→ {"v":1,"op":"exec","id":"c1","tool":"read","args":{"limit":2,"path":"notes.txt"},"cwd":"/workspace","limits":{"maxBytes":51200,"maxLines":2000,"timeoutMs":120000,"maxImageBytes":3750000}}
← {"id":"c1","t":"result","status":"ok","text":"one\ntwo\n\n[2 more lines in file. Use offset=3 to continue.]","truncated":false,"full":"","details":{"contentHash":"b6285c57e8797db5d4c51c80d6f11938afda9b11c6a003549709189e9b4b92a2","bytes":14}}
```

### `edit`

```jsonl
→ {"v":1,"op":"exec","id":"c2","tool":"edit","args":{"edits":[{"newText":"2","oldText":"two"}],"path":"notes.txt"},"cwd":"/workspace","limits":{"maxBytes":51200,"maxLines":2000,"timeoutMs":120000,"maxImageBytes":3750000}}
← {"id":"c2","t":"result","status":"ok","text":"Successfully replaced 1 block(s) in notes.txt.","truncated":false,"full":"","details":{"contentHash":"bc85caa9b61bcf3a54ccfc800e2b0eda6c11fa5df4e0481c896d31cda2462eb2","bytes":12,"diff":" 1 one\n-2 two\n+2 2\n 3 three","firstChangedLine":2}}
```

### `write`

```jsonl
→ {"v":1,"op":"exec","id":"c3","tool":"write","args":{"content":"one\ntwo\nthree\n","path":"notes.txt"},"cwd":"/workspace","limits":{"maxBytes":51200,"maxLines":2000,"timeoutMs":120000,"maxImageBytes":3750000}}
← {"id":"c3","t":"result","status":"ok","text":"Successfully wrote to notes.txt","truncated":false,"full":"","details":{"contentHash":"b6285c57e8797db5d4c51c80d6f11938afda9b11c6a003549709189e9b4b92a2","bytes":14}}
```

### `bash`

```jsonl
→ {"v":1,"op":"exec","id":"c4","tool":"bash","args":{"command":"printf hello; exit 3","timeout":10},"cwd":"/workspace","limits":{"maxBytes":51200,"maxLines":2000,"timeoutMs":120000,"maxImageBytes":3750000}}
← {"id":"c4","t":"update","chunk":"aGVsbG8="}
← {"id":"c4","t":"result","status":"error","text":"hello\n\nCommand exited with code 3","truncated":false,"full":"","details":{"bytes":5,"exitCode":3}}
```

### `grep`

```jsonl
→ {"v":1,"op":"exec","id":"c5","tool":"grep","args":{"glob":"*.txt","pattern":"^t"},"cwd":"/workspace","searchForm":"lines","limits":{"maxBytes":51200,"maxLines":2000,"timeoutMs":120000,"maxImageBytes":3750000}}
← {"id":"c5","t":"result","status":"ok","text":"notes.txt:2: two\nnotes.txt:3: three","truncated":false,"full":"","details":{"bytes":35}}
```

### `find`

```jsonl
→ {"v":1,"op":"exec","id":"c6","tool":"find","args":{"pattern":"*.txt"},"cwd":"/workspace","limits":{"maxBytes":51200,"maxLines":2000,"timeoutMs":120000,"maxImageBytes":3750000}}
← {"id":"c6","t":"result","status":"ok","text":"notes.txt","truncated":false,"full":"","details":{"bytes":9}}
```

### `ls`

```jsonl
→ {"v":1,"op":"exec","id":"c7","tool":"ls","args":{},"cwd":"/workspace","limits":{"maxBytes":51200,"maxLines":2000,"timeoutMs":120000,"maxImageBytes":3750000}}
← {"id":"c7","t":"result","status":"ok","text":"notes.txt\nsrc/","truncated":false,"full":"","details":{"bytes":14}}
```

### `read` of a picture

For this example the folder also holds `dot.png`, a picture of one pixel.

```jsonl
→ {"v":1,"op":"exec","id":"c9","tool":"read","args":{"path":"dot.png"},"cwd":"/workspace","limits":{"maxBytes":51200,"maxLines":2000,"timeoutMs":120000,"maxImageBytes":3750000}}
← {"id":"c9","t":"result","status":"ok","text":"Read image file [image/png]","truncated":false,"full":"","images":[{"mediaType":"image/png","data":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAAAAAA6fptVAAAACklEQVR42mNgAAAAAgAB5Sfe/AAAAABJRU5ErkJggg=="}],"details":{"contentHash":"a4d4c009619311d9b83904acfd62fe3b7f918c312522bbcc6ad51cdec4fd1edf","bytes":67}}
```

### `edit` that adds a line

The new line 1 moves the others down. The diff shows them with their old numbers.

```jsonl
→ {"v":1,"op":"exec","id":"c10","tool":"edit","args":{"edits":[{"newText":"zero\none\n","oldText":"one\n"}],"path":"notes.txt"},"cwd":"/workspace","limits":{"maxBytes":51200,"maxLines":2000,"timeoutMs":120000,"maxImageBytes":3750000}}
← {"id":"c10","t":"result","status":"ok","text":"Successfully replaced 1 block(s) in notes.txt.","truncated":false,"full":"","details":{"contentHash":"14d26036be54fbd9d19b7766d40b736669e5732c4b831c969b3092ce952b50c6","bytes":19,"diff":"+1 zero\n 1 one\n 2 two\n 3 three","firstChangedLine":1}}
```

### A cancelled call and the end

```jsonl
→ {"v":1,"op":"exec","id":"c8","tool":"bash","args":{"command":"sleep 60"},"cwd":"/workspace","limits":{"maxBytes":51200,"maxLines":2000,"timeoutMs":120000,"maxImageBytes":3750000}}
→ {"v":1,"op":"cancel","id":"c8"}
← {"id":"c8","t":"result","status":"error","text":"Command aborted","truncated":false,"full":"","details":{"bytes":0}}
→ {"v":1,"op":"close"}
```

### A fault

A client sends version 2:

```jsonl
← {"id":"","t":"result","status":"error","text":"protocol fault: version 2 is not supported, this host speaks version 1","truncated":false,"full":"","details":{}}
```

## Changes after the first release

An answer may get a new field within version 1, because a client ignores what it does not know. A new field or a new
value in a request needs a new version from the tag `tools-v0.1.0` on, because an older host refuses it.
