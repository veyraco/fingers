# The scenario format `fingers.scenario.v1`

A scenario is one JSON file under `conformance/loop/`. It scripts a model, its tools and the person who uses them,
and says what the agent loop must do. The Go tests read them. The results were recorded from the TypeScript loop that
the engine is ported from: a recorder, which is not in this repository any more, played each file through it once.

`conformance/format_test.go` checks every file against this document. Managed RPC transcripts have a format of their
own: see [rpc/README.md](rpc/README.md).

## Rules

1. **A difference is a failure.** The engine must give exactly `expect`.
2. **A wanted difference has a name.** Where the engine does something else than the old code on purpose,
   `deviation` names the entry of `conformance/DEVIATIONS.md`. Then `expect` holds what the engine must do, and
   `legacy` what the old code did. In every other file `expect` is the recording and nobody edits it by hand.
3. **Messages have ids.** The old loop told messages apart by object identity, which no file can hold.
4. **Time is scripted.** Every time in a file is a number of milliseconds that the script itself sets. No clock is
   read, so two runs of a scenario give the same bytes.

## Fields

| Field | Meaning |
| --- | --- |
| `format` | `fingers.scenario.v1` |
| `id` | `loop/<name>-<number>`, the path of the file without `.json`. The number is unique and never changes |
| `title` | The rule that the scenario protects, as one sentence |
| `source` | Where the case comes from: `PI v1.6.0: <file> :: <name of the test>`, or the function that has the fault. PI is the project that Fingers is derived from ([NOTICE](../NOTICE)). A case that PI does not have names itself: `scenario <id> :: <name of the test>` |
| `note` | Optional: where the scenario departs from its source, and why |
| `entry` | Optional, it only mattered to the recorder: `loop` played the scenario through the bare loop function instead of the `Agent` class |
| `start` | Optional: the state before the first input |
| `settings` | Optional: how the loop is set up |
| `tools` | The tools that exist |
| `model` | The answers of the model |
| `toolResults` | What each call does, by call id |
| `hooks` | Optional: what the hooks do |
| `listeners` | Optional: what an observer of the events does |
| `inputs` | What the person does, and when |
| `deviation` | `null`, or the id of an entry of `conformance/DEVIATIONS.md` |
| `expect` | What must happen |
| `legacy` | Only with a deviation: what the old code did. It is there to be read; no test of the engine uses it |

### `start`

| Field | Meaning |
| --- | --- |
| `system` | The system prompt |
| `tools` | Names of the tools that are present; without the field, all of `tools` |
| `transcript` | Messages that are already there |
| `thinking` | Thinking level; without the field, off |
| `session` | Session id |

`system` and the tools become the system message `s0` at the head of the transcript. There is no such message when
both are empty or when the transcript already begins with a system message.

### `settings`

| Field | Meaning |
| --- | --- |
| `toolExecution` | `parallel` (default), or `sequential`: every batch runs in order |
| `steering`, `followUp` | How many messages of the queue go into one request: `one-at-a-time` (default) or `all` |
| `keepLast` | The request holds only this many of the last messages |
| `roles` | What happens to a message of an unknown role in a request: `omit`, or `user` (it becomes a user message) |
| `recordIdentity` | `requests` also holds how each request names its sender |

### `tools`

`name`, `effect`, `schema` (JSON Schema of the arguments), and optionally `collect`.

`effect` is `reads`, `repeatable`, `repeatable_with_key` or `not_repeatable`. Only `reads` allows a call to run beside
others. `collect` is the one argument shim that exists: when every one of its `fields` is present as text, they move
together into a new last entry of the list `into`, before the arguments are checked. The arguments then hold only
`into`; every other argument is dropped.

### `model`

`turn` counts the answers of the scenario from 1, over all of its runs. A turn has either `events` or `throw`, the
text of the error with which the call to the model fails. The events are the pieces of the answer in order:

| `t` | Fields |
| --- | --- |
| `text`, `thinking` | `v`. Neighbours of one kind are one block |
| `tool_call` | `id`, `name`, `args` |
| `provider` | `v`, a raw event of the provider that is no part of the answer |
| `stop` | `reason`: `end`, `tool_use`, `length`, `error` or `aborted`; `error` with its text for the last two. Always the last event |

A scenario with a deviation may hold answers that only the old code asks for.

### `toolResults`

| Field | Meaning |
| --- | --- |
| `text` | The text of the result |
| `isError` | Default `false` |
| `afterMs` | How long the tool runs; default 0 |
| `details`, `structured`, `usage` | Data beside the text, carried as it is |
| `terminate` | The run may end after this batch. It does when every result of the batch says so |
| `updates` | Progress: `{ "text", "afterMs" }`, counted from the start of the tool. It may come after the end |
| `throw` | The tool fails with this text instead of giving a result |
| `never` | The tool never comes back |

A call without an entry must not run.

### Positions

`at` names a point of the scenario.

| Position | When |
| --- | --- |
| `start` | Before anything has happened |
| `run:<n>:idle` | After run `n` has ended |
| `turn:<n>:prepare` | Between two turns, before turn `n` begins |
| `turn:<n>:request` | In turn `n`, after its new messages and before the request |
| `turn:<n>:event:<k>` | When the first `k` events of the answer have arrived. They are text whose length is a multiple of 4, because the recorder's model streamed four characters at a time |
| `turn:<n>:after_answer` | The answer is complete, its tools have not started |
| `turn:<n>:tools` | The tools of the batch have started and at least one of them still runs |
| `call:<id>:before` | The arguments are checked, the tool has not started |
| `call:<id>:running` | The tool has started |
| `call:<id>:after` | The tool has ended, its result is not recorded yet |
| `call:<id>:end` | The end event of the call was sent |
| `turn:<n>:finish` | Every result of the turn is in the transcript, the turn has not ended |

### `hooks`

A hook sits at `turn:<n>:prepare`, `turn:<n>:request`, `turn:<n>:finish`, `call:<id>:before` or `call:<id>:after`. The
loop waits for it. It does what its fields say, or nothing:

| Field | Where | Meaning |
| --- | --- | --- |
| `delayMs` | everywhere | It takes this long |
| `throw` | everywhere | It fails with this text |
| `never` | everywhere | The loop must not come here |
| `messages` | `prepare` | Messages to add before the next request |
| `context`, `model`, `thinking` | `request` | Replace the messages, the model or the thinking level from this request on |
| `decision` | `finish` | `end`: end the run now. `continue`: ask the model once more, unless the next request comes anyway |
| `args` | `before` | Arguments to overwrite. They are not checked again |
| `block` | `before` | Do not run the call. `reason` is the text of its result; `terminate` as in `toolResults` |
| `patch` | `after` | Replace `text`, `structured`, `details`, `usage`, `isError` or `terminate` of the result. New text without new `structured` drops the old one |

### `listeners`

An observer waits for the event type `on`, and optionally only for one `message` or one `call`. It then takes
`delayMs`, or fails with the text `fail`.

### `inputs`

An input has a position and one action. Inputs of one position are applied in the order of the list; at `start` and
`run:<n>:idle`, a run that an input starts ends before the next one is applied.

| Action | Meaning |
| --- | --- |
| `prompt` | Start a run with a user message (text) or with a list of messages |
| `continue` | Start a run from what is there |
| `steer` | A message for the running work: it goes into the next request |
| `followUp` | A message for afterwards: it waits until the run would end |
| `cancel` | Stop the run |
| `reset` | Drop the transcript and the queues, keep the system prompt and the tools |
| `set` | Replace `tools`, `transcript`, `model`, `thinking`, `session` or `identity` |

## Messages

| Role | Fields besides `id` and `role` |
| --- | --- |
| `system` | `text`; optionally `sections` (named parts of the prompt), `toolsAdded`, `toolsRemoved` |
| `user` | `text` |
| `assistant` | `blocks` (`text`, `thinking` and `tool_call` as in `model`), `stop`; `error` when it failed |
| `toolResult` | `call`, `tool`, `text`, `isError`; optionally `details`, `usage`, and `ms`, how long the tool ran. A call that did not run, or never came back, has no `ms` |
| any other | `text`. The loop carries it and does not know it |

Ids: a message that is written out in a scenario has its own. The texts of the inputs are `u1`, `u2` … in the order of
the list. The loop's messages are `a<turn>` for an answer, `r:<call id>` for a tool result, `s<n>` for a system message
that it adds, and `f<n>` for the message that closes a failed run.

## `expect`

| Field | Meaning |
| --- | --- |
| `events` | Every event in order |
| `transcript` | Every message at the end |
| `requestCount` | How many requests went to the model. A call that begins after a cancel sends none |
| `requests` | For each request: its turn, the ids of its messages, the names of its tools, and the model, thinking level, session and identity when they are set |
| `executions` | The calls that ran, in the order of their start, with the arguments the tool got |
| `queued` | The messages that still wait: `steer`, `followUp`, and `next`, those the next request would take |
| `errors` | The inputs that were refused, by their number in the list: `busy`, `nothing_to_continue`, or `answer_is_last` |

`requestCount`, `events` and `transcript` are always there. The others are left out when they are empty. In `legacy`
two more fields can appear: `stalled`, the run never ended, and `unhandled`, errors that nobody caught.

| Event | Fields |
| --- | --- |
| `agent_start` | |
| `turn_start` | `turn` |
| `message_start`, `message_end` | `message` |
| `message_update` | `message`, `block`, `kind`, and `text` or `call`. One for each block, with all of its text: how an answer is cut into pieces is not behaviour |
| `tool_execution_start` | `call`, `tool`, `args` as the model sent them |
| `tool_execution_update` | `call`, `text` |
| `tool_execution_end` | `call`, `isError`; `structured` and `terminate` when they are set |
| `turn_end` | `turn`, `message`, `toolResults` (call ids) |
| `agent_end` | `messages`: the messages of this run |
| `provider_event` | `data` |

Three more entries are not events of the loop. They make an order visible that no event shows: `step` (a hook of the
scenario ran, `at` its position), `listener_settled` (a slow observer has ended, `on` its event), and `run_idle` (run
`run` has ended and a new one may start).

Order is behaviour only where the loop decides it. A scenario in which calls run side by side gives them different
times, so that no order rests on how a language schedules equal ones.

## Adding a scenario

The old loop can no longer be asked, so a new scenario is written by hand:

1. Write the file with the next free number. `source` is `scenario <id> :: <the rule in a few words>`, and `note` says that
   nothing was recorded.
2. Write `expect` from the rule that the scenario protects, not from what the engine happens to do.
3. The number of cases in `conformance/format_test.go` counts those of the old code. Raise it for a new one.
