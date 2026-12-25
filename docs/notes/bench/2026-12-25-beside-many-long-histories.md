# 2026-12-25: own work beside many long histories, and a full lost copy

**An indication only.** The numbers come from shared machines of GitHub with a simulated model. They decide nothing and change no
number in [limits-and-clock.md](../../architecture/limits-and-clock.md).

[The page before this one](2026-12-25-against-the-server.md) found a p99 of the own work of 15 ms beside 2,000 waiting runs of
200 KB, 50 ms beside 5,000 and 107 ms beside 8,000. This page looks for the cause, with today's engine.

**What was found**

- **The collector is not the cause beside 5,000 runs and more.** Without a collection during the hold the p99 does not fall to
  20 ms. At 5,000 runs it is about twice as high.
- **Many long histories are not needed for slow turns.** Beside only 100 waiting runs, with no collection, the p99 is 25 ms on one
  machine and 59 ms on another; with collections it is 9 ms.
- **The function was not found.** The slow turns stand still: the scheduler says that tasks hold all processors, while the process
  uses about one of the four. The samples name no function for that time. So this page names none, and
  "What is still open" says which measurement would.
- **Takeover with a full lost copy**: all of its 4,917 runs went on within 15 s, in three rounds. One round had 0.09 s to spare.

## The runs

A number stands as **the median (least to most)** of its rounds. Rows with one round say so. Compare numbers of one run of the
workflow only: the machines differ. KB, MB and GB are powers of 1,000. All runs had Go 1.27.0, 4 processors, a hold of 20 s unless a row
says otherwise, stores in memory, and the copy behind its service. Runs A to C and E to H had `-histories=204800 -active=500` too,
unless a variant changes it.

| | Run of `bench` | Commit | Arguments of `waiting` | Rounds | Processor |
| --- | --- | --- | --- | --- | --- |
| A | 51716314887 | `f53721e` | `-measure=untouched -runs=2000,3000,5000,8000` | 3 | AMD EPYC 9V74 |
| B | 51716326534 | `f53721e` | `-measure=untouched`, 5,000 and 8,000 runs, with and without `-collect=false`; `-hold=10s` at 8,000 | 3 | AMD EPYC 7763 |
| D | 51716350174 | `f53721e` | `-measure=takeover -copies=4 -copy-runs=5000 -plan=7000` | 3 | Intel Xeon Platinum 8573C |
| E | 51717856587 | `ccacc96` | `-measure=cause`: 2,000, 3,000, 5,000 and 8,000 runs; 5,000 with `-collect=false`, and with `-touched` too | 1 | AMD EPYC 9V74 |
| F | 51717859878 | `ccacc96` | `-measure=untouched -runs=5000`: as it is, `-collect=false`, and with `-touched` too | 3 | AMD EPYC 9V74 |
| G | 51719045690 | `ccacc96` | `-measure=cause -collect=false`: 5,000 runs; 100 runs; `-server=false`; 8,000 runs of 24 KB; `GOMAXPROCS=2` | 1 | AMD EPYC 7763 |
| H | 51719904228 | `ccacc96` | `-measure=untouched -runs=100`: as it is; the others with `-collect=false`: alone, `-touched=5`, `GODEBUG=disablethp=1`, `GODEBUG=asyncpreemptoff=1`, `-active=250` | 3 | Intel Xeon Platinum 8370C |

Run C (51716337899, a first `cause`) is not used: the program read some lines of the trace wrongly, which was mended before E. Commit
`ccacc96` carries three faults that were put in to see tests fail. They sit in checks of the arguments, in the refusal of a trace without
work, and in touching less than 1 GiB; none of them is reached by E to H.

## With and without a collection

| Waiting runs of 200 KB | Run | Own work p50 | p99 | Turns above 20 ms | Collections in the hold |
| --- | --- | --- | --- | --- | --- |
| 2,000 | A | 0.68 ms | 13.7 ms (11.2 to 22.5) | 121 (84 to 224) | 6 |
| 3,000 | A | 0.69 ms (0.68 to 0.70) | 12.8 ms (10.6 to **26.4**) | 97 (57 to 284) | 4 |
| 5,000 | A | 0.72 ms (0.69 to 0.73) | **54.5 ms** (48.5 to 57.2) | 519 (373 to 530) | 3 (2 to 3) |
| 8,000 | A | 0.72 ms (0.72 to 0.75) | **111 ms** (89 to 128) | 1,084 (734 to 1,233) | 2 (1 to 2) |
| 5,000 | B | 0.68 ms (0.66 to 0.71) | 49.6 ms (14.4 to 78.3) | 376 (155 to 717) | 3 (2 to 3) |
| 5,000, no collection | B | 0.76 ms (0.74 to 0.78) | **116 ms** (105 to 117) | 1,461 (1,372 to 1,513) | 0 |
| 8,000, hold of 10 s | B | 0.68 ms (0.68 to 0.73) | 99 ms (73 to 115) | 288 (257 to 725) | 1 (0 to 1) |
| 8,000, hold of 10 s, no collection | B | 0.68 ms (0.67 to 0.70) | **99.6 ms** (95.7 to 99.7) | 380 (299 to 417) | 0 |
| 5,000 | F | 0.65 ms | 46 ms (21 to 55) | 444 (205 to 484) | 3 |
| 5,000, no collection | F | 0.69 ms (0.68 to 0.69) | **98 ms** (92 to 99) | 1,165 (1,147 to 1,221) | 0 |

There were about 19,000 to 20,000 turns in a hold of 20 s. At 8,000 runs the hold was 10 s, to stay well inside the memory of the machine
without a collection. One of the three rounds *with* the collector had no collection in that time either, so the pair at 8,000 says
little by itself.

**This is reading (b)** of the two that were set down before the measurement: (a) without a collection the p99 is at most 20 ms, and
the collector is the cause; (b) it stays above.

**3,000 runs**: the median of the p99 is below 20 ms, and one round of three is above it. 2,000 had such a round as well.

### What the collector and the processors did

Run A, for each second of the hold:

| Waiting runs | Dedicated | Assist | Idle | Share of the processor time | Longest pause | Tasks waited for a processor, p99 | The longest |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 2,000 | 25 ms (24 to 27) | 7.3 ms (5.5 to 7.9) | 13 ms (13 to 14) | 3.9% (3.7 to 4.0) | 1.4 ms (0.2 to 2.6) | 4.2 ms (3.1 to 5.2) | 67 ms (34 to 84) |
| 3,000 | 28 ms (27 to 32) | 5.9 ms (5.8 to 7.7) | 11 ms (9 to 13) | 3.7% (3.6 to 4.3) | 0.3 ms (0.2 to 2.0) | 5.2 ms (3.7 to 6.3) | 59 ms (59 to 84) |
| 5,000 | 32 ms (22 to 34) | 5.7 ms (4.4 to 8.3) | 14 ms (8 to 18) | 4.1% (2.8 to 4.3) | 0.2 ms (0.2 to 3.0) | 6.3 ms (5.2 to 6.3) | 134 ms (101 to 134) |
| 8,000 | 19 ms (18 to 20) | 2.5 ms (2.1 to 3.3) | 34 ms (8 to 35) | 4.0% (2.3 to 4.0) | 0.2 ms (0.1 to 0.2) | 6.3 ms (5.2 to 10.5) | 168 ms (84 to 201) |

The collector's work for a second does not grow with the p99.

## Where the slow turns were

Run E, **one round, with a trace**. The p99 with a trace is lower here than in A at the same number of runs (8.6, 12.7, 19.6 and 91 ms);
one round does not say whether that is chance.

| Waiting runs | Slow turns | Of them inside a marking phase | Late timers | Waiting for a processor | Work |
| --- | --- | --- | --- | --- | --- |
| 2,000 | 81 | **58** | 63% | 34% | 3% |
| 3,000 | 115 | 37 | 68% | 23% | 9% |
| 5,000 | 196 | **1** | 70% | 26% | 4% |
| 8,000 | 959 | 122 | 75% | 17% | 8% |
| 5,000, no collection | 1,109 | 0 | 78% | 15% | 6% |
| 5,000, no collection, memory touched before | 1,061 | 0 | 80% | 15% | 5% |

The last three columns are parts of the own work of the slow turns. So they **waited, they did not work**. Beside 2,000 runs most of
them touch a marking phase; beside 5,000 almost none does.

While slow turns waited for a processor, all four were held by other tasks for 81% to 86% of the time at 2,000 and 3,000 runs and for 92% to
99% above; the collector had 13% to 17% and 0% to 6%.

**The tasks that hold the processors do not run.** In run F the whole process used 0.86 to 0.99 s of processor time for each second, of 4. And
where the trace says that a slow turn worked, the profile, which takes a sample every 10 ms of processor time, has far too few:

| Run E, one round | Work in the slow turns | Samples to expect | Samples taken | All turns: expected and taken |
| --- | --- | --- | --- | --- |
| 2,000 runs | 107 ms | 11 | 3 | 554 and 625 |
| 8,000 runs | 4,895 ms | 490 | 43 | 1,046 and 615 |
| 5,000, no collection | 4,464 ms | 446 | 45 | 1,004 and 637 |

A thread that waits inside the runtime or inside the kernel, and a machine whose host gives its processors to somebody else, both look
like this. The samples that were taken in slow turns are those of every turn (packing a record, sealing, encoding); nothing stands out.

## What was tried as a cause

Run G, one round with a trace, all without a collection:

| | p99 | Slow turns | Memory at the end |
| --- | --- | --- | --- |
| 5,000 runs of 200 KB | 104 ms | 1,347 | 9.6 GB |
| The same without hooks and service | 108 ms | 1,420 | 9.5 GB |
| The same with two processors in place of four | 131 ms | 1,917 | 9.5 GB |
| 8,000 runs of 24 KB | 77 ms | 923 | 7.3 GB |
| **100 runs of 200 KB** | **59 ms** | 914 | 6.4 GB |

Run H, three rounds without a trace, beside 100 waiting runs of 200 KB:

| | p50 | p99 | Slow turns | Page faults for each second | Memory at the end |
| --- | --- | --- | --- | --- | --- |
| As it is, 45 collections | 0.66 ms (0.66 to 0.68) | 9.0 ms (8.9 to 46.6) | 22 (21 to 381) | 8,629 (8,447 to 8,671) | 0.37 GB (0.36 to 0.38) |
| No collection | 0.70 ms | **24.7 ms** (22.1 to 27.8) | 275 (230 to 302) | 76,723 (76,706 to 76,730) | 6.4 GB |
| No collection, memory touched before | 0.67 ms (0.66 to 0.67) | 17.6 ms (15.3 to 18.4) | 175 (141 to 183) | 22,043 (22,042 to 22,090) | 6.9 GB |
| No collection, no huge pages | 0.70 ms (0.70 to 0.71) | 33.7 ms (25.6 to 34.6) | 433 (325 to 471) | 76,665 (76,602 to 76,677) | 6.4 GB |
| No collection, tasks not interrupted by signals | 0.70 ms (0.70 to 0.71) | 32.5 ms (30.9 to 33.9) | 396 (386 to 434) | 76,728 (76,680 to 76,753) | 6.4 GB |
| No collection, 250 runs at work and not 500 | 0.73 ms (0.72 to 0.74) | **1.7 ms** (1.5 to 2.5) | 7 (0 to 17) | 38,429 (38,421 to 38,435) | 3.3 GB |

| Suspect | What speaks for or against it |
| --- | --- |
| The collector between its pauses | Against, from 5,000 runs on: without it the p99 is higher (B, F), and almost no slow turn at 5,000 lies in a marking phase (E). For, at 2,000: 58 of 81 do |
| Page faults, memory that is new to the process | Not the cause beside 5,000 runs: with a seventh of the faults the p99 is 108 ms (106 to 111) against 98 ms (F). Beside 100 runs they carry a part: 17.6 against 24.7 ms (H) |
| The length or the number of the waiting histories | Neither is needed: 100 runs are enough when nothing is collected (G, H). Both runs show it, but how high the p99 then is differs by a factor of two between the machines |
| The hooks and the service | Against: the same without them (G, one round) |
| Huge pages; the signals that interrupt tasks | Against: switching them off does not lower the p99 (H) |
| Too few processors | With two the p99 is higher (G, one round), but the process uses only one of the four |
| The amount of work at once | Half the working runs, so half the turns for each second, take the p99 from 24.7 to 1.7 ms (H). The memory grew half as far too, so the two are not told apart |

**What the runs have in common.** The p99 rises when much new memory is handed out between two collections: with many histories the
collections are rare (2 to 3 in 20 s beside 5,000 runs, 45 beside 100), and with `-collect=false` there are none. That fits the page before
this one, where a smaller `GOGC` lowered the p99. It is a description and not a cause: which part of handing out memory makes threads
stand still was not seen.

## What is still open

**The function and the file.** The trace and the profile both look at tasks that run, and here threads stand still. Three candidates
are left, and none was measured: a lock of the runtime itself, whose wait changes no state in the trace; the kernel, which stops threads
of a process that change its memory map at the same time; the host of the shared machine. The next measurement would need

1. the spans in which a task held a processor for more than 10 ms without a break, with the stack at their end and the function that the
   thread was in, and the ranges "stop-the-world" of the trace, in `bench/internal/sched`;
2. the time that the host took away (`steal` in `/proc/stat`), in `bench/internal/kit/busy.go`;
3. the same runs on a machine that does nothing else, to see whether the slow turns are there at all.

Until then no code of the engine should be rewritten because of the p99.

## A copy dies that is full

Run D: four copies with 5,000 runs each and a plan of 7,000 for this measurement only, 1,024 shards, statements of 2 ms, turns of 10 to 30 s,
three rounds. The time runs from the death to the next request of the run.

| | One of four dies |
| --- | --- |
| Runs, all and of the dead copy | 20,000 and 4,917 (4,906 to 5,008) |
| p50 | 10.4 s (10.2 to 12.3) |
| p95 | 12.6 s (12.4 to 14.5) |
| p99 | 12.9 s (12.6 to 14.8) |
| The longest | 13.0 s (12.7 to **14.91**) |
| Runs above 15 s, above 30 s, and not back | 0, 0 and 0 |
| Most runs of a copy | 6,691 (6,678 to 6,780), 95.6% of its plan (95.4 to 96.9) |
| Looks for shards, of all statements made, before the death | 0.18% |
| The same while the runs are taken over | 0.10% |

Runs find their shard by their id, so the lost copy had about 5,000 runs and not exactly 5,000. The bounds of GT12 (15 s when a person
waits, 30 s for all) were met in each round, in one of them with 0.09 s to spare. The gate itself is decided on the cluster.
