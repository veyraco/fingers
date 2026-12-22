# Corpus: the provider families

What the frozen TypeScript code sends to a model provider and what it makes of the answer, for the families
`openai_chat` and `anthropic_messages`. The files are recorded, never written by hand; only the folder `engine/` is
written by hand (see below). The inputs are in `legacy/ts/extract/dialect/cases/`, and the workflow `legacy-extract`
(area `dialect`) reproduces every recorded file. Each file names its legacy source in `source`.

| File | Holds |
| --- | --- |
| `connections.json` | The connections: model, family and compatibility flags |
| `requests/<name>.json` | One neutral conversation and the request each connection sends for it |
| `streams/<name>.json` | One recorded answer and the neutral events it becomes |
| `errors.json` | Error texts and their class, and the retry rules |
| `engine/<stream name>.json` | What the engine makes of a recorded answer where it deviates from the legacy code |

## Requests

`conversation` is the input: `system`, `tools`, `messages` and `options`. The messages have the names of the legacy
code, with these differences:

- `from: "another model"` on an answer: another model wrote it, so its reasoning is not sent back.
- `signature` of a thinking part has one value for each family. It must reach the body byte for byte.
- `effort` on an answer: the thinking level it was written with.
- `toolsAdded`, `toolsRemoved` and `sections` on a system message in the middle of the conversation.

`requests` has one entry for each connection: `path`, `headers` and `body`. A port passes when its body is equal as
JSON after the transport fields are removed.

The order of keys in a body carries no meaning, with one exception. `function.arguments` of a chat-completions body is
a string: the compact JSON of the call's `arguments`, in the key order the conversation file gives, with no HTML
escaping. It is compared as a string. For example, `arguments` of `call_2` in `requests/parallel-tool-calls.json` is
`{ "path": "b.txt", "limit": 10 }`, and the body holds `"{\"path\":\"b.txt\",\"limit\":10}"`. A reader must therefore
keep the key order of `arguments` in `conversation.messages`.

- Transport fields of the body: `stream`, `stream_options`. They belong to the last hop, not to the conversation.
- Only headers that carry a decision of the adapter are recorded: `anthropic-beta`, `anthropic-version`,
  `session_id`, `x-client-request-id`, `x-session-affinity`, `x-session-id`. No file holds a key.

`unverified: "unverified against a server"` marks the three Qwen connections. Their thinking formats are what the
legacy code sends; nobody has tried them against the server that will be used.

## Streams

`stream` is the answer in pieces of text. Join them and cut them anywhere: the events must be the same for a cut at
every byte. `end` says how the connection ends: `closed` or `reset`. `broken: true` marks the streams that end too
early or with an error. `expect.events` are the events in order, `expect.message` is the finished answer.

`<JSON error of the engine>` stands for the wording of the JavaScript engine. A port writes its own.

## Where a port must not copy the legacy code

The files hold what the legacy code does, also where that is wrong. These points were seen while recording:

- `anthropic-crlf`: when a piece ends between CR and LF, the legacy reader loses the event. `legacy_fault` says so.
  The recorded events are those of the uncut stream and hold for every cut.
- `anthropic-content-in-block-start`: arguments that arrive in `content_block_start` are lost, and the call ends
  with `{}`.
- `openai-broken-in-tool-call` and `openai-output-limit-in-tool-call`: half a tool call ends with `toolcall_end` and
  an `argumentsError`. The engine must never hand on half a tool call.
- `anthropic-broken-in-tool-call`: the answer inside the error still holds the half call, with the arguments read so
  far.
- Requests with tools to a model that takes tool changes in the conversation declare a placeholder tool with a name
  of the earlier product.

## Where the engine deviates

A file in `engine/` has the name, the form and the `stream` of a file in `streams/`, but the events and the answer the
engine must give, and `deviation` names the entry of [DEVIATIONS.md](../DEVIATIONS.md) that says why. These files are
written by hand; the recorder neither writes nor checks them, and the recorded file stays as it is. A test of the
engine uses the file in `engine/` when there is one and the recorded file otherwise.

The streams `openai-content-filter` and `anthropic-refusal` have no file in `engine/`: only the end differs, and the
tests expect the stop of DV-33 in place of the recorded error.

## Errors

`texts` has the class of each error text: `overflow` (the conversation is too long: compact, then try once more),
`retry` (try again later) or `final`. A text that fits both is `overflow`. `finished_answers` are answers without an
error that still mean overflow or a cut that can be repeated. `http_failures` says which status is tried again and how
long the server may ask to wait, `retry_delays` gives the waiting times without jitter. `source` of an entry is one
file name or a list of them.
