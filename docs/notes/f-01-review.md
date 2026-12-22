# Review of the first draft of the Go contracts

Fingers started twice: as a TypeScript program, and as a set of Go contracts that was written in private and never
compiled. The contracts were kept and corrected before they came here. This page lists what changed and why. The draft
itself is not in the history of this repository.

## Left out

The draft also held things of the platform that uses the engine. They are not public:
[built/FX-02.md](../built/FX-02.md) lists them. What replaces them here is an interface.

## Changed

| # | Where | Change | Why |
| --- | --- | --- | --- |
| 1 | `dialect.Family.Assemble` | Returns `Content`, named sections of finished bytes, and no longer takes the call options | FP2: no hop may parse the content, so the options cannot be inside it |
| 2 | `dialect.Family.Frame` | New. Writes the request body around the sections | FP2: only the last hop knows the provider's model name and the final options |
| 3 | `dialect.Family.NewReader` | Takes the model record | FP2: how a stream ends differs between providers of one family |
| 4 | `dialect.StableParts.MarkLife`, `Block.MarkLife` | The lifetime of a cache mark is given when the mark is written | WI36: `Assemble` has no options any more, and the bytes of a mark contain its lifetime |
| 5 | `dialect.Switches` | New: provider differences as data, also part of `CallOptions` | FP2, GR76: `Frame` gets no model record. The connections of `conformance/dialect` were the test of the list |
| 5a | `dialect.Switches.EffortInMessages` | New switch | The connection `anthropic-effort` sends the thinking level of each answer as a message in the conversation, so that a new level keeps the cache (`requests/thinking-level-changes.json`). `anthropic-adaptive` sends one level for the whole request |
| 5b | `dialect.Switches.EagerToolInput` | New switch | The connections `anthropic-adaptive`, `anthropic-budget` and `anthropic-effort` send `eager_input_streaming` on each tool. `anthropic-compatible` does not take the field and gets a beta header instead (`requests/one-tool-call.json`) |
| 5c | `dialect.StepOptions.LongCache` | New option | The connections `openai`, `openrouter`, `openrouter-claude`, `qwen-enable-thinking` and `compatible` ask for the long lifetime with the body field `prompt_cache_retention` (`requests/cache-long.json`). All but `openrouter-claude` write no cache marks, so `MarkLife` of row 4 cannot carry that wish |
| 6 | `dialect` blocks | Added: images, system changes, authors, redacted reasoning, tool namespaces, arguments that are not JSON, more stop reasons, token counts for long cache writes and reasoning | FG46: a transcript of the earlier program must survive the change without loss |
| 7 | `dialect/stepwire` | New package: headers, trailers and error codes of a model step | FP2: every side compiles against one definition |
| 8 | `Veyra-Options`, `port.StepRequest.Options` | New header and field for thinking and sampling | FP2 says that options travel beside the content, and names a header only for the largest output |
| 9 | `port.StepRequest.Content` | `dialect.Content` instead of byte buffers | FP2 |
| 10 | `port.ErrTooLong`, `port.ErrRouteMoved` | New typed errors, with the codes `too_long` and `route_moved` | FG26: a too long request leads to compaction, not to a repeat. A moved connection leads to a new route |
| 11 | `port.StepSink` | One method `Timing` takes a neutral record of times and counts | A public engine reports what happened; what a host does with it is the host's matter |
| 12 | `port.ToolResult` | Parts instead of one text, opaque details, and the wish to end the run | FG46, the same reason as row 6 |
| 13 | `core.OrderNotReleased` | New name of order state 1; the number is the same | The old name described a commercial step |
| 14 | `core.ToolKey` | Added the binary form of 43 bytes and its reader | X1: calls to a tool's owner carry the binary form |
| 15 | `core.TokenCounter`, `core.LearnedCounter` | New | FG21: the size of new text is estimated, and the estimate learns from the counts that providers report |
| 16 | `journal.Unpack` | New, and the packed record is defined as lossless | FP6: a session must be readable again from its record |
| 17 | `journal.KindSession` | New entry kind 10 | A session file holds entries that no other kind can carry without loss |
| 18 | `runstate.RunRow.SignalSeq`, `SignalApplied`, `Store.AckSignals` | New | FP5: a lost wake-up may delay a stop, never lose it |
| 19 | `runstate.Store` | No methods and inputs for events; `EndInput.Turns` is new | A store that must announce a change does it itself, from the inputs it gets |
| 20 | `runstate`, `port.Manifest` | Commercial fields are gone | They mean nothing to the engine |
| 21 | `engine/compact` | New: the interface `Saver`, and `SaveNothing` | The policy for saving tokens has a licence of its own and lives under `ee/` |
| 22 | Comments and pages | Name decision codes only. Services of a platform are called by their role | The documents behind the codes are not public |

## Rules and checks

| # | Change | Why |
| --- | --- | --- |
| 23 | No package may import another repository of the owner; the exception for adapters is gone | The adapters live with the platform |
| 24 | New rules for `local/`, `ee/`, `engine/` and `server/`, and against cgo | The engine must stay usable without the command line and without the code under the other licence |
| 25 | New rule on package-level state, with a comment that allows a table | One process works for many organizations |
| 26 | The SQL rules are gone | There is no SQL here |
| 27 | `GOTOOLCHAIN` follows `go.mod` | A hosted runner brings an older Go, which would also build a staticcheck that cannot read the code |
| 28 | Benchmarks run by hand on a hosted runner | A public repository uses no own machine |

## Kept from the draft on purpose

- `Runtime.Queue` instead of channels, UUIDv7 ids from one source, and the fallback steady clock outside Linux, which is
  not valid for leases.
- `go.mod` of the root requires `dialect` at `v0.0.0` and replaces it with the folder. Another repository can import the
  root module only after `dialect/v0.1.0` is tagged and required here.
- `ShardOf` is tested against 20% of the mean, not 10%: with a thousand ids per shard, chance alone passes 10%.

## Open questions

1. `EncodePiece` gets no model record. The caller must give it only blocks that the model can take: no reasoning of
   another model, no image for a model without images. Whoever builds the prompt must do that.
2. `Frame` gets the switches of the provider and not its whole record. If a family needs more, the switches grow.
3. The lifetime of the cache marks is fixed when the prefix is built. A run whose pauses become longer keeps its first
   choice until the prefix is built again.
4. The learned token estimate begins with a guess. It needs a measurement.
