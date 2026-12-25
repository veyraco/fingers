# 2026-12-25: against the server, a dying copy, and several rounds

**An indication only.** The numbers come from shared machines of GitHub with a simulated model. They decide nothing and change no
number in [limits-and-clock.md](../../architecture/limits-and-clock.md).

Every measurement ran in three rounds on one machine unless its row says five or one. A number stands as **the median (least to
most)** of the rounds; without brackets it was the same in all of them, or the difference was below the last digit shown. Compare numbers of
one run of the workflow only: the machines differ. KB, MB and GB are powers of 1,000.

| Run of `bench` | Program | Arguments | Processor, 4 each |
| --- | --- | --- | --- |
| 51704246002 | `turns` | `-rounds=3 -rates=1000,2000,4000 -measure=paced,saturated,start,skew,parts -variants=server:;inside:-server=false` | Intel Xeon 6975P-C |
| 51707464525 | `turns` | `-measure=skew -rates=1000 -for=30s -rounds=5` | AMD EPYC 7763 |
| 51704288117 | `turns` | `-measure=long -rounds=3 -variants=turns200:;turns25_8k:-long-turns=25+-result-bytes=8192` | AMD EPYC 9V45 |
| 51704755038 | `waiting` | `-measure=untouched -runs=2000,5000,8000 -histories=204800 -active=500 -rounds=3 -variants=gogc100:GOGC=100;gogc50:GOGC=50;gogc25:GOGC=25` | AMD EPYC 7763 |
| 51704782852 | `waiting` | `-measure=untouched -runs=2000,5000,8000 -histories=24576 -active=500 -rounds=3` | AMD EPYC 9V74 |
| 51707468231 | `waiting` | `-measure=untouched -histories=204800 -active=500 -rounds=3 -variants=runs100:-runs=100;runs2000:-runs=2000;runs5000:-runs=5000;runs8000:-runs=8000` | AMD EPYC 7763 |
| 51704260686 | `waiting` | `-measure=takeover -rounds=3 -variants=one:;two:-second-death=5s` | Intel Xeon 6975P-C |
| 51704768999 | `waiting` | `-measure=handover,shards -rounds=3 -variants=longest1s:-longest-turn=1s;longest2s:-longest-turn=2s;longest5s:-longest-turn=5s;longest20s:-longest-turn=20s` | AMD EPYC 9V74 |
| 51708802329, one round, at another commit | `waiting` | `-measure=takeover` | AMD EPYC 7763 |
| 51704274519 | `prefix` | `-rounds=3 -variants=usual:;pictures10:-measure=pictures;pictures30:-measure=pictures+-turns=90+-compact-at=1000000` | AMD EPYC 7763 |

All of them ran with Go 1.27.0 at commit `cbf53c55324d378d862dba88ac9bafd5d6fce6ce`, but 51708802329 at
`6238d7ade5ac71b2804407e8a5cae15f4b5cfef6`; of the programs, only the count of `statements_per_s_calm` changed between the two.
They were started with `gh workflow run bench.yml -f name=… -f args='…'`. Stores in memory, copies behind their service on a
port of the machine.
[README.md](README.md) says what each number means.

## What was asked, and what was seen

| Question | Asked for | Seen here | Met here |
| --- | --- | --- | --- |
| GT1 without journal writes | Own work p99 at most 20 ms | 1.43 ms (1.31 to 1.47) at 1,000 turns/s | Yes, with no long runs waiting |
| GT1 beside waiting runs of 200 KB | The same | 15 ms beside 2,000, 50 ms (21 to 56) beside 5,000, 107 ms (87 to 119) beside 8,000 | **No** |
| GT2 | 1,000 turns/s on 4 processors while GT1 holds | 2,000 held, 4,000 not | Yes |
| GT3 | At most 1 MB for a run with 200 KB, untouched, default `GOGC` | 1.18 MB (1.14 to 1.20) at 8,000 runs, at the end of the hold | **No** |
| GT4, place to first request | p95 at most 100 ms | 0.70 ms (0.67 to 0.75) through the service | Yes, with ports that answer from memory |
| GT12, one copy of four dies | Every run goes on within 30 s, within 15 s when a person waits | The last one after 12.8 s (12.7 to 13.5); after **14.7 s** in the one round on another machine, 0.3 s below the 15 s | Yes, with 3,752 to 3,813 runs on the lost copy and not 5,000; the gate itself is decided on the cluster |
| GT12, two die 5 s apart | 15 and 30 s from the last death; 30 s from the own one | 12.0 s (11.0 to 12.4); 17.0 s (16.0 to 17.4) | Yes, with about 4,980 runs on the two lost copies together, not 5,000 on each; the gate itself is decided on the cluster |
| GT13 | Every request begins with what the provider has | All 55,000 of the usual jobs, 4,400 with 30 pictures and 1,250 with 10 | Yes |
| GT18b | p99 of the others changes by less than 10% | -0.7% at 1,000 turns/s, the middle of five rounds (-13% to +4%); +13% at 2,000 (-11% to +34%) | At 1,000 by the median; the spread is wider than the bound |
| ME-1, a reader of the stream in Rust (N2) | Below 1,000 turns/s at 20 ms, or above 30% of the processor time | 2,000 turns/s; 6.8% (6.6 to 6.8) | The rule asks for nothing |
| ME-2, a store of the transcript in Rust (N3) | Above 1 MB, or pauses that break GT1 | 1.18 MB at the default `GOGC`, 0.90 MB at 50, 0.76 MB at 25 | **The first condition is there.** A point to decide, see below |
| ME-3, a tokenizer (N1) | Median error above 10% at a model of our own | Not measured: there is no real model here | Open |

## Turns

Runs of 20 turns, steps of 250 to 750 ms in 20 pieces, answers of 1.2 KB, results of 4 KB.

| Asked, turns/s | Got | Own work p50 | p99 | p99.9 | Processor time per turn | Longest pause of the collector |
| --- | --- | --- | --- | --- | --- | --- |
| 1,000 | 998 | 0.58 ms | 1.43 ms (1.31 to 1.47) | 5.0 ms (4.4 to 5.6) | 0.63 ms (0.62 to 0.67) | 0.13 ms (0.11 to 0.14) |
| 2,000 | 1,997 | 0.52 ms | 6.7 ms (6.1 to 9.8) | 17 ms (16 to 18) | 0.64 ms (0.64 to 0.67) | 0.15 ms (0.15 to 0.19) |
| 4,000 | 3,957 (3,948 to 3,965) | 0.63 ms | 45 ms (42 to 47) | 61 ms (58 to 63) | 0.69 ms (0.68 to 0.71) | 0.16 ms (0.14 to 0.51) |
| As many as possible | 7,126 (6,983 to 7,133) | 0.24 ms | 38 ms | 89 ms (84 to 89) | 0.56 ms | 1.1 ms (1.0 to 1.9) |

**What the hooks and the service cost.** At 1,000, 2,000 and 4,000 turns per second the times and the processor time with and
without them lie inside the spread of the rounds. A turn allocates 527 times with them and 508 times without. From the place to the
first request it takes 0.39 ms with the service and 0.23 ms without (p50), p99 1.8 ms (1.4 to 2.2) and 0.6 ms. The most turns per
second are 7,126 and 7,228 (7,159 to 7,320).

The collector takes 8% to 10% of the processor time of a turn. Reading the stream takes 23 µs and encoding the pieces 15 µs of
555 µs. Sealing 6 KiB takes 40 µs (39 to 41), where 50 µs were asked for.

### One organization makes half of all turns

| Turns/s | p99 of the 19 others, all alike | p99 with the heavy one | Change, round by round |
| --- | --- | --- | --- |
| 1,000, five rounds of 30 s | 1.77 ms (1.60 to 1.91) | 1.68 ms (1.65 to 1.82) | -0.7% (-13% to +4%) |
| 2,000, three rounds of 10 s | 8.1 ms (5.4 to 10.0) | 8.9 ms (7.3 to 9.1) | +13% (-11% to +34%) |

The two rows come from two machines. Within a row the medians of the p50 lie at most 0.01 ms apart. At 2,000 turns per second the p99
moves by more than 10% from round to round without a heavy organization, so a shared machine cannot decide GT18b there.

### A run of 200 turns

| | 200 turns, results of 4 KB | 25 turns, results of 8 KB |
| --- | --- | --- |
| Its record, as text | 1.27 MB | 0.25 MB |
| Time to pack it, p50 | 10.6 ms (10.4 to 11.3) | 2.1 ms |
| The longest of 20 | 12.1 ms (11.9 to 12.7) | 2.5 ms (2.4 to 2.8) |
| Encoded request | 1.13 MB | 0.25 MB |
| Memory of its `prompt.Pieces` | 2.63 MB | 0.54 MB |
| Bytes in memory for an encoded byte | 2.32 | 2.13 (2.12 to 2.14) |
| Time to add the last turn, p50 | 0.02 ms | 0.02 ms |

The guess for the record of 200 turns was 1 MiB; it has 1.21 MiB. The pieces hold every block twice, decoded and encoded.

## Waiting runs

500 other runs work beside them during a hold of 20 seconds, at about 900 to 970 turns per second in all. Resident memory per
waiting run, untouched:

| History | `GOGC` | 2,000 runs | 5,000 runs | 8,000 runs | 8,000, at the end of the hold | The whole process then |
| --- | --- | --- | --- | --- | --- | --- |
| 200 KB | 100, the default | 906 KB (891 to 939) | 878 KB (876 to 917) | 881 KB (870 to 889) | **1,178 KB** (1,139 to 1,202) | 9.4 GB (9.1 to 9.6) |
| 200 KB | 50 | 772 KB (758 to 784) | 763 KB (748 to 783) | 757 KB (747 to 771) | 896 KB (871 to 907) | 7.2 GB (7.0 to 7.3) |
| 200 KB | 25 | 678 KB (659 to 696) | 679 KB (663 to 679) | 668 KB (663 to 676) | 758 KB (751 to 771) | 6.1 GB (6.0 to 6.2) |
| 24 KB, other machine | 100 | 165 KB (163 to 169) | 169 KB (161 to 169) | 168 KB (162 to 169) | 250 KB (250 to 251) | 2.0 GB |

What the 500 runs that work saw meanwhile:

| History of the 8,000 that wait | `GOGC` | Own work p50 | p99 | Collections in 20 s | Longest pause | Processor time of the collector |
| --- | --- | --- | --- | --- | --- | --- |
| 200 KB | 100 | 0.74 ms (0.68 to 0.74) | **107 ms** (86 to 109) | 2 | 0.18 ms (0.15 to 0.19) | 53 ms/s (49 to 54), 3.8% |
| 200 KB | 50 | 0.69 ms (0.68 to 0.69) | **66 ms** (50 to 71) | 4 (3 to 4) | 0.27 ms (0.20 to 1.16) | 101 ms/s (79 to 111), 7.1% |
| 200 KB | 25 | 0.72 ms (0.72 to 0.73) | **42 ms** (18 to 57) | 8 (7 to 8) | 0.21 ms (0.21 to 0.31) | 195 ms/s (179 to 206), 13% |
| 24 KB, other machine | 100 | 0.50 ms | 5.0 ms (4.1 to 5.3) | 8 (7 to 8) | 0.13 ms (0.12 to 0.13) | 77 ms/s (68 to 78), 5.4% |

The same 500 runs beside more and more of 200 KB, in one run of its own at the default `GOGC`:

| Waiting runs | Own work p50 | p99 | Collections in 20 s | Longest pause | Processor time of the collector |
| --- | --- | --- | --- | --- | --- |
| 100 | 0.71 ms | 9.4 ms (8.4 to 9.8) | 45 | 0.33 ms (0.18 to 3.4) | 58 ms/s (57 to 59) |
| 2,000 | 0.71 ms | 15 ms (15 to 16) | 6 | 0.24 ms (0.20 to 1.0) | 43 ms/s (41 to 45) |
| 5,000 | 0.72 ms (0.72 to 0.74) | **50 ms** (21 to 56) | 3 (2 to 3) | 0.19 ms (0.18 to 0.27) | 48 ms/s (37 to 53) |
| 8,000 | 0.77 ms (0.71 to 0.78) | **107 ms** (87 to 119) | 2 | 0.20 ms (0.20 to 0.22) | 56 ms/s (53 to 58) |

**GT3 fails at the default `GOGC`** at 8,000 runs, as it did at 2,000 in part 1. While the runs come it is below 1 MB; the memory of
the 500 runs that work and the room between two collections take it above. That memory is divided by the waiting runs too, so it
weighs more beside fewer of them: 1.33 MB (1.32 to 1.34) at 2,000 and 1.23 MB (1.21 to 1.24) at 5,000 in the last run above.
With `GOGC` at 50 or 25 it is met here, and the collector takes two to four times the processor time. A history without the decoded
copy of each block would lower the memory in use itself; it was not measured, because no such code exists.

**The p99 of 20 ms holds beside 2,000 long histories and not beside 5,000 or 8,000**, at about the same turns per second. At 8,000
the median stays above 20 ms at each of the three values of `GOGC`. The pauses in which the collector stops the whole program are
at most 1.2 ms there, so they are not the cause. The p99 grows with the memory that the waiting runs hold and falls when
collections come more often. That points at the work of the collector between its pauses, but this was not measured.

8,000 waiting runs of 200 KB need 6 to 10 GB here. Eight hours were not tried, so nothing is known about growth.

## A copy dies

Copies with a plan of 5,000 runs, 1,024 shards, statements of 2 ms, turns of 10 to 30 s, the engine and its service behind every run.
The time runs from the death to the next request of the run. The last column is the least favourable one with one death: one round on
another machine, so its distance from the first column holds the difference of the machines too.

| | One of four dies | Two of four die, 5 s apart | One of four dies, run 51708802329 |
| --- | --- | --- | --- |
| Runs, all and of the dead copies | 15,000 and 3,781 (3,771 to 3,813) | 10,000 and 4,977 (4,976 to 4,985) | 15,000 and 3,752 |
| From the death of its own copy, p50 | 10.5 s (9.8 to 11.4) | 10.2 s (9.8 to 10.3) | 11.6 s |
| p95 | 12.2 s (11.5 to 13.2) | 16.0 s (15.1 to 16.6) | 13.3 s |
| The longest | 12.8 s (12.7 to 13.5) | 17.0 s (16.0 to 17.4) | **14.7 s** |
| From the last death, the longest | the same | 12.0 s (11.0 to 12.4) | the same |
| Runs above 15 s and 30 s from the last death | 0 and 0 | 0 and 0 | 0 and 0 |
| Runs that did not come back | 0 | 0 | 0 |
| Most runs of a copy, of its plan | 100.2% | 100.2% (100.0 to 100.5) | 101.0% |
| Looks for shards, of all statements made, before the death | 0.19% (0.19 to 0.25) | 0.18% | 0.18% |
| The same while the runs are taken over | 0.10% (0.09 to 0.11) | 0.07% (0.07 to 0.08) | 0.09% |

The runs were as many as the copies that stay may have, so the copies that stay reach their 5,000 and a copy that dies has fewer.
A dead copy with 5,000 runs was not measured.

The keepers alone, without the engine, a copy of four that dies right after it renewed its lease:

| Runs of a copy afterwards | Shards found again, p50 | The last shard | Most runs of a copy, of its plan | Looks against 500 turns/s of a copy |
| --- | --- | --- | --- | --- |
| 4,500 | 9.98 s | 9.98 s | 91% (90 to 92) | 0.13% |
| 5,000 | 9.98 s | 11.98 s (10.99 to 11.98) | 100.2% (100.1 to 101.1) | 0.17% (0.14 to 0.21) |

Here the brackets hold all twelve rounds of the four settings, because the length of a turn does not reach this part.

**The three guesses of package `shard`** (`movedAtOnce` 16, `firstClaim` 16, `handOverPause` 0.5 s) meet all their bounds: 15 and
30 s, at most 10% above the plan, below 1% of the statements. The bound of 15 s was met with only 0.3 s to spare in run 51708802329
(the last run after 14.74 s, on an AMD EPYC 7763), and no lost copy had 5,000 runs. So no bound was missed that would ask for other
values, but the room is small on a machine of that kind. Most of the wait is the lease of 10 s. The bounds are met
by all runs; the runs were not told apart by whether a person waits for them.

`statements_per_s_calm` in the result of run 51704260686 is wrong (it is negative): a later count was subtracted. It is put right
after that commit and used nowhere here.

### The longest turn of a shard

A shard goes to another copy when each of its runs has ended its turn. 64 shards with 5 runs each; nine of ten turns take up to a
tenth of the longest one. The time runs from the end of a run's turn to the release of its shard:

| Longest turn | p50 | p95 | Longest | Runs above 1 s |
| --- | --- | --- | --- | --- |
| 1 s | 0.19 s (0.18 to 0.20) | 0.50 s (0.49 to 0.51) | 0.64 s (0.62 to 0.64) | 0% |
| 2 s | 0.40 s (0.30 to 0.45) | 0.99 s (0.95 to 1.03) | 1.16 s (1.14 to 1.20) | 5% (4 to 6) |
| 5 s | 0.82 s (0.76 to 0.93) | 2.3 s (2.3 to 2.5) | 2.9 s (2.8 to 2.9) | 44% (42 to 48) |
| 20 s | 3.4 s (2.2 to 3.6) | 9.7 s (9.5 to 10.0) | 11.6 s (11.4 to 11.7) | 71% (64 to 72) |

The p95 is about half of the longest turn. It passes 1 s when the longest turns pass about 2 s. The lengths are set by the
simulated model, so this says where the border lies and not on which side real turns are: `Lose` stays undecided.

## Prefix

500 runs of 30 turns for each column, compaction at 24,000 tokens. The rounds gave the same tokens, because jobs and count are made up.

| | `anthropic_messages` | with the saver | `openai_chat` | with the saver |
| --- | --- | --- | --- | --- |
| Input tokens per run, with the calls for summaries | 502,109 | 346,950 | 503,129 | 344,253 |
| Of these for summaries | 50,554 | 0 | 50,302 | 0 |
| Saved | | 31% | | 32% |
| Input tokens that are not cached | 67,919 | 33,476 | 67,302 | 32,363 |
| Saved | | 51% | | 52% |
| Output tokens of the summaries, assumed | 1,000 | 0 | 1,000 | 0 |
| Compactions and prunings per run | 2 and 0 | 0 and 1 | 2 and 0 | 0 and 1 |
| Expected cache read share (ME-5) | 86% | 91% | 86% | 91% |

Without the calls for summaries it was 23% to 24% and 47% to 49% in part 1. With the saver no run needed a summary: one pruning was
enough. A third of the calls of these jobs read a file again and another third print 110 lines, so this says nothing about real jobs.

### Pictures

Every third result is a picture of 60 KB. A request may carry 20; from the 21st on, older ones give way.

| | 10 pictures in 30 turns | 30 pictures in 90 turns, without compaction |
| --- | --- | --- |
| Most pictures in a request | 4: pruning takes the older ones away | 20 |
| Requests that left pictures out | 0 of 1,500 | 50 of 4,500, one in each run |
| Expected cache read share, all requests | 79.4% | 96.3% |
| Before the first such request of a run | 79.4% | 96.8% |
| From it on | | 95.6% |
| Largest request | 356 KB | 1.81 MB |

Leaving pictures out costs little of the cache because ten go at once: it happens once in 30 pictures and not at every new one.

## What is left to decide

- **GT3 and N3.** Its first condition, more than 1 MB, is there at the default `GOGC`. A lower `GOGC` meets the bound without other code.
  The deciding run belongs on the production type of server.
- **GT1 beside many long histories**, see above.
- **The decoded copy of each block in `prompt.Pieces`**: 2.32 bytes in memory for each encoded byte at 200 turns.
- **`Lose`, N1, and the levers of the saver one by one** need a real model.
