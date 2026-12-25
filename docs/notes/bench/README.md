# Measurements

One page per measurement, `<date>-<name>.md`: what was measured, on which machine, with which command, at which commit,
and the numbers. The workflow `bench` runs the programs under `bench/` on a shared machine: its numbers are indications.

A page here is needed before

- a guess in [limits-and-clock.md](../../architecture/limits-and-clock.md) becomes another number, in the same pull
  request;
- Go code of the engine links code of another language.

A number becomes a decision only when it is recorded as one. Until then what a gate asks for stays a target.

| Page | Machine | Use |
| --- | --- | --- |
| [2026-12-25-beside-many-long-histories.md](2026-12-25-beside-many-long-histories.md) | Shared machines of GitHub, one or three rounds | Indication only |
| [2026-12-25-against-the-server.md](2026-12-25-against-the-server.md) | Shared machines of GitHub, three rounds | Indication only |
| [2026-12-23-inside-one-process.md](2026-12-23-inside-one-process.md) | Shared machine of GitHub, one round | Indication only |

## The programs

Each program runs without an argument in its smallest setting, in less than ten minutes on four processors.

| Program | Measures | Gate or measurement |
| --- | --- | --- |
| `go run ./bench/turns` | The engine's own work for a turn, turns per second, the time from the place to the first request, one run of 200 turns | GT1 without journal writes, GT2, GT4, GT18b; ME-1, ME-2 |
| `go run ./bench/waiting` | The memory of a waiting run, what the waiting runs do to the others, how fast the shards of a dead copy find another one, how long its runs wait for their next request, the wait for the longest turn of a shard | GT3, GT12; ME-2; the guesses of package `shard` |
| `go run ./bench/prefix` | Whether each request begins with what the provider has in its cache, tokens with and without the saver, pictures, the estimate of tokens | GT13; ME-3, ME-5 |

They make their engine copies in the process of the program, with the stores in memory and a simulated model. `-measure` picks
parts, `-out` names a file for the result, and `-h` lists the other settings. The programs exit with status 1 when a run parked, a
hook or a port panicked, a step was tried again, or, in `prefix`, one request broke the rule; the numbers mean nothing then.

**The server.** `turns` and `waiting` give a copy every hook of a product and put it behind its service, on a port of the
machine: the runs are woken by a request, as `cmd/fingers-dev` does it. With `-server=false` the hooks and the service are left
out, except in `takeover`. `prefix`, and the part `shards` of `waiting`, need no service and have none.

**Several rounds.** `-rounds 3` runs the program three times on the same machine, each time in a process of its own. A number that
is not the same in all rounds then has the members `median`, `least` and `most`. `-variants` names settings that are measured in
turn in every round, as `name:-flag=value NAME=value;other:`. A word with a hyphen in front is a flag, one with an equals sign
goes to the environment. **Compare two numbers only when they come from one run of the workflow**: the next run may get another
processor.

`bench/lang` compares the turn kernel in Go with a Rust twin; see [FX-35](../../built/FX-35.md). The deciding run is made on
the production type of server.

Start one on a shared machine with `gh workflow run bench.yml -f name=turns`; the result is the artifact `bench`. More arguments
follow in `-f args`. They are split at blanks, so a plus sign stands between the words of a variant there:
`-f args='-rounds=3 -variants=gogc100:GOGC=100;tight:GOGC=25+-active=500'`. For a
number that decides something, use a machine that does nothing else, build with `go build`, leave out `-race`, and keep
`GOGC` and `GOMEMLIMIT` as an installation has them.

## The result

One JSON object on the standard output; what the program says meanwhile goes to the standard error.

| Field | Holds |
| --- | --- |
| `bench` | The program |
| `commit` | The commit it was built from, and "with changes" when files differed |
| `machine` | Processor, number of processors, system. Never a name of the machine |
| `go` | The Go version |
| `params` | The settings |
| `metrics` | One member for each part. The unit stands in the name: `ms`, `us`, `bytes`, `per_s` |

A list of times is given as `count`, `p50_ms`, `p95_ms`, `p99_ms`, `p999_ms` and `max_ms`. A percentile is the nearest
rank: a value that was measured.

### `turns`

The model gives prepared answers in 20 pieces over a time of its own, and every fifth call makes a change. A run that ends is
followed by the next one.

| Part | Members |
| --- | --- |
| `paced` | For each rate that was asked for: `turns_per_s`, `own_work` (GT1), `cpu_ms_per_turn`, `allocations_per_turn`, `request_bytes`, `store_statements_per_turn`, `collector_pause` and `collector_cpu_share`, the collector's part of the processor time (ME-2). `highest_rate_held` is the highest rate at which 95% of the turns came and the p99 of `own_work` was at most 20 ms (GT2) |
| `skew` | `others_even` and `others_skewed`: own work of the turns of 19 organizations, without and with a 20th that makes half of all turns under the same load; `p99_change` (GT18b) |
| `saturated` | The same as a rate of `paced`, with a model that takes no time: the most turns per second |
| `start` | `place_to_request`: from the moment before the run is placed to its first request (GT4) |
| `long` | One run of 200 turns: `journal`, `pack` (bytes and time of its record), `request` (memory of its `prompt.Pieces`, time to add the last turn). It never compacts, whatever `-long-turns` and `-result-bytes` are |
| `parts` | Processor time of the work that could leave Go, measured alone: reading the stream and encoding the pieces; `share_of_the_turn` compares both with a turn of `saturated` (ME-1) |

**Own work of a turn** is the time from the end of the turn before to its own end, without the time that the model was
asked to take. A timer that fires late and a task that waits for a processor count as own work. What the engine does while
the answer still arrives does not make the turn longer, so it shows in `cpu_ms_per_turn` and not in `own_work`.

**The load generator** works in the same process. `generator_cpu_ms_per_turn` is what its model and its tools take for a
turn when they run alone, and `generator_cpu_share` is that part of `cpu_ms_per_turn`. The timers of the pieces and the
bookkeeping of the program are not in that share. `allocations_per_turn` and `allocated_bytes_per_turn` hold what the program
itself allocates too: the results of its tools and what its stores in memory keep.

### `waiting`

| Part | Members |
| --- | --- |
| `memory` | For each history, at each number of runs: `live_bytes_per_run` (heap and stacks after a collection) and `resident_bytes_per_run_after_release`; `growth_bytes_per_run` over the time of `-hold`, `own_work_beside_them` and `turns_per_s_beside_them` of the runs that work meanwhile (`-active`, 50), `collector_pause`, `collector_cpu_share` and `collector_cpu_ms_per_s` (ME-2). `untouched` is the same load in a second process: `resident_bytes_per_run_untouched` at each number of runs and `at_the_end_of_the_hold` (GT3) |
| `shards` | `first_copy`: how long a lone copy needs for all shards. `dead_copy`: `death_to_adoption`, the time until another copy has listed the runs of a shard; `most_runs_to_plan`; the looks of all copies, as a part of all statements |
| `handover` | `end_of_turn_to_release`: how long a run waits for the longest turn of its shard, up to the release |
| `cause` | Only when it is asked for. The load of `untouched` in a process of its own, with an execution trace of the hold that is read afterwards: where the own work of the slow turns went. See below |
| `takeover` | Copies die while their runs work (GT12). `own_death_to_next_request` counts from the death of the copy that had the run, `last_death_to_next_request` from the last death; `over_15_s_…` and `over_30_s_…` count the runs above a bound; `most_runs_of_a_copy` and `most_runs_to_plan`; `look_share_of_statements_calm` and `…_takeover`, a part of the statements that were made |

**Two resident sizes.** `resident_bytes_per_run_after_release` is read after the program has forced a collection and given all
free memory back to the system. It leaves out the room that the heap takes between two collections. For
`resident_bytes_per_run_untouched` nothing is forced and nothing is given back from the first run on, so that room is in it: with
the default `GOGC` the heap grows to about twice what is in use before it is collected. **GT3 is compared with the untouched
number**, and it fails when one of them is above 1 MB for a run with 200 KB of history. The one at the end of the hold also holds
the memory of the runs that work. The untouched number depends on how far the heap is from its next collection.

**`takeover`** fills the copies that will stay up to `-plan`, with runs whose turns take 10 to 30 s, and lets one copy die at a
moment that is another one in every round. `-second-death 5s` lets a second one die so long after the first; then there are fewer
runs, so that the copies that are left have room for all. `-copy-runs` sets the runs of each copy apart from its plan, so that the
lost one can be full: `-copies=4 -copy-runs=5000 -plan=7000`. A program whose copies that stay have no room for all runs does not start. A dead copy makes no statement, no journal entry and no request any
more. The part comes last when several are asked for, because the tasks of dead copies stay behind.

**Why a turn was slow.** `untouched` also has these members, all for the time of the hold:

| Member | Holds |
| --- | --- |
| `processors` | `process_ms_per_s`: processor time of the process, in its own code and in the kernel. `cpu_ms_per_s`: that of the collector by kind (`dedicated`, `assist`, `idle`, `pause`) and of the scavenger; the runtime settles this account at the end of a collection. `waits_for_a_processor`: how long tasks were ready before they got one, each wait rounded up to the end of its bucket. `waits_for_a_lock_ms_per_s`: the waits of all tasks together, for locks of `sync` and of the runtime itself, so it can be above 1,000. `taken_by_the_host_ms_per_s`: `steal` of `/proc/stat`, all processors together; zero also when the host does not tell its machines. Page faults |
| `slow_turns` | Turns with more own work than `-slow` (20 ms); how many of them lie in the first second of the hold, and how many are the first of their run |

`cause` adds `trace`, once for all turns and once for the slow ones:

| Member | Holds |
| --- | --- |
| `inside_a_marking_phase` | Turns that did some of their own work while the collector marked |
| `own_work_went_to` | Followed back from the end of a turn through the tasks that woke each other: `work` (on a processor), `system_calls`, `marking_for_the_collector`, `waiting_for_a_processor`, `late_timers` (a timer that fired after its time) |
| `processors_while_slow_turns_waited` | What held the processors while slow turns waited for one: the collector, other tasks, nothing |
| `share_of_their_own_work_in_stops`, `stops` | The world stood still: the part of the own work, and each reason with its count and times |
| `holds_over_10_ms` | Tasks that kept a processor for more than 10 ms without a break, by the function in which it ended, with the file. A sample for each 10 ms in which the thread ran: far fewer of them than the time asks for means that it stood still |
| `tasks_in_a_long_hold` | In `processors_while_slow_turns_waited`: the part of `tasks` that lies in such holds |
| `locks` | The mutex profile of the hold: waits for locks of the runtime and of `sync` apart, and the places at which the locks were let go. A place names who held the lock, not who waited |
| `own_work_ms`, `samples_taken`, `samples` | The profile takes a sample for every 10 ms of processor time. Far fewer samples than `own_work_ms` times the share of `work` asks for: the tasks had a processor in the books of the scheduler and did not run |

`-collect=false` collects once before the hold and never during it, unless so little of the machine's memory is left that the system
would end the process; `collector_cycles` says whether it happened. With `-touched 5` the process takes 5 GB before the hold and writes to
every page, so that the heap grows into memory for which it has paid already. `-trace` names a file for the trace of `untouched`. The trace
needs the command `go` on the machine, and it costs processor time: compare its times only with other traced ones.

The runs of `memory` wait inside a model step. Their journals are thrown away, because an installation has them in a store. The copies of
`shards` hold runs and do nothing with them, and every statement takes 2 ms. The part of the looks rests on two assumed numbers, `turns_per_s_of_a_copy`
and `statements_per_turn`. The lengths of the turns in `handover` are an assumption as well: nine of ten take at most 2 s,
the others up to 20 s.

GT3 itself asks for 8,000 runs and eight hours, which needs a machine with more than 10 GB, and the hold comes twice for each
history:
`waiting -measure memory -runs 2000,5000,8000 -hold 8h`.

### `prefix`

| Member | Holds |
| --- | --- |
| `requests_that_follow`, `equal` | Requests behind another one of the same run, and those that begin with everything the provider has in its cache from it. Both have to be the same number (GT13) |
| `requests_after_a_compaction_or_pruning` | Here only the tools and the system text have to be equal |
| `expected_cache_read_share` | The bytes that the provider can read from its cache, of all bytes sent (ME-5). A first request counts as not cached |
| `input_tokens_per_run`, `uncached_tokens_per_run` | With and without the saver, the calls for summaries counted. The page of 2026-12-23 has them without these calls |
| `summary_input_tokens_per_run`, `summary_uncached_tokens_per_run`, `summary_output_tokens_per_run` | The calls for summaries alone |
| `token_estimate_error` | How far the learned estimate is from the count, as a part of the count (ME-3) |
| `pictures` | The same for runs in which every third result is a picture. `requests_that_left_pictures_out` are those in which older pictures gave way because there were more than 20, as the engine reports it. Of `expected_cache_read_share_…`, the member `until_pictures_are_left_out` is the share before the first of them in a run, and `from_then_on` the one from it on |

The marks that move from request to request are taken out before two requests are compared: they say what is cached and are
no part of it. The mark with the long lifetime is compared.

`token_estimate_error` counts an encoded picture as text. The engine counts it with a fixed number of tokens, so for `pictures`
this member says nothing about the engine.

The jobs are made up, and so is the count of the tokens. The numbers show that the parts work together. They do not say how
much a customer saves, and not how good the estimate is for a real model.

## What a number decides

| Measurement | When | Then |
| --- | --- | --- |
| ME-1: reading the stream and encoding | Less than 1,000 turns per second at a p99 of 20 ms, or more than 30% of the processor time of a turn, after one round of work on the Go code | A reader of the stream in Rust |
| ME-2: memory | More than 1 MB for a run with 200 KB, untouched, or pauses of the collector that break GT1 | GT3 has failed. What follows (another `GOGC`, a smaller history in memory, a store of the transcript in Rust) is decided with the measurement on a larger machine |
| ME-3: estimate | A median error above 10% with a model of our own | A tokenizer |
| ME-5: cache | One request that does not follow | A fault to repair, no choice |
| Shards of a dead copy | A shard later than 15 s for runs that a person waits for, 30 s for all, counted from the last death when two are close together, or a run later than 30 s after the death of its own copy; a copy more than 10% above its plan; looks that are 1% of the statements | Other values for `movedAtOnce`, `firstClaim` or `handOverPause` |
| Wait for the longest turn | A p95 above 1 s with the lengths of real turns | A proposal for another `Lose` |
