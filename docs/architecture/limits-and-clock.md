# Limits and clocks

**This is the one page that states numbers.** Other pages and comments link here. **Status:** the numbers of the packages
that exist hold today: the loop of a run, its life cycle, the takeover of runs, the engine's side of the sandbox,
managed RPC, the journal, the run store in memory, the leases and claims of `shard`, the request families,
the prompt, tool calls and the check of their arguments, the tools and their host, and compaction and token saving. The
limits of a run hold as defaults of `engine.Config`. The limit on the tool calls of a script in a sandbox holds since
[FX-54](../built/FX-54.md).
A value marked "guess" waits for a measurement ([notes/bench](../notes/bench/README.md)).

## Limits

All are configuration with these defaults.

| Limit | Default | Source |
| --- | --- | --- |
| Run shards of an installation | 1,024, fixed when it is created | FG29, guess |
| Lease: length, renewal, own stop | 10 s, 3 s, 7 s | FG29 |
| Takeovers of a run without getting further, after which it parks | 5, `runstate.MaxTries` | FG30, guess |
| Takeovers from which a run is taken up alone | 2, `runstate.AloneFrom` | FG30, guess |
| Takeovers a run is set to by the answer "go on" | 2, `runstate.GoOnTries` | FG30, guess |
| Longest a run that is taken up alone keeps the next one waiting | 5 min, `aloneFor` in `engine/recovery`; a call of the model is repeated for as long | FG30, guess |
| Runs of one engine copy: planned, most | 5,000, 8,000 | FG48, guess |
| Memory of a copy: limit, no new shards above | 12 GiB, 70% | FG48 |
| Reading calls of a run at the same time | 10 | RC19, guess |
| Turns of a run | 200 | FG45, guess |
| Same call, same arguments, same result | Warning at the 3rd, stop at the 5th | FG47, guess |
| Returns to the model after a failed proof check | 2; the points that a host's procedure gives back count too | FG12, guess |
| Moves of a host's procedure in a run | 8, `port.MaxMoves` | FG21, guess |
| Calls of one move | 10, `port.MaxMoveCalls` | FG21, guess |
| Answer to one message of a person: turns, held time, size of a tool result | 12 (the last without tools), 90 s, 8 KiB; `engine/answer.go` | FG45, guess |
| Tool calls that the code of one command in a sandbox makes | 200 | TL18 |
| Wait for the memory core | 300 ms | FG25 |
| Opening of a run, in bytes: earlier messages; all other parts | 96 KiB and 512 parts; 160 KiB and 64 parts; `prompt/opening.go` | FG25 |
| Length of a live frame | 50 ms | FG24, guess |
| Repeats of a model call | Growing random waits up to 5 minutes, also after an answer had begun, which is then withdrawn | RC74, FG31, guess |
| Longest silence of a model step | 120 s without a byte of the provider, from the sending of the request; the step is then broken and repeated. `Config.ModelIdle` | FG31, guess |
| Silent answers in a row of one step before the run leaves the model | 3 | `silentTries` |
| Repeats after a renewed credential | 1 for a step and a connection, at once, only before the first byte of an answer | RC74 |
| A run that waits for a used-up plan looks again | At the reset time, never sooner than 1 min and never later than 8 days; after 1 h without a time that is ahead. Constants `planLeast`, `planMost` and `planProbe` in `engine/step.go` | RC74, guess |
| A run parked as `ParkProviderDown`, because no model of a step answers or because its summary failed in passing, is due | For a park because no model of a step answers, at the earliest time that a busy model named for the step; for a park because the summary failed, at the earliest time that a provider named for the summary; the two are not joined. Never sooner than 1 min and never later than 8 days; without such a time the park has no due time. For a step, only the last answer of a model in the turn counts. Constants `planLeast` and `planMost` in `engine/step.go` | RC74, guess |
| Compaction | The threshold of the model record; without one, 75% of the window. Never above the window minus a reserve; the reserve is the smaller of 16,384 tokens and a quarter of the window | FG26, GR617 |
| Newest transcript that a compaction keeps word for word | 20,000 tokens, or 40% of the threshold when that is less | DV-08, GR659 |
| Token estimate before a provider reported usage | 4.0 bytes per token | GR608, guess |
| Token estimate of an image before usage is reported | 1,400 tokens | GR608 |
| Learned token factors of an organization | One counter per organization on an engine copy, dropped 10 minutes after its last run there ended | GR608 |
| Arguments of one tool call | At most 524,288 bytes and at most 65,536 JSON values | GR612 |
| Time limit of a `bash` call in a server run | 600,000 ms | GR618, guess |
| Time limit of a `bash` call from the command line | 2,147,483,647 ms, which is no limit in practice | GR618 |
| Time limit of a call of the six file tools | 120,000 ms | GR618 |
| Largest image `read` returns (`limits.maxImageBytes`) | 3,750,000 bytes, which is 5,000,000 characters of base64 | GR620, guess |
| Earlier changes that a park and the text about a declined payment name | The 20 newest, `runstate.MaxEarlier` | FG58 |
| Tries of a job handle that does not open, after which the run parks; none when it is lost | 60 s, `engine.Config.HandleFor` | FG29, estimate |
| Steps in the line of a run | 3, `core.MaxRunLine`: the run, and the runs that placed its order and the order above | FG49, RC77 |
| Text of a target that the text about a declined payment repeats | 200 bytes, `longestTarget` in `toolcall/earlier.go` | FG58, guess |
| Notice to the model that a limit is near | At 80% | FG45, guess |
| Limits that cannot be asked | Running work goes on for at most 15 minutes, then parks | RC113 |
| Stop of a run | Takes effect within 2 s | FG54 |
| Planned hand-over of a copy | At most 60 s, at the end of a turn | FG29 |
| Long lifetime of the two stable cache marks | When the gap between requests is 5 to 60 minutes | WI36 |
| Deferred tool definitions, when the model record names no cap | 40 tools and 120,000 bytes; name, description and schema count | RC91 |
| Prefixes that `prompt.Builder` keeps for later runs | `maxBytes` of `prompt.New`; a prefix that may get the long lifetime counts with twice its size | FX-16 |

An order brings two limits of its own: the held time of all its attempts together, and the longest one run may take.

## Scripts of an agent

The limits of one call of `script__run` ([script.md](script.md)); they are constants of `engine/script`.

| Limit | Value |
| --- | --- |
| Questions of one script, over all its runs | 200 |
| A step's answers after which the script gives its place back | 10 s |
| Restarts in a row without progress | 10 |
| Code, and input | 64 KiB each |
| One answer, and all answers together | 256 KiB, 4 MiB |
| Printed text that leaves the runner | 64 KiB |
| Error text of the runner | 2 KiB |
| What the model sees, printed text and error together | 16 KiB |
| CPU time and memory (kept by the runner) | 1 s, 64 MiB |
| Wall time, over all runs of one script, without waits for a yes | 5 minutes |

## Constants

| Constant | Value | Why it is fixed |
| --- | --- | --- |
| `journal.MaxEntryBytes` | 1 MiB | A larger body is cut; the engine moves the largest results of a turn into objects (GR668) |
| `core.ToolKeyMaxLen`, `core.ToolKeyBytes` | 128, 43 | Text and binary form of a tool key; owners store them |
| Depth of JSON that `core.CanonicalJSON` accepts | 512 levels | A deeper document is refused instead of using up the stack |
| `journal.KeepClosed` | 2 hours | How long a closed journal stays before the sweeper drops it |
| Plain body of an entry that is sealed or opened (`maxPlainBytes`) | At most 8 MiB | Opening a small sealed body never needs more memory |
| Picture that stays in the line of a carried session entry (`inlinePictureBytes`, `session/pictures.go`) | At most 64 KiB | A larger one becomes an object, so that its line fits into an entry |
| Buffer that the sealer keeps for the next body (`maxPooledBytes`) | At most 256 KiB | One large body does not hold its memory |
| `runstate.ContractVersion` | 1 | The version of the stored state |
| `runstate.OpenBelowRetry` | 5 s, guess | An order in the queue that got no place because an order below it is open, or has a run that has not ended, asks again after this long (FG49, FG58) |
| `runstate.PrimaryGrace` | 10 s | After the store changed its place nobody takes a shard for this long. Not shorter than a lease (FG29) |
| `stepwire.MaxDetailBytes` | 256 | The longest text in an error of a model step |
| `stepwire.MaxPoolErrorBytes` | 2,048 bytes | The longest value of `Veyra-Error` that carries a pool record; a record that does not fit is left out |
| `maxCostUSD` (`dialect/openaichat`) | 1,000,000 dollars | A larger cost of one request is taken for a fault and counts as not reported |
| Value of the header `Veyra-Options` | At most 4,096 bytes | A larger one is refused before it is sent (GR605) |
| `sse.MaxEvent` | 4 MiB (4,194,304 bytes) | The largest server-sent event the splitter holds; a larger one is an error (GR636) |
| Request line of `toolhost.v1` | At most 4 MiB (4,194,304 bytes) | The host skips a longer one (GR624) |
| Answer line of `toolhost.v1` | At most 8 MiB (8,388,608 bytes) | A client treats a longer one as a damaged stream (GR624) |
| Range of `limits.maxBytes` | 1 to 262,144 | With the next row, it makes every valid answer fit its line (GR624) |
| Range of `limits.maxImageBytes` | 1 to 4,500,000, which is 6,000,000 characters of base64 | As above (GR624) |
| Diff in the answer of `edit` | At most 262,144 bytes, cut at a line end | It is for a person to read (GR624) |
| Fault of `toolhost.v1`: text, whole line | At most 1 KiB, 4 KiB | The host cuts a longer reason (GR624) |

### Request families

| Constant | Value | Why it is fixed |
| --- | --- | --- |
| Cache marks of one request, both families | At most 4 | A provider refuses more |
| `prompt_cache_key` of `openai_chat` | At most 64 characters | The format takes no longer one |
| Id of a tool call in `openai_chat` | At most 40 characters | A longer one is shortened and ends with a hash of the whole (DV-32) |
| Id of a tool call in `anthropic_messages` | At most 64 characters | A longer one is cut, and a character that the format does not allow becomes `_` |
| `dialect.MaxStopSequences` | 4 | The format `openai_chat` takes no more |
| `dialect.MaxStopBytes` | 64 bytes of UTF-8, guess | Four of them take at most 1,557 bytes of the header `Veyra-Options`, with every character escaped |
| `dialect.MaxOutputSchemaBytes` | 16,384 bytes of UTF-8 without the spaces between the parts | In base64 it takes 21,846 bytes of the header `Veyra-Output-Schema`, which the header limits of proxies leave room for |
| `dialect.MaxServedModelBytes` | 256 bytes of UTF-8, guess | A longer text is no name of a model, and a reader would hold it as long as the answer lasts |
| Kept free in the context window by `dialect.LimitOutput` | 4,096 tokens, and 15% of the input when that is more | A provider counts the input with its own tokenizer |
| Output below which the 15% give way | 32,768 tokens | A long conversation still gets an answer |

### Tool calls and the check of their arguments

A schema comes from the owner of a tool and the arguments from a model, so neither decides how much time or memory a
check takes (DV-40). [FX-17](../built/FX-17.md) says what counts as a visit and what counts how many bytes.

| Number | Value | Why it is fixed |
| --- | --- | --- |
| Questions to the owner of a tool what became of a lost change | 3, with waits of 1 s and 2 s | After the last one the change counts as unknown |
| Text of an outside result that its change row keeps | At most 4 KiB | The owner may have forgotten the result when the next attempt asks |
| Text of one schema | At most 256 KiB | 324 times the largest schema under `conformance/`, which has 809 bytes |
| What one compiled schema keeps | At most 16 MiB | Its identifiers can take far more than its text |
| Visits of one check | At most 5,000,000 | References and lists can make the work explode |
| Schema nodes open inside each other in one check | At most 10,000 | Go ends the whole process when a stack grows too large |
| What one check keeps | At most 64 MiB | The largest arguments that are allowed use a quarter of it |
| Errors in one list | At most 1,000 | A list of thousands of values can fail thousands of times |
| Pattern of a schema | At most 8 KiB and 10,000 instructions; a larger one is not checked | A repeated group of a few KB can take more than 100 MB (DV-39) |
| Levels of nesting in arguments and schemas | At most 512 | As in `core.CanonicalJSON` |

### Compaction and token saving

| Number | Value | Source |
| --- | --- | --- |
| One tool result in the text to summarize | 2,000 UTF-16 code units | legacy |
| Factor of `policy.Calibrate` | 0.5 to 4 | The bounds of the learned counter |
| Stages of pruning | 50% and 75% of the threshold | legacy |
| Recent part that is never pruned | The smaller of 20,000 tokens and 40% of the threshold; half of it in the second stage; always the last 2 results | legacy |
| Smallest result worth a note | 200 tokens | legacy |
| Smallest batch of prunings | The larger of 1,000 tokens and 5% of the threshold; in the first stage also 2 times the tokens to cache again | legacy |
| Output cut by lines | Above 60 lines; the last 20 and the first 30 error lines stay | legacy |
| Output cut by bytes | Above 16 KiB | DV-51, guess |
| Price of a routed model | At most 80% of the run's model; for a review at least 25% | legacy |
| Output a model needs for the summary | 8,192 tokens, or what the run's own model can write if that is less | guess |
| Growth after which the context is looked at again | 5% of the threshold | guess |
| Tries of a compaction that a run cannot go on without | At most 5 minutes with each model of the run's list | RC74 |
| Output that is asked for a summary | 16,384 tokens, a quarter of the window, or what the model can write, whichever is least | GR617 |
| Longest answer to a question for a summary | 256 KiB; a longer one is no summary | guess |
| Lines of changes behind a summary | The newest 200; a target is cut to 200 characters | guess |
| Wait for the plan of a job before a summary is made without it | 10 s | FG26, guess |
| Pictures in a request of the `anthropic_messages` family before the oldest ones of tool results give way | 20, then 10 for each started ten above it | guess |

### Tools

| Number | Value | Where |
| --- | --- | --- |
| Memory of `Accumulator` | At most 4 times `maxBytes` of text after each piece | Shortened to 2 times; the buffer may be larger for a moment |
| Line of `grep` | 500 UTF-16 code units; a longer one is cut | `text::MAX_LINE_UNITS` |
| Unfinished terminal code that is held back | 256 UTF-16 code units | `split_unfinished_ansi` |
| Default number of matches of `grep`, results of `find`, entries of `ls` | 100, 1,000, 500 | `search_format` |
| Lines around a change in a diff | 4 shown, 32 compared | `edit/diff.rs` |
| Changed lines of one window up to which the diff is the shortest one | 4,000 | `edit/line_diff.rs`, DV-42 |

### The tools and their host

`tools/PROTOCOL.md` says what every host keeps. These are the sizes of `fingers-toolhost`, and of the tools that it runs;
another host may choose its own.

| Number | Value | Where |
| --- | --- | --- |
| Calls that run at once | 16 | `MAX_RUNNING`, `serve.rs` |
| Calls that wait, and their arguments | 256, 64 MiB | `MAX_WAITING`, `MAX_WAITING_BYTES`, `serve.rs` |
| Results kept by id | 256, 64 MiB together | `ledger.rs` |
| Updates and results that wait for a slow client | 1 MiB, then updates are left out; 64 MiB, then calls wait | `outbox.rs` |
| Longest line of `grep` in memory, with its context | 64 MiB | `MAX_HELD_BYTES`, `grep.rs` |
| Files that a failed `grep` names | 20 | `MAX_PROBLEMS`, `grep.rs` |
| Piece of a file | 64 KiB | `PIECE_BYTES`, `disk.rs` |
| Bytes that decide about a picture | 4,100 | `HEAD_BYTES`, `image.rs` |
| Longest side of a picture that `read` returns | 8,000 pixels; the Claude API refuses a larger one (GR682) | `image.rs` |
| Quiet time after the shell has ended | 100 ms, started anew by every piece | `QUIET`, `bash.rs` |
| Wait for the end of a killed command | 500 ms for its output, 500 ms for the shell | `LAST_WORDS`, `bash.rs` |
| Longest `timeout` of `bash` | 2,147,483.647 s | `bash.rs` |
| End of the processes that left the group | 3 rounds, 500 ms in all | `ROUNDS`, `LONGEST_END`, `processes.rs` |
| Look at memory and disk, and the age from which a command can be ended | 1 s | `LOOK_EVERY`, `guard.rs` |
| Limits that a sandbox sets, none by default: one whole output, all of them, fill of a disk, least free memory | 200 MB, 1 GiB, 85 %, 10 % and at least 150 MiB | `GuardLimits`, `guard.rs` |

### Shards

The lease, the plan of runs, the memory ceiling and the 60 s of a hand-over are under [Limits](#limits).

| Number | Value | Where | Why |
| --- | --- | --- | --- |
| Shards a copy gives away at the same time to even out the load | 16, guess | `shard.movedAtOnce` | Provisional, to be measured. The runs of a shard that moves pause until it is claimed |
| Time that the runs of a shard have to end their turn when it is given away only to even out the load; then the copy keeps it | 60 s, the same as `HandOverLimit` | `shard.evenOutLimit` | Evening out is worth no lost call, and what comes for the shard waits all that time |
| How long a shard that was kept is not chosen again | 10 min, first value | `shard.keptFor` | Its runs have long calls. The copy tries other shards meanwhile |
| Shards the first claim of a copy takes; later rounds at most double what it holds | 16, guess | `shard.firstClaim` | The runs in a free shard are not known before |
| Pause between two rounds while another copy leaves, or while the copy has less than its part | 0.5 s, guess | `shard.handOverPause` | A released shard should not wait for a renewal |
| How long a copy below its part looks that often | One lease length after its last claim that brought something, or after its first look | `Keeper.looksOften` | Another copy may have a reason to keep its shards |
| Wait of a leaving copy before it releases its first shard | 3.5 s (`Renew` + `handOverPause`) | `Keeper.renewed` | The other copies learn first that it leaves (GR687) |
| Limit of one call of the run store for leases and shards | The own stop, 7 s | `Config.StopAfter` | A later answer proves nothing |
| Pause before a release is made again | 1 s, guess | `shard.releasePause` | |
| Takeovers a report lists | 32 | `shard.keptTakeovers` | The total is counted beside them |
| Clocks may be wrong | (1 + store fast) / (1 - copy slow) below 10/7, so 17% each | Follows from 10 s and 7 s | Rule 1 of [ownership.md](ownership.md) |

### The loop of a run

These are the numbers of `engine`. `Config` is `engine.Config`, and a value there is a default.

| Number | Value | Where | Why |
| --- | --- | --- | --- |
| Time for a running tool after a stop | 2 s | `Config.StopGrace` | The bound of FG54 |
| Wait past the time limit of a tool | 30 s, guess | `Config.ToolMargin` | A call may wait for its turn in the host |
| Tries of a journal entry, of an object and of a definition | 30 s, guess | `Config.JournalFor` | Then the run parks |
| Longest try of one call to a store | 10 s, guess | `callFor` | The length of a lease |
| Pause between two tries | 100 ms, doubling up to 2 s, guess | `pauseFrom`, `pauseTo` | |
| Look at the lease while it cannot be proved, and at the lease and a hand-over while a question about the rights is open | 250 ms, guess | `leaseLook` | No task can wait for a lease |
| Look whether the runs of a shard are gone | 50 ms, guess | `leaveLook` | A hand-over should be short |
| A run in progress that nobody took over is started again | 10 s after the shard came, guess | `leftOver` | It gives recovery time |
| Times the owner of a call is asked what became of it | 3, once after a stop, guess | `closeTries` | |
| Wait before a model step is asked again, without a hook | 1 s doubling to 1 min, half of it random, guess | `backoff` | RC74 |
| Wait for an entry on the task | 1 s, guess | `updateFor` | A lost entry is counted, not repeated |
| Line of an entry on the task | 200 characters, guess | `updateText` | |
| Changes of a run with entries of their own | 100, guess | `Config.UpdateEntries` | RC87 |
| Room that the largest answer leaves in its entry | 128 KiB, guess | `answerRoom` | For the plans of its calls and the notices |
| Read buffer of a stream | 32 KiB, guess | `readBuffer` | |
| Times in a turn that a conversation which is too long is handed to the context control while no compaction comes about | 3, guess | `tooLongAsks` | Then the run parks |
| Move of a route that counts as a busy provider, for one step or one question of a compaction | 3 | `movesAsBusy` | Two pools that answer for each other must not ask without a wait |
| Pool records that a copy remembers | 100, guess | `poolsKept` | The oldest goes first |

### The life cycle of a run

These are the numbers of `engine/lifecycle`. How often a run goes back to the model after a failed proof check is under
[Limits](#limits).

| Number | Value | Where | Why |
| --- | --- | --- | --- |
| Attempts of an order whose job definition names none | 2 | `defaultAttempts` | FG16 |
| Longest try of one call to a store or a check | 10 s, guess | `callFor` | The length of a lease |
| How long a check or a journal is asked again | 30 s, guess | `askFor` | Then a silent check parks the run; else the attempt fails or the run parks. The run store is asked until it answers or the shard is lost |
| Pause before a silent proof check is asked again | 5 min, doubling up to 1 h, guess | `checkPauseFrom`, `checkPauseTo` | The run holds no place meanwhile |
| Tries in a row without an answer of the check before the attempt fails | 26, guess | `checkTries` | About a day with the pauses above |
| Text in one frame of a run record | 1 MiB, guess | `recordFrame` in `journal` | A reader holds one frame in memory |
| Pause between two tries | 100 ms, doubling up to 2 s, guess | `pauseFrom`, `pauseTo` | As in the engine |
| Pause before a run whose definitions did not answer gets a place again | 1 min, doubling up to 1 h with each such park in a row, guess | `awayPauseFrom`, `awayPauseTo` in `engine` | The run holds no place meanwhile. These parks are no tries of the proof check |
| Pause before a run whose rights could not be read gets a place again | 1 min, doubling up to 1 h with each such park in a row, guess | `awayPauseFrom`, `awayPauseTo` in `engine` | The run holds no place meanwhile. These parks are no tries of the proof check |
| Pause before a run for whose sandbox there was no room gets a place again | 1 min, doubling up to 1 h with each such park in a row, guess | `awayPauseFrom`, `awayPauseTo` in `engine` | The run holds no place meanwhile. These parks are no tries of the proof check |
| Closed runs that a copy packs side by side | 8, guess | `packAtOnce` | |
| Longest try of one packing | 1 min, guess | `packCall` | |
| How long a packing is tried again | 10 min, with pauses of 1 s doubling up to 30 s, guess | `packFor`, `packPauseFrom`, `packPauseTo` | Then a sweep packs it |
| Days after which a journal that is not read any more is dropped | The history days of its organization | `Deps.HistoryDays` | The host gives them; without them the journal stays |
| Marked runs that a sweep reads at once, to list their journals | 100, guess | `relistPage` | There is hardly ever one |
| How long a sweep goes on listing them | 1 min, guess | `relistFor` | About six listings that hang use it up. The next pass goes on behind the last run that this one came to |

### The takeover of runs

These are the numbers of `engine/recovery`. `Config` is `recovery.Config`, and a value there is a default.

| Number | Value | Where | Why |
| --- | --- | --- | --- |
| Runs a second for which models are asked again after a takeover | 1,000 for all copies together | `Config.AsksPerSecond` | FG30 |
| Runs that a copy looks after at the same time | 32, guess | `Config.AtOnce` | Each has its journal in memory |
| How long a journal is asked again | 30 s, guess | `Config.JournalFor` | Then the run parks |
| Longest try of one call | 10 s, guess | `callFor` | The length of a lease |
| Pause between two tries | 100 ms, doubling up to 2 s, guess | `pauseFrom`, `pauseTo` | As in the engine |
| How often the tool gateway is asked for the plan or the fate of a call | 3, guess | `closeTries` | |
| How often one run is begun anew before the others stop waiting for it | 5, guess | `runTries` | The engine asks again after `leftOver` |
| How often a run that waits for its slot looks whether the shard leaves | 250 ms, guess | `lookAgain` | |

### The sandbox of a run

These are the numbers of `engine/sandbox`. [sandbox.md](sandbox.md) says what happens at each of them.

| Number | Value | Where | Why |
| --- | --- | --- | --- |
| A sandbox without a running command is kept | 3 min, and at most a tenth of the time that the run has left | `Deps.HoldLongest`, `Deps.HoldPart` | FG38. The defaults are those of `engine.Config` for a wait that keeps the place |
| How long a broker that does not answer is asked again, and how long the end of a run waits for the lease | 30 s, guess | `tryFor` | As for a journal entry |
| Pause between two tries | 100 ms, doubling up to 2 s, guess | `pauseFrom`, `pauseTo` | |
| Longest call that opens a sandbox or saves files | 1 min, guess | `moveFor` | |
| Longest other call to the broker, without those that run a tool | 10 s, guess | `askFor` | |
| Tries of a release | 5, guess | `releaseTries` | |
| Look whether a waiting call has been given up, or the lease can be proved again | 1 s, guess | `look` | No task can wait for a context or a lease |
| Saving the files before an act outside, on a machine that may be taken back | 3 tries, 1 min in all | `leaveSaves`, `leaveFor` | No act begins on such a machine |
| The end of a sandbox when its run parks or ends | 60 s in all, guess | `endFor` | A broker that hangs keeps no run from ending |
| Part of it that is left when the broker is cut off | 5 s, guess | `endRest` | To notice it and to note the seconds |
| Memory of a run that parked or ended, or has no sandbox | 10 min, guess | `forgetFor` | |
| How long a broker without room is asked again, from its first refusal | 5 min | `roomFor` | The run then parks. The wait is not in its time |
| Pause before the next ask when the broker does not say, and the shortest pause | 10 s and 1 s, guess | `roomPause`, `roomLeast` | |
| Most of a wait for room that the time limit of one call leaves out | 6 min | `roomAllowed` in `engine` | The wait and the ask that began before its end |
| Time kept back from the longest time of a command | the smaller of 60 s and a tenth of the limit; a command is given at least 10 s | `callReserve`, `callShare`, `callLeast` in `engine` | The run can still answer after the command |

### Managed RPC

These are the numbers of `rpc`. The limits of cost, output, turns and time of a session come from the caller; without them
there are none.

| Number | Value | Where | Why |
| --- | --- | --- | --- |
| Longest line of the caller | 128 MiB, guess | `maxLine`, `serve.go` | Room for a message with many pictures. A longer one is not kept |
| Commands that wait, and their lines | 256, 256 MiB together, guess | `maxQueue`, `maxWaiting`, `serve.go` | The next one gets `busy`. One place more is kept for an `abort` |
| Time for a run to stop when the program ends | 10 s, guess | `closeTimeout`, `serve.go` | |
| Time for an approval, when the caller names none | 30 min | `defaultApprovalTimeout`, `read.go` | The contract |
| Pictures of one message, tool servers, hosts of the network list | 20, 64, 512 | `maxImages`, `maxServers`, `maxHosts`, `read.go` | The contract |
| Wait for the memory of a task | 3 s | `contextTimeout`, `memory.go` | Then the run goes on without it |
| Wait for a search or a new item in the memory | 10 s | `memoryTimeout`, `memory.go` | |
| Wait for the memory to take the outcome of a run | 5 s | `eventsTimeout`, `memory.go` | |
| Largest checkpoint | 512 MiB | `maxCheckpoint`, `checkpoint.go` | |
| Largest file whose changed lines are counted, and changed lines | 4 MiB, 4,000, guess | `maxCounted`, `maxEdits`, `change.go` | DV-72 |
| Paths that one name of `read` may mean | 64, guess | `maxSpellings`, `path.go` | DV-70 |
| Longest text in a span | 65,536 characters | `maxPayload`, `span.go` | |
| Shortest text that counts as a secret | 4 bytes; 8 for a header | `minSecret`, `minHeaderSecret`, `secret.go` | A shorter one is in every text |
| Text of a stream that is held back | At most one byte less than the longest secret | `secrets.cut`, `secret.go` | It may be the beginning of a secret (DV-72) |

### The command line

These are the numbers of `cmd/fingers`, and of `local/signin` and `local/mcp`, which it uses.

| Number | Value | Where | Why |
| --- | --- | --- | --- |
| Times in a row that a model call may fail | 3 | `maxTries`, `session.go` | As in the old code |
| Held time of one job | 24 h, guess | `activeSeconds`, `job.go` | A person or the caller stops it earlier |
| Prompt parts that a job keeps | 16 MiB, guess | `promptMemory`, `job.go` | One run |
| How often the end of a job is looked for | 5 ms | `jobLook`, `job.go` | The store is in memory |
| Planned end of a job | `shard.HandOverLimit` and 15 s | `drainFor`, `job.go` | As for `fingers-dev` |
| Longest `AGENTS.md` or `SKILL.md` | 64 KiB, guess | `maxInstructions`, `instructions.go` | It goes out with every model call |
| Shortest key that is taken out of texts | 8 bytes | `shortestKey`, `sessionfile.go` | A shorter one is in ordinary words |
| Longest line that a person types | 1 MiB, guess | `maxTyped`, `terminal.go` | |
| A question to the memory, or an item for it | 8,000 characters | `memoryText`, `gateway.go` | As in the old code |
| Items of an answer of the memory, when the model names no number | 8 | `memoryItems`, `gateway.go` | As in the old code |
| Longest answer of a memory tool | 20,000 characters, then "…"; four bytes for each at most | `memoryAnswer`, `memoryResult`, `gateway.go` | As in the old code |
| Renewal of an access token before its end | 5 min | `early`, `local/signin/signin.go` | Room for one step and for a clock that differs |
| Wait of a sign-in for the browser | 10 min | `loginWait`, `local/signin/flow.go` | A person signs in meanwhile |
| Tolerance for the end of an ID token | 1 min | `clockSkew`, `local/signin/flow.go` | Clocks differ |
| Smallest published key that is taken | 2048 bits | `minKeyBits`, `local/signin/flow.go` | |
| Tries of a revocation | 3 | `revoke`, `local/signin/flow.go` | A network failure or a 5xx |
| Start of a tool server, with its list of tools | 30 s, guess | `startTimeout`, `local/mcp/client.go` | A program can be fetched or built on its first start |
| One call of a tool server | 120 s, guess | `callTimeout`, `local/mcp/client.go` | The gateway ends the call, and the engine waits 5 s longer |
| Time of a tool server to end after its input was closed | 2 s, guess | `stopGrace`, `local/mcp/stdio.go` | Then its processes are killed |
| Tool servers of one settings file, and bytes of a name | 16 and 24, guess | `maxServers`, `maxServerName`, `local/mcp/config.go` | The names stand in every tool name |
| Tools of one tool server, and pages of its list | 128 and 20, guess | `maxTools`, `maxPages`, `local/mcp/client.go` | Their definitions go out with every model call |
| Name, description and schema of a tool of a server | 64 bytes, 1,024 bytes, 16 KiB | `maxToolName`, `maxDescription`, `maxSchema`, `local/mcp/client.go` | 64 is the bound of the providers; the others are guesses |
| One message of a tool server | 8 MiB, guess | `maxMessage`, `local/mcp/protocol.go` | A picture of the largest size and some text |
| Replies to requests of a tool server that wait to be written | 1 | `replies`, `local/mcp/stdio.go` | A server that does not read takes no memory; further replies are dropped |
| Result of a call of a tool server | 50 KiB, 2,000 lines, 20 pictures | `maxResult`, `maxLines`, `maxPictures`, `local/mcp/gateway.go` | As the tools of this machine |

### The server of a copy

These are the numbers of `server` and of `cmd/fingers-dev`.

| Number | Value | Where | Why |
| --- | --- | --- | --- |
| Time between two looks for work | 1 s | `sweepRuns`, `server.go` | What no wake told about is found by it |
| Time between two sweeps of the journals | 10 min, guess | `sweepJournals`, `server.go` | A journal that may go costs only its place |
| Wait for records at the end of a copy | 10 s, guess | `packWait`, `server.go` | What is not packed by then is found by the sweep of another copy |
| One question of the server to a store | 2 s, guess | `storeCall`, `server.go` | |
| How long an answer of `/readyz` counts | 1 s | `readyFor`, `health.go` | Many probes ask the stores once |
| Largest request | 4 MiB, guess | `maxRequest`, `rpc.go` | An entry of the journal is at most 1 MiB |
| Time for a caller to send its headers | 5 s | `headersFor`, `cmd/fingers-dev/main.go` | |
| Days that everything below `org/<organization>/runs/<run>/` stays | 30, guess | `runHistory`, `cmd/fingers-dev/objects.go` | One number for the record and for the entries that could not be read. A platform takes the number of its plan |
| Planned end of `fingers-dev` | `shard.HandOverLimit` and 15 s | `drainFor`, `cmd/fingers-dev/main.go` | The hand-over, the wait for records, and room |

## Held time

Held time is how long a run holds its place (FG41, FG42).

- It begins when the run gets a place and ends when it gives it back. A parked run holds none.
- Every begin and end is a time of the store's clock, never of an engine process.
- When a copy dies, its interval ends at its last sign of life: the later of its last journal entry and its last lease
  renewal. When a copy gives a shard away, the interval ends at the release. The next interval begins with the new
  holder. The gap counts for nobody.
- The interval of a run that had its place and had not begun ends at its own start instead, in both cases, also when it
  is paused and also when the run ends before its begin (a stop): this time counts for nobody.
- A run that waits for its turn among the runs that are taken up alone holds no time, and the engine's own clock of the
  run starts when the turn comes. The wait is caused by a fault of ours. See
  [ownership.md](ownership.md#a-run-that-gets-no-further).

Time that was lost because a machine of the platform was taken away (`FaultSeconds`) is part of the held time and is
taken out of the time of the order and of the longest run. See [sandbox.md](sandbox.md#commands-that-were-lost).

## The steady clock

Leases, waits and limits inside the engine are measured on `core.Clock.Steady`. It never goes back, and it goes on
while the machine sleeps, so a copy that slept knows that its lease is over.

On Linux it is the kernel's clock that counts suspended time. Elsewhere a fallback adds the gaps between the wall clock
and the monotonic clock. That is good enough for a trial on a laptop and **not valid for leases**:
`core.SteadyCountsSleep` reports false there, and an engine that shares its work with other copies must refuse to start.

The wall clock is for display and for fields of records. No rule of the engine depends on it.
