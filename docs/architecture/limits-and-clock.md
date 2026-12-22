# Limits and clocks

**This is the one page that states numbers.** Other pages and comments link here. **Status: values, not enforced yet.**
A value marked "guess" waits for a measurement ([notes/bench](../notes/bench/README.md)).

## Limits

All are configuration with these defaults.

| Limit | Default | Source |
| --- | --- | --- |
| Run shards of an installation | 1,024, fixed when it is created | FG29, guess |
| Lease: length, renewal, own stop | 10 s, 3 s, 7 s | FG29 |
| Runs of one engine copy: planned, most | 5,000, 8,000 | FG48, guess |
| Memory of a copy: limit, no new shards above | 12 GiB, 70% | FG48 |
| Reading calls of a run at the same time | 10 | RC19, guess |
| Turns of a run | 200 | FG45, guess |
| Same call, same arguments, same result | Warning at the 3rd, stop at the 5th | FG47, guess |
| Returns to the model after a failed proof check | 2 | FG12, guess |
| Tool calls of one script in a sandbox | 200 | TL18 |
| Wait for the memory core | 300 ms | FG25 |
| Length of a live frame | 50 ms | FG24, guess |
| Repeats of a model call | Growing random waits up to 5 minutes, only before the first byte of an answer | RC74, guess |
| Compaction | The threshold of the model record; without one, 75% of the window. Never above the window minus a reserve; the reserve is the smaller of 16,384 tokens and a quarter of the window | FG26, GR617 |
| Token estimate before a provider reported usage | 4.0 bytes per token | GR608, guess |
| Token estimate of an image before usage is reported | 1,400 tokens | GR608 |
| Learned token factors of an organization | One counter per organization on an engine copy, dropped 10 minutes after its last run there ended | GR608 |
| Arguments of one tool call | At most 524,288 bytes and at most 65,536 JSON values | GR612 |
| Time limit of a `bash` call in a server run | 600,000 ms | GR618, guess |
| Time limit of a `bash` call from the command line | 2,147,483,647 ms, which is no limit in practice | GR618 |
| Time limit of a call of the six file tools | 120,000 ms | GR618 |
| Largest image `read` returns (`limits.maxImageBytes`) | 3,750,000 bytes, which is 5,000,000 characters of base64 | GR620, guess |
| Notice to the model that a limit is near | At 80% | FG45, guess |
| Limits that cannot be asked | Running work goes on for at most 15 minutes, then parks | RC113 |
| Stop of a run | Takes effect within 2 s | FG54 |
| Planned hand-over of a copy | At most 60 s, at the end of a turn | FG29 |
| Long lifetime of the two stable cache marks | When the gap between requests is 5 to 60 minutes | WI36 |

An order brings two limits of its own: the held time of all its attempts together, and the longest one run may take.

## Constants

| Constant | Value | Why it is fixed |
| --- | --- | --- |
| `journal.MaxEntryBytes` | 1 MiB | A larger tool result becomes an object |
| `core.ToolKeyMaxLen`, `core.ToolKeyBytes` | 128, 43 | Text and binary form of a tool key; owners store them |
| Depth of JSON that `core.CanonicalJSON` accepts | 512 levels | A deeper document is refused instead of using up the stack |
| `runstate.ContractVersion` | 1 | The version of the stored state |
| `stepwire.MaxDetailBytes` | 256 | The longest text in an error of a model step |
| Value of the header `Veyra-Options` | At most 4,096 bytes | A larger one is refused before it is sent (GR605) |
| `sse.MaxEvent` | 4 MiB (4,194,304 bytes) | The largest server-sent event the splitter holds; a larger one is an error (GR636) |
| Request line of `toolhost.v1` | At most 4 MiB (4,194,304 bytes) | The host skips a longer one (GR624) |
| Answer line of `toolhost.v1` | At most 8 MiB (8,388,608 bytes) | A client treats a longer one as a damaged stream (GR624) |
| Range of `limits.maxBytes` | 1 to 262,144 | With the next row, it makes every valid answer fit its line (GR624) |
| Range of `limits.maxImageBytes` | 1 to 4,500,000, which is 6,000,000 characters of base64 | As above (GR624) |
| Diff in the answer of `edit` | At most 262,144 bytes, cut at a line end | It is for a person to read (GR624) |
| Fault of `toolhost.v1`: text, whole line | At most 1 KiB, 4 KiB | The host cuts a longer reason (GR624) |

## Held time

Held time is how long a run holds its place (FG41, FG42).

- It begins when the run gets a place and ends when it gives it back. A parked run holds none.
- Every begin and end is a time of the store's clock, never of an engine process.
- When a copy dies, its interval ends at its last sign of life: the later of its last journal entry and its last lease
  renewal. The next interval begins with the new holder. The gap counts for nobody.

## The steady clock

Leases, waits and limits inside the engine are measured on `core.Clock.Steady`. It never goes back, and it goes on
while the machine sleeps, so a copy that slept knows that its lease is over.

On Linux it is the kernel's clock that counts suspended time. Elsewhere a fallback adds the gaps between the wall clock
and the monotonic clock. That is good enough for a trial on a laptop and **not valid for leases**:
`core.SteadyCountsSleep` reports false there, and an engine that shares its work with other copies must refuse to start.

The wall clock is for display and for fields of records. No rule of the engine depends on it.
