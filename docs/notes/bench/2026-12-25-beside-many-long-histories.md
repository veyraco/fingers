# 2026-12-25: own work beside many long histories, and a full lost copy

**An indication only.** The numbers come from shared machines of GitHub with a simulated model. They decide nothing and change no
number in [limits-and-clock.md](../../architecture/limits-and-clock.md).

[The page before this one](2026-12-25-against-the-server.md) found a p99 of the own work of 15 ms beside 2,000 waiting runs of
200 KB, 50 ms beside 5,000 and 107 ms beside 8,000. This page looks for the cause, with today's engine. It counts a turn only when it
ends inside the hold; the page before counted those that ended after it too, so the two differ a little in what they measure.

**What was found**

- **The collector is not the cause beside 5,000 runs and more.** Without a collection during the hold the p99 does not fall to
  20 ms. At 5,000 runs it is about twice as high.
- **Many long histories are not needed for slow turns.** Beside only 100 waiting runs, with no collection, the p99 is 25 ms on one
  machine and 59 ms on another; with collections it is 9 ms.
- **Threads stand still while a task takes new memory from the heap of the runtime** (run I, one round): it kept a processor for up to
  43 ms and hardly ran. The locks point at one function in that step, `runtime.(*mheap).allocSpan` (`runtime/mheap.go`).
- **That it causes the slow turns is not shown.** In that run the p99 was below 20 ms, and beside 5,000 runs two thirds of the own
  work of its slow turns were late timers, which it assigns to no function. "What is still open" says what is missing.
- **Takeover with a full lost copy**: all of its 4,917 runs went on within 15 s, in three rounds. One round had 0.09 s to spare.

## The runs

A number stands as **the median (least to most)** of its rounds. Rows with one round say so. Compare numbers of one run of the
workflow only: the machines differ. KB, MB and GB are powers of 1,000. All runs had Go 1.27.0, 4 processors, a hold of 20 s unless a row
says otherwise, stores in memory, and the copy behind its service. Runs A to C and E to I had `-histories=204800 -active=500` too,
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
| I | 51725004154 | `73f76ed` | `-measure=cause`: 5,000 runs as it is; with `-collect=false` 5,000 and 100 runs | 1 | Intel Xeon 6975P-C |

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
the collector is the cause; (b) it stays above. It rests on B and F, three rounds each. In run I, one round on another processor, the
p99 was 17.8 ms without a collection and 12.5 ms with: higher without one there too, but both below 20 ms.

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
them touch a marking phase; beside 5,000 almost none does. Run I differs in that: 51 of its 103 slow turns beside 5,000 runs, with
collections, touch one.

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
like this. In run E the samples that were taken in slow turns are those of every turn (packing a record, sealing, encoding); nothing
stands out.

In run G something does, in one round each. It is a lead and not the cause:

- Beside 100 runs, all 13 samples of `ConsumeStringResumable, for journal.lineReader.next (journal/record.go)` lie in slow turns. So do
  8 of `runtime.(*mheap).setSpans` for the same function and 6 of `runtime.(*mspan).init, for journal.newLineReader (journal/record.go)`.
  Together 27 of the 80 samples of the slow turns come from reading a record. The last two functions belong to `allocSpan`, see below.
- With two processors, all 11 samples of `AppendQuote, for journal.writeLines (journal/record.go)` lie in slow turns.

### Who kept a processor

Run I, **one round, with a trace**, also asked who kept a processor for more than 10 ms without a break, and who held a lock for which
others waited:

| | 5,000 runs | 5,000, no collection | 100, no collection |
| --- | --- | --- | --- |
| Own work p99 | 12.5 ms | 17.8 ms | 15.6 ms |
| Slow turns | 103 | 170 | 139 |
| Their own work: late timers, waiting for a processor, work | 67%, 26%, 8% | 69%, 14%, 18% | 29%, 61%, 10% |
| Holds of more than 10 ms | 32, 661 ms together | 60, 1,648 ms | 89, 1,427 ms |
| Of them, those that ended right after new memory was handed out | at least 10, 331 ms | at least 35, 1,006 ms | at least 12, 296 ms |
| Samples in these, and samples to expect | 2 of 33 | 1 of 101 | 2 of 30 |
| Part of the processors that long holds had while slow turns waited for one | 33% | 49% | 43% |
| Waits for locks of the runtime, for each second | 16 ms | 66.5 ms | 30.1 ms |
| Waits for locks of `sync`, for each second | 2,492 ms | 422 ms | 95.7 ms |
| Own work of slow turns while the world was stopped | 0% | 0% | 0% |
| Time that the host took (`steal`) | 0 | 0 | 0 |

"At least", because the report lists twelve functions of each kind.

**How the place is found.** These holds end in `runtime.gcTrigger.test` (`runtime/mgc.go`). In the source of Go 1.27 an allocation calls it
only after it took a new span from the heap, and the task cannot be interrupted until just before that call. A task that is asked to give way
in the meantime does so there. So the time went by in the allocation, whatever the code of the engine was that asked for memory: reading
a stream, a record, a piece of text. Beside 5,000 runs without a collection this is 61% of the time of all long holds, with 1 sample
where 101 are to be expected: the threads stood still.

**The locks name the same function.** Every place in the list that let go a lock of the runtime is `runtime.(*mheap).allocSpan`
(`runtime/mheap.go`), with at least 84% of the waits for such locks. It takes the lock of the heap, which all processors share. The two
functions of the runtime that stood out in run G are called by it, after it let the lock go. So the function rests on two readings
that agree, the end of the holds and the locks. No stack was taken inside of it while a thread stood still.

**What this does not show**: whether a thread stands still because it waits for that lock, or because the kernel stops it while it maps
memory or answers a page fault. Nor is it known how much of the slow turns comes from it. Their late timers are not
assigned to a holder, and the machines on which the p99 was far above 20 ms (B, F and G) were not measured this way.

### Waits for locks

`waits_for_a_lock_ms_per_s` was taken in runs E to I. It adds up the waits of all tasks, so it can be above 1,000 ms for each second.

| Run | Rounds | Waits for locks, ms for each second |
| --- | --- | --- |
| E | 1 | 332 beside 2,000 runs, 907 beside 3,000, 657 beside 5,000, 3,634 beside 8,000; 5,000 without a collection 1,633, touched before 2,694 |
| F | 3 | 5,000 runs: as it is 3,874.8 (798.2 to 5,572); no collection 3,005.4 (2,765.7 to 3,013.8); touched before 1,251.6 (1,209.8 to 1,860.7) |
| G | 1 | No collection: 5,000 runs 6,649; without the service 3,822; two processors 20,528; histories of 24 KB 19,065; 100 runs 341 |
| H | 3 | 100 runs: as it is 59.8 (59.6 to 800.4); no collection 185.2 (175 to 507.6); touched before 93 (69.2 to 112.9); no huge pages 199.8 (190.4 to 755.2); no signals 277.5 (207.5 to 411.6); 250 at work 1.2 (1 to 20.8) |
| I | 1 | 5,000 runs 2,987; no collection 513; 100 runs, no collection 158 |

- **Tasks do wait for locks, and beside 8,000 runs far more than beside 2,000 (E).** In H the waits broadly follow the p99.
- **They do not follow it everywhere.** In F they are highest with collections, where the p99 is lowest (46 ms), and lowest with touched memory,
  where it is 108 ms. In G 100 runs have 341 ms at a p99 of 59 ms, and 8,000 short histories 19,065 ms at 77 ms. In I they are six times
  as high with collections as without, at a lower p99.
- **The metric does not separate** locks of `sync` from locks of the runtime. The profile of run I does: beside 5,000 runs nearly all are waits
  for the one lock of the store of runs in memory (`runstate/mem/mem.go`, `locked`). That store stands in for a database, so these waits say
  nothing about a site. E to H had no such profile.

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
| The collector between its pauses | Against, from 5,000 runs on: without it the p99 is higher (B, F), and almost no slow turn at 5,000 lies in a marking phase (E). For: at 2,000 58 of 81 do (E), and at 5,000 51 of 103 on another machine (I) |
| Page faults, memory that is new to the process | Not the cause beside 5,000 runs: with a seventh of the faults the p99 is 108 ms (106 to 111) against 98 ms (F). Beside 100 runs they carry a part: 17.6 against 24.7 ms (H) |
| The length or the number of the waiting histories | Neither is needed: 100 runs are enough when nothing is collected (G, H). Both runs show it, but how high the p99 then is differs by a factor of two between the machines |
| The hooks and the service | Against: the same without them (G, one round) |
| Huge pages; the signals that interrupt tasks | Against: switching them off does not lower the p99 (H) |
| Stops of the world | Against: none of the own work of the slow turns lies in one (I, one round) |
| The host of the shared machine | Against, but not excluded: it reports no time taken (I), and a host that takes processors away would do so everywhere and not mostly while memory is handed out. It may not tell its machines |
| A lock of `sync` | The waits do not follow the p99 (F, G, I); most of them belong to the store in memory (I) |
| Too few processors | With two the p99 is higher (G, one round), but the process uses only one of the four |
| The amount of work at once | Half the working runs, so half the turns for each second, take the p99 from 24.7 to 1.7 ms (H). The memory grew half as far too, so the two are not told apart |

**What the runs have in common.** The p99 rises when much new memory is handed out between two collections: with many histories the
collections are rare (2 to 3 in 20 s beside 5,000 runs, 45 beside 100), and with `-collect=false` there are none. That fits the page before
this one, where a smaller `GOGC` lowered the p99, and the place that run I names. It is still a description and not a proved cause.

## What is still open

**Whether `allocSpan` makes the p99, and what stops the threads in it.** The place is known from one round on a machine where the p99 was
below 20 ms. Excluded there are stops of the world. Two candidates are left for the standstill, and the numbers do not tell them apart:
the wait for the lock of the heap, and the kernel, which stops threads of a process that change its memory map or touch new pages
at the same time. The host of the shared machine is unlikely and not excluded. The next measurement would need

1. the same three variants on a machine that does nothing else, in three rounds, to see whether the slow turns are there at all;
2. in the same runs, where in the kernel the threads wait during a long hold. That tells the lock of the heap from the memory map;
3. the late timers of slow turns, assigned to the task that held the processor to which the timer belongs.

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
