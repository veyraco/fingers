# 2026-12-23: turns, waiting runs and the prefix inside one process

**An indication only.** The numbers come from shared machines of GitHub, one run each, a different processor for each program.
They decide nothing and change no number in [limits-and-clock.md](../../architecture/limits-and-clock.md).

| | |
| --- | --- |
| Commit | `87b294c80061cf83074203f001a7eb114912f92a`, Go 1.27.0 |
| Commands | `ci/bench.sh turns`, `ci/bench.sh waiting`, `ci/bench.sh prefix`: every program without an argument |
| Runs of the workflow `bench` | 51240337083 (`turns`), 51240341856 (`waiting`), 51240346554 (`prefix`) |
| Machines | 4 processors each: AMD EPYC 9V74 (`turns`), Intel Xeon Platinum 8370C (`waiting`), AMD EPYC 7763 (`prefix`) |
| Stores | In memory. No journal on a disk, no network, no server |

[README.md](README.md) says what each number means.

## Turns

Runs of 20 turns, model steps of 250 to 750 ms in 20 pieces, answers of 1.2 KB, results of 4 KB, requests of 63 KB in the
middle.

| Asked, turns/s | Got | Own work p50 | p99 | p99.9 | Processor time per turn | Longest pause of the collector |
| --- | --- | --- | --- | --- | --- | --- |
| 250 | 250 | 0.7 ms | 1.3 ms | 1.4 ms | 0.75 ms | 0.11 ms |
| 500 | 499 | 0.6 ms | 1.3 ms | 2.0 ms | 0.67 ms | 0.10 ms |
| 1,000 | 998 | 0.6 ms | 1.3 ms | 2.9 ms | 0.62 ms | 0.12 ms |
| 2,000 | 1,998 | 0.5 ms | 3.3 ms | 11.6 ms | 0.61 ms | 0.14 ms |
| 4,000 | 3,974 | 0.5 ms | 35 ms | 47 ms | 0.60 ms | 0.77 ms |
| As many as possible, 32 runs | 8,767 | 0.3 ms | 40 ms | 80 ms | 0.45 ms | 0.93 ms |

| Question | Target | Measured here |
| --- | --- | --- |
| GT1 without journal writes | p99 at most 20 ms | 1.3 ms at 1,000 turns/s |
| GT2 | 1,000 turns/s on 4 processors while GT1 holds | 2,000 held, 4,000 not |
| GT4, place to request | p95 at most 100 ms | 0.17 ms at 100 new runs/s, with ports that answer from memory |
| GT18b, one organization makes half of all turns | p99 of the others changes by less than 10% | -0.1% at 1,000 turns/s |
| ME-1, reading the stream and encoding the pieces | 30% of the processor time of a turn | 10%: 29 and 17 µs of 452 µs |
| Sealing 6 KiB | 50 µs | 44 µs here, 52 µs on another machine (run 51238441997) |

A turn allocates 490 times and 208 KB, and makes 0.7 statements to the run store. The model and the tools of the program take 1%
to 2.4% of the processor time of a turn, without the timers of the pieces.

One run of 200 turns: 401 journal entries, 807 KB sealed, the largest 2.8 KB. Its record has 1.27 MB as text and is packed in
15 ms (p99 17 ms). Its `prompt.Pieces` hold 2.6 MB for 1.13 MB of encoded request, because every block is kept decoded as
well. Adding the 200th turn takes 0.02 ms.

## Waiting runs

| History | Runs | Live bytes per run | Resident bytes per run | Resident, all |
| --- | --- | --- | --- | --- |
| 24 KB | 500 | 123 KB | 139 KB | 81 MB |
| 24 KB | 2,000 | 122 KB | 132 KB | 276 MB |
| 200 KB | 500 | 567 KB | 693 KB | 358 MB |
| 200 KB | 2,000 | 566 KB | 691 KB | 1,393 MB |

GT3 asks for less than 1 MB per run: 0.69 MB with 200 KB of history, at 2,000 runs. The live
memory rose by about 1 KB per run in 20 seconds. A part of that is what the working runs that ended leave in the store in memory,
and 20 seconds are too short to speak of growth. The own work of the 50 runs that worked beside them had a p99 of 1.5 ms. The collector ran three
times beside the short histories (0.23 ms at most) and not at all beside the long ones, so its pauses with a large heap (ME-2)
are not known from this run. 8,000 runs and eight hours were not tried.

### Shards of a dead copy

1,024 shards, 4 copies, a plan of 5,000 runs, statements of 2 ms. One copy dies.

| Runs of the others afterwards | Shards found again after, p50 | Slowest | Most runs of a copy | Looks, part of all statements |
| --- | --- | --- | --- | --- |
| 4,500 | 9.98 s | 9.98 s | 4,510 | 0.14% |
| 5,000 | 9.98 s | 10.99 s | 5,011 (0.2% above the plan) | 0.18% |

The bounds are 15 s, 10% and 1%. All three hold here, so nothing speaks for another value of `movedAtOnce`, `firstClaim` or
`handOverPause`. Almost all of the time is the lease of 10 s. The copy died right after a renewal, which is close to the worst
moment, and there was one death of each kind. The part of the looks is measured against an assumed 500 turns per second and
copy, with 0.6 statements each. A lone first copy has all shards after 7 looks and 3.0 s.

### The longest turn of a shard

64 shards with 5 runs each. The lengths of the turns are an assumption: nine of ten between 0.2 and 2 s, one of ten between 2 and
20 s.

| From the end of a run's turn to the release of its shard | |
| --- | --- |
| p50 | 3.9 s |
| p95 | 9.6 s |
| Longest | 11.2 s |
| Runs that waited more than 1 s | 72% |

The p95 is above the 1 s at which another `Lose` has to be proposed. It follows from the assumed lengths, so the first step is to
measure the lengths of real turns.

## Prefix

1,000 runs of 30 turns without the saver and 1,000 with it, half of them for each family, compaction at 24,000 tokens.

| | `anthropic_messages` | with the saver | `openai_chat` | with the saver |
| --- | --- | --- | --- | --- |
| Requests that follow another one | 13,500 | 14,000 | 13,500 | 14,000 |
| Of these, equal up to the last mark (GT13) | 13,500 | 14,000 | 13,500 | 14,000 |
| Requests after a compaction or pruning | 1,000 | 500 | 1,000 | 500 |
| Expected cache read share (ME-5) | 86% | 91% | 86% | 91% |
| Input tokens per run | 450,880 | 346,946 | 452,392 | 344,253 |
| Of these not cached | 63,668 | 33,475 | 63,182 | 32,363 |

GT13 holds for every request. With the saver these made-up jobs send 23% to 24% fewer tokens, and 47% to 49% fewer that are not
cached; a third of their calls read a file again and another third print 110 lines. The calls for summaries are not counted.

Runs with 10 pictures of 60 KB: every request follows here too, the largest has 356 KB, and 79% can be read from the cache.
The notes that pruning puts in the place of old results cost more here: they came four times in a run.

The estimate of the tokens against the made-up count (ME-3), as the median: 6% to 14% off for the first request of a run, 0.1% to
0.3% when the last count and an estimate of the new part are added, as the engine reckons. This shows that learning works, not how
good it is for a real model.

With pictures the quick estimate (`atMost` in `engine/compact/control`) counts the encoded picture as text. In the program's own
copy of that reckoning, one request in twenty is estimated at 3.7 times its count or more. As the code reads, the engine then looks
at the conversation and reckons again with 1,400 tokens for a picture, so this costs a read of the journal and no compaction.
