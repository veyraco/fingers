# Notes

- **Proposals** to change a contract file, to add a dependency or to add a deviation
  ([CONTRIBUTING.md](../../CONTRIBUTING.md), Contracts): one page each, `proposal-<job id>-<n>.md`, written by the
  job that wants the change and decided before the change is made.
- **Reviews and decisions** taken while building that a later reader needs.
- **Open questions** that a later job must answer.
- **Measurements**, in [bench/](bench/README.md).

| Page | Holds |
| --- | --- |
| [f-01-review.md](f-01-review.md) | What was changed in the first draft of the Go contracts, and why |
| [w2-rulings.md](w2-rulings.md) | The rulings GR600 to GR639: what each one changed in this repository, and which job did it |
| [w3-rulings.md](w3-rulings.md) | The same for the rulings GR640 to GR691 |
| [legacy-references.md](legacy-references.md) | Which references to the old TypeScript tree were replaced, and by what |

## Proposals

A proposal stays here after it is decided; its state is kept in this table.

| Page | Asks for | State |
| --- | --- | --- |
| [proposal-DLV-28-1.md](proposal-DLV-28-1.md) | A run that grows above its approved size: the park reason `quote` and the signals `SizeGrew` and `FinishSmaller` | Applied by DLV-28, to be confirmed |
| [proposal-FX-10-1.md](proposal-FX-10-1.md) | A zstd library as a requirement of the root module, in place of the small encoder in `journal/internal/zstd` | Rejected for now (GR640). It opens again when the entries of real runs have been measured, before a durable journal store |
| [proposal-FX-12-1.md](proposal-FX-12-1.md) | A point of `core.Runtime` that can fail, so that a fake can fail on the simulator's order (`core/clock.go`) | Accepted (GR641), applied by FX-45 |
| [proposal-FX-13-1.md](proposal-FX-13-1.md) | A switch for the session headers in `dialect/api.go` | Accepted for both families (GR642), applied by FX-45 |
| [proposal-FX-13-2.md](proposal-FX-13-2.md) | The entry DV-30: a signature of reasoning that arrives alone | Accepted (GR643), applied by FX-45 in a narrower form: a stored entry without its text is still refused |
| [proposal-FX-13-3.md](proposal-FX-13-3.md) | The entries DV-31 to DV-33, three differences of the family `openai_chat` | DV-31 and DV-32 accepted (GR644). DV-33 accepted with another text, for both families (GR645). Entered by FX-45 |
| [proposal-FX-14-1.md](proposal-FX-14-1.md) | The entries DV-34 to DV-37, four differences of the family `anthropic_messages` | Accepted with changes (GR646, GR647, GR648), entered by FX-45 |
| [proposal-FX-16-1.md](proposal-FX-16-1.md) | Texts for the notices "memory was late" and "sandbox was replaced" | Accepted (GR649), applied by FX-45. The engine sends the first one since FX-22, `engine/sandbox` the second since FX-28 |
| [proposal-FX-16-2.md](proposal-FX-16-2.md) | The entry DV-54: a system change never edits the start of a request | Accepted (GR650), entered by FX-45 |
| [proposal-FX-17-1.md](proposal-FX-17-1.md) | A place for the note on an earlier change, and a second text for the cap on the number of values | The note is accepted (GR651), applied by FX-46. The second text is rejected (GR652): both caps use `engine/arguments_too_large.txt` |
| [proposal-FX-17-2.md](proposal-FX-17-2.md) | The entries DV-38 and DV-39: arguments without a canonical form, and patterns that Go cannot express | Accepted (GR653), entered by FX-46, together with DV-40 on the limits of the schema check |
| [proposal-FX-17-3.md](proposal-FX-17-3.md) | The method `toolcall.Deps.Approve` | Accepted as written (GR667), applied by FX-17 |
| [proposal-FX-18-1.md](proposal-FX-18-1.md) | The entry DV-42: the diff of a very large edit | Accepted (GR654), entered by FX-45 |
| [proposal-FX-18-2.md](proposal-FX-18-2.md) | Three corrections to `docs/port/MAP.md`, `NOTICE` and `tools/PROTOCOL.md` | Accepted (GR655, GR656, GR657), applied by FX-45 |
| [proposal-FX-19-1.md](proposal-FX-19-1.md) | The deviation entry DV-46 (what a session made from a journal cannot hold), the signature of `session.FromRunRecord`, the facts that code adds to a compaction, and edits and labels of a message with a new id | Accepted with changes (GR658). DV-46 and its two texts: applied by FX-45. The signature, and the messages that an edit names: applied by FX-24. The facts: applied by FX-27 |
| [proposal-FX-20-1.md](proposal-FX-20-1.md) | What the token-saving policy misses in its contract, one text, and one bound | Five of six points accepted (GR659), applied by FX-45. The price of a pruning stays out of the contract |
| [proposal-FX-20-2.md](proposal-FX-20-2.md) | The entries DV-50 to DV-53, where the context policy differs from the old code | Accepted (GR660), entered by FX-45 |
| [proposal-FX-20-3.md](proposal-FX-20-3.md) | The public-repository check has to know `ee/LICENSE` | Accepted (GR661), applied by FX-20; the pinned SHA-256 by FX-36 |
| [proposal-FX-21-1.md](proposal-FX-21-1.md) | A method of `runstate.Store` that lists the shards a copy holds | Accepted (GR686), applied by FX-48 |
| [proposal-FX-23-1.md](proposal-FX-23-1.md) | Texts that no recorded answer has, and the repair of `conformance/texts/tools/write/success.txt` | Accepted with changes (GR679, GR680), applied by FX-47. The text for the time limit of a file tool was ruled before (GR663) and applied by FX-23 |
| [proposal-FX-23-2.md](proposal-FX-23-2.md) | The entries DV-62 to DV-65: pictures, the environment of a command, and what a search reads | Accepted (GR681, GR682), applied by FX-47 |
| [proposal-FX-23-3.md](proposal-FX-23-3.md) | `tools/PROTOCOL.md` after the host is built | Accepted (GR683), applied by FX-47 |
| [proposal-FX-23-4.md](proposal-FX-23-4.md) | The entry for `edit` on a file that is not UTF-8 | Accepted (GR684), applied by FX-47 |
| [proposal-FX-22-1.md](proposal-FX-22-1.md) | What the engine added to its contract, `engine/api.go` | Accepted. FX-25 and FX-28 built hooks against it and needed none of it changed |
| [proposal-FX-22-2.md](proposal-FX-22-2.md) | Two fields of the journal: that a call ran in the sandbox, and the usual gap between two requests | Accepted in another form: the first fact stands on the change row, not in the journal; the gap is a field. Done in FX-50 |
| [proposal-FX-22-3.md](proposal-FX-22-3.md) | `prompt.Pieces` without the decoded messages that are encoded already | Accepted, applied by FX-55 after FX-33 had measured the memory |
| [proposal-FX-22-4.md](proposal-FX-22-4.md) | `toolcall.StoredResult`, for an outside change that the engine settles late | Accepted. Done in FX-50 |
| [proposal-FX-25-1.md](proposal-FX-25-1.md) | What the contracts do not carry for the end of a run: the close entry, the order, a wait for another order, runs that were never packed, the deadline of a draft | Accepted with changes. The contracts came with FX-50, the life cycle with FX-51 |
| [proposal-FX-27-1.md](proposal-FX-27-1.md) | What a context control needs from the engine: `engine/context.go`; who gives the plan and the open points; a place for the switches and for the cost of a summary | Accepted with changes: the switches get no field in the model record. The contracts came with FX-50. Later: FX-52 |
| [proposal-FX-28-1.md](proposal-FX-28-1.md) | How the next holder of a run finds its sandbox and its saved files (`port/sandbox.go`) | Accepted with changes: one more method of the broker, `Find`, which came with FX-50. Later: FX-52, which asks it |
| [proposal-FX-28-2.md](proposal-FX-28-2.md) | What the sandbox needs from `engine/api.go`: the time a run has left, and the name of the saved files when a run stops | Accepted with changes. The life cycle takes the files along since FX-49, and the contracts came with FX-50. Later: FX-52 (recovery) |
| [proposal-FX-29-1.md](proposal-FX-29-1.md) | What the external loop adds to `engine/api.go`, `port/external.go`, the message `MirrorSession` and the texts | Accepted with changes, applied by FX-29: every start has an id and an entry in the journal |
| [proposal-FX-29-2.md](proposal-FX-29-2.md) | A form in the journal for the tool calls of a script in the sandbox | Accepted: the first way of the page, entries of their own. The contracts came with FX-50, applied by FX-54 |
| [proposal-FX-26-1.md](proposal-FX-26-1.md) | What the comments of `Recovery.Adopt`, `Lifecycle.Resume` and `Approvals.Approved` should say about a takeover | Accepted, applied by FX-26 |
| [proposal-FX-31-1.md](proposal-FX-31-1.md) | What becomes of the pictures in a session that is carried on | Accepted: answer A, a picture of more than 64 KiB becomes an object with a reference. The list in the body of `journal.KindSession` came with FX-50, `session.CarryObjects` and the exporter with FX-31c |
| [proposal-FX-31-2.md](proposal-FX-31-2.md) | The entries DV-68 to DV-72, where managed RPC differs from the old code | Accepted with changes, entered by FX-31: three more differences in DV-70, `compact` and approvals after a limit in DV-69, the bound in bytes and the place for an `abort` in DV-68, the memory of another run in DV-71, a secret in a stream in DV-72 |
| [proposal-FX-31-3.md](proposal-FX-31-3.md) | Six open points of managed RPC | Decided. Points 1 to 3 changed the code, applied by FX-31. Point 4: the values stay in v1. Points 5 and 6 later: FX-31 part 2 |
| [proposal-FX-31b-1.md](proposal-FX-31b-1.md) | The field `rpc.About.Servers`: a Host says whether it can call the tools of servers | Accepted, changed, 2026-12-25: `rpc` itself refuses `mcp_servers` when the field is not set. Applied by FX-75 |
| [proposal-FX-30-1.md](proposal-FX-30-1.md) | OpenTelemetry export and a YAML settings file, which both need a new requirement | Accepted: way A, no requirement comes here. The program of a platform exports the numbers and reads its own settings |
| [proposal-FX-30-2.md](proposal-FX-30-2.md) | What a worker hears when a batch of the mirrored session comes behind a gap | Accepted: way A, applied by FX-67 |
| [proposal-FX-35-1.md](proposal-FX-35-1.md) | The crates `tokio`, `ring`, `memchr` and `rustix` for the Rust twin of `bench/lang` | Accepted, for the twin only |
| [proposal-FX-51-1.md](proposal-FX-51-1.md) | Two comments of the contracts after the life cycle changed: `engine.Run.Flags` and `runstate.OrderRow.Failures` | Done: point 1 in FX-51, point 2 in FX-65 |
| [proposal-FX-72-1.md](proposal-FX-72-1.md) | Which attempt a payment of the job tree belongs to: the line of a run, the run that placed a sub-job, and the read of the payments of a tree | Accepted, applied by FX-72 |
| [proposal-FX-73-1.md](proposal-FX-73-1.md) | How the engine learns that a sub-job was cancelled because the run that placed it ended | Applied by FX-73: a mark on the row of the order |
| [proposal-FX-145-1.md](proposal-FX-145-1.md) | The names of three switches of a model record in `port/pool.go`: `no_max_output`, `no_cache_retention`, `tools_as_namespaces` | Ordered with the job and applied by FX-145 |
| [proposal-NEU-22-1.md](proposal-NEU-22-1.md) | The pool record of `route_moved`, the header `Veyra-Pool`, three switches and the reported cost, in the contracts of `dialect` and `port` | Ordered with the job and applied by NEU-22 |
| [proposal-NEU-23-1.md](proposal-NEU-23-1.md) | The pool of a route in the engine: additions to `port`, to `engine.ContextRun`, to `prompt.Builder` and to the journal entry of an answer | Applied by NEU-23, to be confirmed |
| [proposal-NEU-25-1.md](proposal-NEU-25-1.md) | The name constant, the registration and the summaries of the reasoning of the family `openai_responses` | Open |
| [proposal-FX-90-1.md](proposal-FX-90-1.md) | The numbers of the end of a run in `runstate.EndInput` and in the close entry | Ordered with the job and applied by FX-90 |
| [proposal-FX-92-1.md](proposal-FX-92-1.md) | The mark of a lost part in the open entry of a restart | Ordered with the job and applied by FX-92 |
| [proposal-FX-97-1.md](proposal-FX-97-1.md) | The comment of `runstate.Store.BeginRun`, and a word for a person's request to close an order | Accepted and applied by FX-98 |
| [proposal-FX-107-1.md](proposal-FX-107-1.md) | A field of the flags entry that says that a machine was replaced | Ordered with the job and applied by FX-107 |
| [proposal-FX-110-1.md](proposal-FX-110-1.md) | A context for `port.Access.StillAllowed`, so that a host may wait inside it | Ordered with the job and applied by FX-110 |
| [proposal-FX-211-1.md](proposal-FX-211-1.md) | Three answers of `port.Access.StillAllowed`, so that a host can say that it cannot tell | Ordered with the job and applied by FX-211 |
| [proposal-FX-214-1.md](proposal-FX-214-1.md) | A yes carries its end (`port.Yes`), and a host gives it again after a service was away | Ordered with the job and applied by FX-214 |
| [proposal-FX-108-1.md](proposal-FX-108-1.md) | A list of runs carries no job handle | Ordered with the job and applied by FX-108 |
| [proposal-FX-164-1.md](proposal-FX-164-1.md) | The switches `no_max_output`, `no_cache_retention` and `tools_as_namespaces` in the model record of `port/pool.go` | Applied by FX-164, to be confirmed |
| [proposal-FX-171-1.md](proposal-FX-171-1.md) | A deviation: no tool call runs after a limit of the run | Open |
| [proposal-FX-178-1.md](proposal-FX-178-1.md) | A setting of the host for the limit on silence of a model step (`engine.Config.ModelIdle`) | Applied by FX-178, to be confirmed |
| [proposal-FX-180-1.md](proposal-FX-180-1.md) | A field of the journal's withdrawn entry that says that the step ended in silence | Applied by FX-180, to be confirmed |
| [proposal-FX-188-1.md](proposal-FX-188-1.md) | A field of the order row that says that the size of the order is 0 (`runstate.OrderRow.SizeZero`) | Applied by FX-188, to be confirmed |
| [proposal-FX-191-1.md](proposal-FX-191-1.md) | `port.ErrNoCapacity` for a broker without room, and `port.ToolPlan.MaxTime` | Ordered with the job and applied by FX-191 |
| [proposal-FX-198-1.md](proposal-FX-198-1.md) | Who asked for a call, in `port.ToolPlan` and in the journal entry of the calls of a script | Ordered with the job and applied by FX-198 |
