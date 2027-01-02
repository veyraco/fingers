# The model step

**Status: the families, the direct step and the engine that asks for a step exist, the HTTP client of the step wire does
not.** `dialect/openaichat` and `dialect/anthropic` build requests and read answers, `prompt` calls them, and
`dialect/stepwire` and `port.ModelStepper` are the contract of a step. `stepclient` turns what comes back over the wire
into the values of `port`. `local.NewModelStepper` sends a step directly to the provider, for the command line and for
trials.
Decisions: FG7, FG17 to FG19, FG21, FG26, FG31, FG46, FG60, K7, NR13, RC29, RC74, GR76, FP2, GR605, GR607, GR614,
GR621, GR642, GR645, GR650, GR662.

A model step is one call of `port.ModelStepper`. Between the engine and the provider there may be several hops. Only
the last one holds the key of the provider and makes the count of record.

## What the other side must do

1. **Leave the content alone.** The engine sends the content as finished bytes in the named sections of the family:
   `tools`, `system` where the family has one, `messages`. No hop parses, encodes again or reorders a section.
2. **Frame it once.** Call options (the provider's model name, the largest output, thinking, sampling) are not in the
   content. They travel beside it, and the last hop that owns them writes the request body around the sections with
   `dialect.Family.Frame`, which only concatenates. That hop may put one fragment of its own before the first system
   text. It may lower the largest output, and it may refuse the call. It calls `dialect.CheckOptions` first and sends
   nothing that the function refuses.
3. **Keep a run on its way.** The engine chooses the first hop by the run id; the last one is chosen by the root order
   id. That keeps the provider's cache warm.
4. **Give the stream back unchanged**, then the usage: new input, cached input, cache write and output tokens, a mark
   when they are an estimate, and the state of the limits.
5. **Fail with a type.** Every error says whether a byte of the answer had been delivered.
6. **Never repeat a step.** The engine alone does, also when the answer had begun: it withdraws what came first.
7. **Stop when the stream is closed**, or when the context of the step ends. Either cancels the call at the provider;
   the call is still counted.
8. **Do not be silent for long.** A step whose stream brings no byte for 120 s is ended by the engine and counts as
   broken. A hop that makes a request wait longer passes on the signs of life of the provider, or sends its own.

`dialect/stepwire` is the form of all this over HTTP/2: `POST /model/v1/step`, its headers, the usage trailer and the
error codes. Every side compiles against it, so there is one definition of each.

| Header or trailer | Content |
| --- | --- |
| `Veyra-Job-Handle` | Proof of the run's rights, opaque to the engine |
| `Veyra-Run`, `Veyra-Root-Order` | The ids that keep a run on its way |
| `Veyra-Call`, `Veyra-Try` | Together the id of the record of this call |
| `Veyra-Connection`, `Veyra-Model`, `Veyra-Family` | Which connection, which model alias, which request family |
| `Veyra-Class` | Always `run` for a run |
| `Veyra-Max-Output`, `Veyra-Options` | The call options |
| `Veyra-Output-Schema` | The form of the answer. Only there when the step asks for one |
| `Veyra-Sections` | Names and byte lengths of the sections: `tools=120,messages=4096` |
| `Veyra-Pool` | The pool for which the body was built. A claim from the sandbox side that the last hop checks. Only there when the caller knows a pool |
| `Veyra-Usage` (trailer) | Token counts, limits and, where the hop knows them, the AI credits of the step, as JSON |
| `Veyra-Error` (header, or trailer after the first byte) | The error, as JSON |

### `Veyra-Options`

`Veyra-Options` (`stepwire.HeaderOptions`) carries every call option except the largest output and the output schema:
thinking, sampling, the stop sequences, the cache key and the other fields of `dialect.StepOptions`, as one JSON
object in ASCII. Together with `Veyra-Output-Schema` it is the value of `port.StepRequest.Options`. One typed header
keeps every hop on one codec, and no hop has to read the content to find an option. It is parsed once per step, at the
last hop. Two bounds hold when the header is written:

1. **Size.** The encoded value has a largest size ([limits-and-clock.md](limits-and-clock.md)). A larger one is not
   sent: writing the headers fails with `ErrBadStep`.
2. **Valid text.** An option string that is not valid UTF-8 fails with `ErrBadStep` too. It is never sent with a
   replacement character in place of the bad bytes: a changed cache key would split a cache without a sign.

For the first bound a character that is escaped counts as its escape. The limit of the stop sequences (`stop`) counts bytes
of UTF-8. With every character escaped the largest ones take 1,557 bytes. A test holds them against the bound beside
all other options, with a tool name of 128 characters and a cache key of 64 that are escaped too.

### `Veyra-Output-Schema`

`Veyra-Output-Schema` (`stepwire.HeaderOutputSchema`) carries `StepOptions.OutputSchema`: the JSON in UTF-8 without the
spaces between its parts, in base64 for URLs without padding.

- **Both ends count the same bytes.** Base64 needs no escapes, so a schema that the writer accepts is not too large for a
  last hop of the same release, whatever characters it holds. The direct step counts in the same way.
- **No header means free text.** A header that is there but empty, there twice, not readable, no JSON object or above the
  limit ([limits-and-clock.md](limits-and-clock.md)) is refused with `ErrBadStep`. So is writing such a schema.

### The end and the form of an answer

| Option | `openai_chat` | `anthropic_messages` | `gemini_generate` | Refused when |
| --- | --- | --- | --- | --- |
| `StepOptions.Stop` | `stop` | `stop_sequences` | `stopSequences` | `Switches.NoStop` is set |
| `StepOptions.OutputSchema` | `response_format` with `json_schema` and `strict` | `output_config.format`, beside the level of thinking | `responseJsonSchema` with `responseMimeType` | `Switches.OutputSchema` is not set |

- **Neither is ever dropped without a sign.** `dialect.CheckOptions` refuses it with the `ErrRequest` of the family, and a
  hop answers that with `bad_request`. `Frame` cannot refuse, so it writes the option in any case. That alone is not
  enough: some providers pass over a field that they do not know.
- **A record without `Switches.OutputSchema` refuses a schema.** So a model gets schemas only when its record says so.
- **Schemas go out as they are.** Which part of JSON Schema a provider takes is its own rule; it refuses the rest.
- **Who gets the answer checks it.** It is whole only after `StopEnd`. A stop sequence gives `StopEnd` too, and it can end
  the JSON inside a string.
- **A schema stays the same within a conversation.** Another one empties the provider's cache.

### `Veyra-Error`

`Error.MayRepeat` says whether the same request may be sent again after a wait. It is true only for the three codes below,
and only when no byte of the answer had arrived. The code decides, never the HTTP status.

| Code | Meaning | The same request again? |
| --- | --- | --- |
| `busy` | No room now | Yes, not before `RetryAfter` |
| `provider_down` | The provider did not answer or broke the stream | Yes |
| `lease_unavailable` | The limits could not be asked | Yes |
| `cut` | A limit stopped the answer after it had begun, such as the provider's time for one request | No, it would be cut again. The answer ended like one with `StopTimeLimit`: its text stays, a tool call that is not whole is dropped |
| `too_long` | The conversation does not fit the model | No. Compact it and ask once more |
| `route_moved` | The run may no longer use this route | No. With a pool record: the same model, built again for that pool. Without: the next model of the list |
| `limit_reached` | A limit of money, tokens or credits that covers the run | No |
| `cap_reached` | The account at the provider has used up what it may use | No |
| `auth_failed` | The provider does not take the credential of the connection | No |
| `renewed` | The credential of the connection was renewed, and the request was not answered with it | Once more, at once. A second time for the same step counts as `auth_failed`. `MayRepeat` is false |
| `handle_rejected` | A hop refused the job handle | No |
| `unknown_model` | The provider has no model of that name | No |
| `connection_removed`, `provider_off` | The connection is gone, or the provider is switched off | No |
| `bad_request` | The request itself was refused | No |
| any other | From a newer release | No. Such a step failed for good |

With `cap_reached`, and with no other code, `Veyra-Error` can carry two fields more:

| Field | What it is |
| --- | --- |
| `plan` | The account is a plan: it may be used again after a while |
| `resets_at_ms` | When the provider resets what was used up, in milliseconds since 1970 UTC. A hop never invents it: without a time from the provider it is left out |

### The pool of a route

A route can move from one pool of providers to another while a run is going. The hop that notices it answers
`route_moved`, and `Veyra-Error` can then carry the **pool record** (`stepwire.PoolRecord`):

| Field | What it is |
| --- | --- |
| `pool` | The id of the pool: the next `Veyra-Pool` |
| `family` | The request family to build for |
| `switches` | Every field of `dialect.Switches`, in snake case; one that is not set is left out |
| `window`, `max_output` | The context window and the largest answer, in tokens |
| `images_in` | Whether the model takes images |

- **It names no provider, address, model name or price.** A test holds the list of the fields.
- **The whole value stays within `stepwire.MaxPoolErrorBytes`** ([limits-and-clock.md](limits-and-clock.md)). The
  detail, which is for logs, gives way first. A record that still does not fit, or that has no pool, no family, no window
  or no largest answer (missing or 0), is left out by the writer and by the reader, and the code alone travels: the next
  model of the list.
- **Only `route_moved` carries it.**
- **`stepclient` hands it to the engine** as `port.ErrRouteMoved.Pool`.

What the engine does with it (`engine/moved.go`):

- **The pair of the manifest never changes for a move.** The request is built again for the record, from the journal,
  and asked at once. Reasoning of another family is not sent.
- **A pool never raises a limit of the catalogue and never adds an ability.** For another family than the catalogue
  names, cache marks, deferred definitions and the lead fragment are off, because the record says nothing about them.
- **The third move that one step meets counts as a busy provider**, with its wait and its end. A summary of a
  compaction counts its own moves the same way.
- **A record the engine cannot build for is as good as none:** no pool id, no code for the family, no window or no
  largest answer. Then the next model of the list answers.
- **The pool is named in three places.** `port.StepRequest.Pool`, which the hop sends as `Veyra-Pool`; the journal, in
  every answer; and the manifest, which may carry the records that the admission knew (`port.Manifest.Pools`), so that
  the first step is built right.
- **A copy remembers the last 100 records**, by organization and pool. A run that is taken up goes on in the pool of its
  last answer when the copy has that record. Else it starts as the manifest says and may cost one more round trip.

### From the wire to the engine

`stepclient.Error` gives the error of `port` for a code, and `stepclient.Usage` the count for a trailer. Every client of the
step wire uses them, so a code means the same to the engine whoever carries the bytes.

| Code | Error of `port` | What the engine does |
| --- | --- | --- |
| `cut` | `ErrCut` | Does not ask again. What arrived is an answer that ended with `StopTimeLimit`: its text stays, no call of it runs, and the job is not done with it. Without an answer the attempt ends |
| `cap_reached` | `ErrCapReached` | Parks the run at once with `ParkModelConnection`, and the note names the account. The next model of the manifest is not asked. For a used-up plan, or an account with a reset time, the park of a job has a due time |
| `auth_failed` | `ErrAuthFailed` | Parks the run at once, as above, without a due time; the note names the credential |
| `unknown_model` | `ErrUnknownModel` | The same; the note names the model |
| `renewed` | `ErrRenewed` | Asks once more at once. A second time for the same step it is a refused credential |
| `connection_removed` | `ErrConnectionRemoved` | Goes on with the next model of the manifest at once, as after `provider_off`. After the last one the run parks |
| any other, or a limit that the release does not know | `ErrBadRequest` | Does not ask again; the attempt ends |

- **`stepclient` hands `plan` and `resets_at_ms` on in `ErrCapReached`**, so that a used-up plan that comes through it
  parks with a due time.
- **An unknown code must become an error that is not repeated.** The engine asks again after every error that says nothing
  else.
- **Work and cost do not move to another connection because a person has to look after this one.** So the run parks after
  `cap_reached`, `auth_failed` and `unknown_model`, also when its manifest names another model.
- **Who ends such a park.** A park without a due time is ended by a person only, so whatever gives parked runs their place
  again by itself leaves such a run alone. A park with a due time (a used-up plan, or an account with a reset time) is looked at
  again at that time, and a person may wake it before. `ParkProviderDown` stays the reason of an outage; it has a due time when
  a busy provider named one ([limits-and-clock.md](limits-and-clock.md)).
- **A question for a summary** that gets one of these three asks no next model either. The hook hands the error to the engine
  (`met` of `OnModelError`), and the run parks with the note of that error. A cheaper model that only writes summaries is the
  exception: the run's own model takes its place ([compaction.md](compaction.md)).
- **The other codes** have the error of their own name; [turn.md](turn.md) says what follows from each.
- **When such an error comes inside an answer that has begun**, and it is not `cut`, the answer is withdrawn and the step
  is asked again, as for an error before the answer ([turn.md](turn.md)). After `cap_reached`, `auth_failed` and
  `unknown_model` the run parks.
- **A stream that ends with `ErrCut` has a count**, as one that ends with `io.EOF` has (`port.StepStream.Usage`). The client
  reads both trailers.
- **AI credits** (`port.Usage.AICredits`) are not known unless `Known` is set. The journal keeps the difference between "not
  known" and zero (`Usage.ai_credits_milli`). They are for reports; what stops a run is `port.LimitSnapshot`.

### Releases side by side

The hops of a step may have different releases of `dialect`. The files `dialect/stepwire/testdata/v*.json` hold the wire of
each release and never change. What a release does with something newer:

| New on the wire | A reader of `dialect/v0.2.0` | What follows |
| --- | --- | --- |
| The AI credits in the trailer | Passes over them | Nothing: a trailer without them means "not known" |
| The option `stop` and the header `Veyra-Output-Schema` | Passes over them, and the model answers without them | **The last hop gets a new release first**, the programs that set the options after it |
| The header `Veyra-Pool` (from `dialect/v0.5.0`) | Passes over it, as every older reader does | The hop serves it like a step without a pool |
| The pool record in `Veyra-Error` | Passes over it, as every older reader does | It goes on with the next model of the list |
| The switches `ModelInPath`, `VersionInBody`, `CostInUsage` | Does not know them | **The hop that frames the request gets a new release before a connection sets one** |
| The codes `cut`, `cap_reached`, `auth_failed`, `unknown_model` | Returns the code as it is; its contract calls the step failed for good | The step is not repeated. The text of a `cut` answer is lost until the reader is new |
| The code `renewed` (from `dialect/v0.10.0`) | Returns the code as it is, as every older reader does; an older engine takes it for a final failure | **The engine gets the new release first**, and a hop sends the code after that |
| `plan` and `resets_at_ms` beside `cap_reached` (from `dialect/v0.10.0`) | Passes over them, as every older reader does | The run parks without a due time |

## Request families

A family is one wire format of model providers: `openai_chat`, `openai_responses`, `anthropic_messages` or
`gemini_generate`. The module `dialect` has no requirement, so any program can import it alone. A family is a set of pure
functions: the same input gives the same bytes on every machine and in every release, because one changed byte empties
the provider's cache.

- `EncodePrefix` turns the stable parts into fixed bytes, once per manifest.
- `EncodePiece` turns one neutral block into one finished piece of JSON.
- `Assemble` puts prefix and pieces in line. It copies nothing and writes no option.
- `Frame` writes the request body around the sections.
- `CheckOptions` refuses options that the model lacks (`dialect.OptionChecker`).
- `NewReader` gives the reader of the answer. The readers of all families also say [who served it](#who-served-an-answer).

`openai_responses` always says that the provider stores nothing and sends the whole conversation, the sealed reasoning
included. Its system text is the first message of the input, never `instructions`, so that the provider's cache reaches
it. It has no stop sequences, so `CheckOptions` refuses them.

Differences between providers of one family are data (`dialect.Switches`), never a branch on a name. A family gets
no hint about the role of a block: what a block is stands in `Block.Kind` and `Block.Author`. The lifetime of a cache
mark is fixed when the prefix is built and changes only when the prefix is built again.

### A host that names the model in the address, and the cost in the answer

| Switch | Family that reads it | What it does |
| --- | --- | --- |
| `ModelInPath` | `anthropic_messages` | `Frame` leaves `model` out of the body. The hop that sends the request puts the name into the path, after it has checked and escaped it |
| `VersionInBody` | `anthropic_messages` | The text is the body field `anthropic_version`. The headers of the family stay as they are |
| `CostInUsage` | `openai_chat` | The reader takes `usage.cost`, in US dollars, as `dialect.Usage.CostUSDMicro` with `CostReported` |

The cost is rounded up to whole millionths of a dollar. What is no number, is negative or is above 1,000,000 dollars
counts as not reported. A later count without a cost keeps the one that was reported. The trailer `Veyra-Usage` does
not carry it: the hop that reads the stream makes the record.

### The session of a request as a header

Some providers keep the requests of one run on one machine when a header names the session. `Switches.SessionHeaders`
says in which form a connection wants it. It is the name of a form, not of a provider, and `EncodePrefix` refuses one it
does not know.

| Form | `openai_chat` (`AffinityHeaders`) | `anthropic_messages` (`Headers`, when `Switches.CacheKey` is on and there is a key) |
| --- | --- | --- |
| empty | No header | `x-session-affinity` |
| `openai` | `session_id`, `x-client-request-id`, `x-session-affinity` | `x-session-affinity` |
| `openai-nosession` | `x-client-request-id`, `x-session-affinity` | `x-session-affinity` |
| `openrouter` | `x-session-id` | `x-session-id` |

The hop that sends the request calls these functions.

### What the families share

Five functions of `dialect` do for both families what must not differ between them:

| Function | What it does |
| --- | --- |
| `Fit` | Makes the blocks fit the model (below) |
| `StripLoneSurrogates` | Leaves out the half of a surrogate pair that has no other half, which no provider accepts |
| `Classify` | Says what the text of a provider's error means for the next step: too long, try again, or final |
| `CheckAnswer` | Refuses stop sequences and an output schema that the model lacks or that pass a limit |
| `LimitOutput` | Lowers the largest output to what the context window leaves beside the input. The last hop, which knows the size of the input, calls it; nothing raises the number again (DV-36) |

Every string that a family writes goes through `dialect.AppendJSONString`, which writes it as the recorded request
bodies have it. Both families read a stream with the splitter `dialect/sse`, which cuts server-sent events and reads
nothing inside them.

### When the system text or the tools change

A request only grows at its end (FG18), so a change in the middle of a conversation is appended and the prefix stays. A
provider that takes no system messages in a conversation (`Switches.SystemInMessages`) gets a changed section as a notice
(DV-54). A change of **tools** has no text. So whoever drives the loop has one duty: after a change of tools on a
connection that lacks `SystemInMessages` or `ToolsInMessages`, it builds a new prefix with the tools that `prompt.Replay`
gives. Until it does, the provider sees the tools from before the change.

## Making blocks fit the model: `dialect.Fit`

`EncodePiece` gets no model record: a piece is encoded once and stays valid. What depends on the model is done
before, by one function for both families:

```go
func Fit(blocks []Block, m ModelRecord, t FitTexts) []Block
```

`Fit` returns the blocks as the model of `m` may receive them. It has four rules:

1. Reasoning that another model wrote is dropped.
2. An image for a model without image input becomes its placeholder text, one per run of images
   (`FitTexts.ImageOmittedUser`, `FitTexts.ImageOmittedTool`).
3. A tool call without a result gets the result `FitTexts.NoResult`, as an error.
4. A system change that falls between a call and its results moves behind the results.

Invariants, each one a test:

- `Fit` never changes its input.
- When no rule applies, it returns the input slice itself, with no copy.
- It has no rule for a failed answer, and needs none: a failed or broken answer never becomes a block. The engine
  throws it away, and the session projection leaves a failed turn out when it reads an old session.

The caller fills `FitTexts` from the text files; `dialect` reads its own copies in `dialect/texts`. The caller is the
prompt builder, when it builds pieces or builds them again. When the model of a run changes, the pieces are built
again from the journal through `Fit`; the prefix is built again then anyway. Making the ids of tool calls valid for a
provider is not a rule of `Fit`: it stays inside each family's `EncodePiece`.

## Why an answer ended

The reader says it: end of turn, tool calls, largest output, the provider's time limit, refused, and so on
(`dialect.StopReason`). An answer cut by a limit is complete as text. A tool call it did not finish is dropped: the
reader reports no end of such a call, and no part of it reaches a tool. The complete calls of that answer are not run
either, and the model is told once to go on in smaller steps; the same request is not sent again. An answer that broke
is thrown away. The deviation entries DV-17 and DV-18 say how this differs from the code Fingers is ported from.

A stop reason of the provider is a stop, not an error (DV-33). An answer that a filter ended, or that the provider
refused, ends with `StopRefused`; one that filled the context window with `StopWindow`; one whose reason nobody knows with
`StopOther`. All of them are complete. Only the reasons `error` and `network_error` of `openai_chat` are errors. Two
duties follow for whoever drives the loop:

- **Look at the reason before running a call.** Tool calls run only after `StopToolCalls` or `StopEnd`. In
  `anthropic_messages` a call may have ended before a refusal arrives; it does not run.
- **`StopWindow` is handled like `FaultTooLong`:** compact the conversation and ask once more.

## Who served an answer

The reader also says which model served the answer and in which service tier, as far as the stream says it. The readers of
both families are `dialect.ServedReader`s. `dialect.ServedBy` asks any reader, and gets the zero value from one that
cannot say. `StreamReader` did not change, so a reader of another module stays one.

| Field of `dialect.Served` | `openai_chat` | `anthropic_messages` |
| --- | --- | --- |
| `Model` | `model` of the chunks | `message.model` of `message_start`; `to.model` of a `fallback` block, with which another model takes over |
| `Tier` | `service_tier` of the chunks | `usage.service_tier`, which the provider sends in `message_start` |

- **It is what the provider says, not what was asked.** `CallOptions.Model` is the name that was asked for. The answer may
  name a dated version of it, or another model after a takeover.
- **It is there early.** What a chunk says is known when its events come out, so it is there for an answer that broke off
  too. A later statement replaces an earlier one.
- **The words of a tier** are read as `TierStandard` (`standard`, `default`), `TierBatch` (`batch`), `TierPriority`
  (`priority`, `fast`), `TierFlex` (`flex`) and `TierOther` (any other word). `auto` names no tier. Zero means that none was
  named.
- **A name is kept whole or not at all.** One that is longer than its limit ([limits-and-clock.md](limits-and-clock.md)),
  not UTF-8 or with a character that does not print is refused: `Model` is empty, never the name before, and
  `ModelRefused` is true, so that a program can count it. A later name that is acceptable clears the mark. A program that
  stores names checks them by its own rules too.
- **A takeover drops the name before.** A `fallback` block without a usable `to.model` leaves `Model` empty, because
  another model has taken over. Anywhere else a `model` that is absent, null, empty or no string changes nothing.
- **The wire of a step does not change.** The stream comes back unchanged, so every side that reads it with a family hears
  the same.
