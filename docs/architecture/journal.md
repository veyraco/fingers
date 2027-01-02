# The journal

**Status: built, except a durable store.** Package `journal` holds the contract (`api.go`), the codec of the bodies, the
sealer, the epoch rule, the record of a closed run and the sweeper; `journal/mem` is the store in memory that tests and
trials use. A platform brings its own durable store. Decisions: FG27, FG34, FG36, FG46, FG49, FG52, RC85, RC94, S-040, S-072,
FP5, FP6, TL18.

The journal is the append-only record of a run, and the truth a run is resumed from. The engine is its only writer.
A turn makes two writes: the model's answer, before any tool that changes something, and the tool results after.

## Entries

| Kind | Name | Holds |
| --- | --- | --- |
| 1 | open | Copy, reason, last accepted position, attempt, manifest hash; at a start also what the run starts with |
| 2 | answer | The answer in neutral blocks, its usage, and the key and digest of each tool call |
| 3 | results | The tool results of one turn |
| 4 | steer | The stop and steer messages that were applied |
| 5 | compacted | The summary and the facts added by code |
| 6 | flags | "Private data was read" and the hosts reached; or, alone, how many machines were replaced |
| 7 | (reserved) | Reserved for ever: it held session entries of an external loop. A journal that holds an accepted entry of this kind is refused like one with kind 12 |
| 8 | park | Reason, due time, saved files |
| 9 | close | Outcome, evidence, totals, what the rows of the run and its order get in the step after it, and the numbers, the limit and the failure that the end hands over |
| 10 | session | Session entries kept byte for byte, and the large pictures that were taken out of them |
| 11 | script_calls | Tool calls that code in the sandbox or a script made while a call of the model ran, and their results; they stand under the turn and number of that call |
| 12 | (reserved) | Reserved for ever: it was the start of an external loop. A journal that holds an accepted entry of this kind is refused with an error when it is read, and nothing of it is run or changed. No new kind takes the number |
| 13 | move | One move of a host's procedure, written before it is carried out: its calls, opening, points or question, and the notices that stood in front of it. The calls of a move are then in an `answer` entry that names the move and no model |
| 14 | withdrawn | What an answer that had begun and was thrown away used: the turn, the call, the connection, the model, the usage and `silent`, which says that the step ended in silence. It is also written for a step that ended in silence before any answer had begun, then with no tokens. No text and no call. It is no turn and no part of the conversation; only the totals, the report of the run and the count of silences read it |

The transcript is neutral, so a run can go on with a model of another request family. Images are references: the
bytes are stored once per run under their hash.

Kind 10 carries what a session file holds and no other kind says. Any of the eleven entry types of a session file,
version 3, fits into it unchanged.

A flags entry that holds only `machines_replaced` is the line "machine replaced" (FG39): the host took back the machine
of the run's sandbox, or the engine gave up one that did not answer or one whose command asked for an act that has to run
on a machine that stays, and the run went on with another. It is for the people who look after the installation: no
model, no export of a session and no run page reads it.

Kind 11 is no part of the conversation: the model saw neither the calls nor their results. Its calls have the numbers from
32,769 on, which no call of a model reaches, and their rows and keys are those of any other call.

## Fields that came later

An old journal is always read: a field or a kind is only added, and never changes its number or its meaning. What a missing
field says stands here. The version before these fields wrote the two files in `journal/testdata`; they are read, packed and
unpacked without a difference.

| Field | An entry without it |
| --- | --- |
| `Open.start.gap_seconds` | Nobody knows the usual gap between two requests, so the marks of the cache keep their default lifetime |
| `Open.lost_part` | Not known whether entries were lost. A loss is then found only by what is left and by what the row of the run names |
| `Answer.pool` | The engine knew of no pool. A run that is taken up starts as its manifest says |
| `Open.start.private_read`, `hosts` | The run started without flags. Flags are only added (FG51) |
| `Open.start.opening`, `opening_cut` | The run opened with its order alone |
| `Answer.usage.ai_credits_milli` | Nobody said how many AI credits the step used. A zero that is there says that it used none |
| `Results.results.aborted` | A tool gave the result. The engine marks each result that it wrote itself, and only the mark says so |
| `Results.results.replaces` | The result replaces no other one and stays as any result does |
| `Results.results.wait_for` | The run waits for no order |
| `Compacted.calls` | The entry says nothing about the model calls that were made for the summary |
| `SessionEntries.pictures` | Every line is whole. The export puts the pictures back into their lines, and refuses an entry whose picture the host does not have |
| `Close.order_state` and the fields behind it | The entry is older than them. What the rows get then follows from the outcome |
| `Close.report`, `limit`, `failure` | The numbers of the end, the limit that ended the attempt and the error that did are not known |
| `Flags.machines_replaced` | No machine was replaced, or the version did not say it |
| `ScriptCalls.calls.origin` | Not known whether a script or the code of a command asked. It is not read as the model's loop, and a number that no such call can have is refused |

An older version refuses a journal with a kind that it does not know, and keeps the bytes of a field that it does not know.

## Reading and writing

| To do this | Use |
| --- | --- |
| Make the body of an entry, or read one | `EncodeBody`, `DecodeBody` |
| Seal a body for its position, or open it | `NewSealer`, then `Seal`, `Open` |
| Rebuild a run: read, open and apply the epoch rule | `Load` |
| Find the stop and steer messages that are still to be applied | `Unapplied` |
| Store the record of a closed run, and read it again | `Pack`, `Unpack` |
| Drop the journals of closed runs | `Sweeper` |

Three rules for a writer:

1. **One writer, one entry at a time.** The next entry starts when the store has confirmed the one before it. The first
   entry of a run has the number 1.
2. **A repeated append sends the same sealed bytes.** Sealing again gives other bytes, because the nonce is random, and a
   position is written once.
3. **An entry has a largest size**, `MaxEntryBytes`, measured sealed. A body above it is an error and is never split:
   the content goes to the object store and the entry carries its reference.

## The epoch rule

The journal has no transactions. A new holder of a run writes an `open` entry under its higher epoch, and names in it
the last position it accepted. What an old holder writes after that is never part of the run.

`Fold` applies the rule backwards. It begins at the last entry of the newest epoch and goes to the entry before it; at
an `open` entry it goes to the position named there. What it does not meet on this way does not count.

```
stored      1/1 open   1/2   1/3   2/2 open (after 1/1)   3/3 open (after 1/2)   3/4
the chain   1/1        1/2                                3/3                    3/4
```

Copy 2 took over after `1/1`, but its `open` entry was slow. Copy 3 read the journal without it, saw `1/2`, and goes on
from there. Then the slow entry arrives, and a late `1/3` of copy 1. Number 2 now stands under two epochs, so the
numbers alone cannot tell which one counts; the position in the newest `open` entry does. That is why `Fold` needs the
bodies of the `open` entries plain. `Load` opens them.

A gap in the chain is an error. The run must not go on, because a confirmed entry is gone.

## Sealing

A body is its Protobuf message, compressed with zstd, then encrypted with AES-256-GCM under the organization's data key.

| Bytes | Holds |
| --- | --- |
| 1 | Format, `1` |
| 4 | Version of the data key, big-endian |
| 12 | Nonce, random |
| the rest | The encrypted zstd frame, then its tag of 16 bytes |

Organization, run, epoch, number and kind are bound into the seal (41 bytes, big-endian, in this order). So a body cannot
be moved to another place in any journal, and one changed byte is noticed.

- The nonce is never made from the position: two copies may seal different bodies for the same number.
- The sealer keeps no key and no text between two calls. A key that the key ring has dropped is gone.
- When the key ring says that a version was never made or was destroyed (`port.ErrNoKeyVersion`), the body never opens again,
  and the error is an `ErrSealed`, as for a damaged one. Every other error of the key ring is passed on as it is: the key may be
  there the next time.
- The text of a steer message is sealed with `SealSignal`. It has no position, so it is bound to the position zero,
  which no entry has.

`journal/internal/zstd` writes the frames. It is a small part of the format: every zstd decoder reads its frames, and it
reads only its own. It repeats earlier bytes by reference but does not code the remaining ones, so its frames are
larger than those of a full encoder.

## Stop and steer

A message to a running run is stored in the table of signals, and the run row counts it (`SignalSeq`). The holder
reads the table when it is woken for a signal, when its sweep names the run, and once after a takeover or a resume. It
writes the `steer` entry and then acknowledges (`runstate.Store.AckSignals`). A lost wake-up therefore delays a stop
and never loses it. A message stays in the table until the journal is dropped; `Unapplied` leaves out those that a
`steer` entry already names.

`SizeGrew`, which says that the work grew above the approved size, and `FinishSmaller`, which keeps that size, are
signals of the same table. The `steer` entry for `SizeGrew` is written in front of the park entry, and only then may the
row count the signal as applied. The model reads nothing of it.

## After the run

1. `Pack` writes the accepted entries as one record, and the caller stores it as an object.
2. `Store.Close` puts the journal on the work list. It comes second: from then on the journal may be dropped.
3. `Sweeper` drops the journal and its signals some time later (`KeepClosed`).

With `Sweeper.Ready` the first two may change places: the list then also shows which journals still have to be packed, and a
copy that dies between the two loses no record. `Ready` is asked before each drop. It says that the row of the run shows its end
and that the record is stored; what is missing it may do, and answer no until a later pass. A journal that is not ready stays
on the list. The life cycle supplies it (`lifecycle.Lifecycle.Ready`): it lists the journal right after the close entry, before
the row, and packs after the row. A listed journal goes only when the run has ended and the object `lifecycle.RecordKey` is
there; a record that is missing is packed then, so a copy that died before it packed loses nothing. A copy acts only on the
journals of the run shards that it holds. It learns the shard from the row of the run, so every copy reads the row of every
listed journal. The one exception to the need for a record is a run that stands at `runstate.MaxTries`, because reading its
journal can kill the copy. Without a record, its journal is not read, so nothing is packed or salvaged: it is dropped unread
after the history days of its organization, and `Stats.NotRead` counts it.

The journal store may refuse the listing. The end of the run tries it for 30 s, and then the run ends all the same. The write
that ends it then marks the row of the run (`runstate.RunRow.JournalNotListed`), so an end without this failure writes nothing
more. The packing lists the journal too, but it gives up after 10 minutes, and it is lost with its copy. So each pass of the
sweeper begins with `Sweeper.Relist`, which the life cycle supplies as well (`lifecycle.Lifecycle.Relist`):

1. It reads the marked runs (`JournalsNotListed`) and takes those of the shards that its copy holds.
2. It lists the journal of each, and only then takes the mark away (`NoteListed`). A copy that dies between the two leaves the
   mark, and a second listing changes nothing. The mark also stays when only the packing listed the journal; the next pass takes
   it away.
3. A journal that is refused again keeps its mark. It holds up neither the others nor the pass, whose error names it.
4. A listing that hangs takes up to 10 s, and after a minute a pass begins with no further one. The next pass of the same copy
   goes on behind the last run that this one came to, and comes to the runs before it at its end. So listings that hang do not
   keep the others from their turn. The place is kept in memory: a copy that starts again begins at the front.

A program that sets `Ready` of a life cycle sets `Relist` too. Without it the mark is written and nobody acts on it.

### A journal that cannot be read whole

`Pack` refuses a journal with a gap, with an entry whose seal does not open, or with a body that it cannot read. No later try
helps there. A journal that lost only its last entries has no gap, so `Pack` takes it. The life cycle therefore compares its
last entry with the position that the row of the run names (`LastEpoch`, `LastNumber`). A journal that ends before that
position is broken too: all that is left becomes the record, and the second object has only its header line.

A broken journal must not stay either: no rule on deletion would ever reach entries that no list names. So the life cycle
does this for every run that has ended, also for one that a person stopped and that ended by its row alone. The exception
is a run at `runstate.MaxTries`: its journal is not read, so it is neither packed nor salvaged, and it is dropped unread
after the history days (`Stats.NotRead`).

1. It lists the journal at the end of the run, also when the journal took no entry.
2. `Salvage` divides the entries. Those that can be read become a complete `runrecord.v1`. An entry that cannot be read goes
   byte for byte into a second object beside the record (`lifecycle.UnreadableKey`), under the same key of the organization.
   The host gives both objects the same days of history.
3. The second object is stored first, then the record. So where there is a record, the second object is there too, and
   `Ready` asks for the record alone. A copy that dies between the two loses nothing: the next sweep writes both again, with
   the same bytes.
4. `Stats.Unreadable` counts the run and `Stats.LastUnreadable` names it. The program that runs the copy raises the alarm.
5. Only then does the sweeper drop the entries and the signals. A journal without any entry goes at once; when the row names an
   entry, that is an alarm too.

A journal that packs whole but has an accepted open entry with the mark of a restart (`Open.lost_part`) is counted in
`Stats.Unreadable` too: once, when its record is first written. Its record is the normal one, and there is no second object.
For packing, the close entry of the restart does not take the mark back.

An error of the store, of the key ring or of the read of the row is none of this. It may be gone the next time, so nothing is
divided and the journal stays on the list. The one exception is `port.ErrNoKeyVersion`: the key ring knows that the version was
never made or was destroyed, so the entry counts as one that cannot be read. Its bytes stay sealed in the second object. A
record that is stored already is never replaced by a part of the journal.

Dividing needs a key of the organization that still works, because `port.Objects` encrypts both objects under it. When all keys
of an organization are gone, a store that encrypts takes neither object: nothing is divided, no alarm is counted, and the
journal stays on the list while the sweep reports the error at every pass. So whoever erases an organization must delete its
journals and objects before its keys, or together with them.

The second object has the format `unreadable.v1`, one JSON object per line. The first line says what is wrong, and it is there
also when an entry is only missing and none is unreadable, because a record has no place for that:

```json
{"format":"unreadable.v1","organization":"11111111-1111-4111-8111-111111111111","run":"22222222-2222-4222-8222-222222222222","entries":1,"cause":"..."}
{"epoch":1,"number":2,"kind":2,"at":"2026-01-01T00:00:02Z","body":"AQAAAAE..."}
```

`body` is the sealed body in base64, exactly as the store had it. Entries of an old holder that the epoch rule leaves out are
left out of the record here as well, but only as long as the chain, followed back from its end, has no gap. Behind the first
gap nobody knows which of them counted, so all that can be read stays.

`Unpack` gives back every accepted entry with its position, kind, time and body, for a run that is opened again. The
bodies are sealed anew. A record that is cut off or lost a line is an error, never a shorter run.

## The record: `runrecord.v1`

JSON lines, one object per line. The first line is the header, with the number of entries. Every other line carries
`epoch`, `number`, `kind` and `at` of the entry it comes from. An entry gives one or more lines, next to each other. When
there are several, each of them says how many in `lines`, so a lost or repeated line is noticed.

| Type | Comes from | Holds |
| --- | --- | --- |
| `meta` | the header; kinds 1, 3, 6, 8, 10, 11, 13, 14 | What is not a message of the run: `open`, `results`, `flags`, `park`, `session`, `script_calls`, `move` or `withdrawn`. The `open` part of a first entry has the parts of the run's opening with their texts, earlier messages among them |
| `message` | kinds 1 and 2 | The memory core, the order, and each answer of the model |
| `tool_call` | kind 2 | One call. The answer marks its place with a part of the type `tool_call`, in the same order |
| `tool_result` | kind 3 | One result. Kind 3 adds a `meta` line when flags or notices came with the results |
| `approval` | kind 1 | A run goes on after it had waited for a person. `answers` names the `park` entry |
| `correction` | kind 4 | One stop (`kind` 1) or steer (`kind` 2) message that was applied |
| `compaction` | kind 5 | The summary and the facts added by code |
| `close` | kind 9 | Outcome, evidence, totals, what the rows get, and the numbers, the limit and the failure of the end |

**The outcome of a run comes from its row in the run store, never from the record.** A stopped run can be packed without a
`close` entry.

One run with a line of every type (hashes are shortened here):

```jsonl
{"type":"meta","record":{"format":"runrecord.v1","organization":"11111111-1111-4111-8111-111111111111","run":"22222222-2222-4222-8222-222222222222","entries":8}}
{"type":"meta","epoch":1,"number":1,"kind":1,"at":"2026-01-01T00:00:01Z","lines":3,"open":{"copy":"33333333-3333-4333-8333-333333333333","reason":1,"attempt":1,"manifest":"0a0b0c0d","interval_segment":1,"start":{}}}
{"type":"message","epoch":1,"number":1,"kind":1,"at":"2026-01-01T00:00:01Z","lines":3,"message":{"role":"system","name":"memory_core","content":[{"type":"text","text":"Reports are in English."}]}}
{"type":"message","epoch":1,"number":1,"kind":1,"at":"2026-01-01T00:00:01Z","lines":3,"message":{"role":"user","name":"order","content":[{"type":"text","text":"Summarise the report."}]}}
{"type":"message","epoch":1,"number":2,"kind":2,"at":"2026-01-01T00:00:02Z","lines":2,"message":{"role":"assistant","turn":1,"call":"44444444-4444-4444-8444-444444444444","connection":"55555555-5555-4555-8555-555555555555","family":"openai_chat","model":"example-model","content":[{"type":"text","text":"I will read it."},{"type":"tool_call"}],"stop_reason":2,"usage":{"input":1200,"cached_input":1000,"output":40}}}
{"type":"tool_call","epoch":1,"number":2,"kind":2,"at":"2026-01-01T00:00:02Z","lines":2,"tool_call":{"turn":1,"number":1,"provider_id":"call-1","tool":"read","arguments":"{\"path\":\"report.md\"}","key":"v1:11111111-1111-4111-8111-111111111111:22222222-2222-4222-8222-222222222222:1:1:1","digest":"0c0d0e0f","effect":1,"scope":1}}
{"type":"tool_result","epoch":1,"number":3,"kind":3,"at":"2026-01-01T00:00:03Z","lines":2,"tool_result":{"turn":1,"number":1,"status":1,"text":"Sales rose.","label":1}}
{"type":"meta","epoch":1,"number":3,"kind":3,"at":"2026-01-01T00:00:03Z","lines":2,"results":{"turn":1,"private_read":true}}
{"type":"correction","epoch":1,"number":4,"kind":4,"at":"2026-01-01T00:00:04Z","correction":{"signal":"66666666-6666-4666-8666-666666666666","kind":2,"text":"Add the costs.","sent_by":"person-1"}}
{"type":"compaction","epoch":1,"number":5,"kind":5,"at":"2026-01-01T00:00:05Z","compaction":{"through_turn":1,"summary":"The report was read.","open_points":["costs"],"files":["report.md"]}}
{"type":"meta","epoch":1,"number":6,"kind":8,"at":"2026-01-01T00:00:06Z","park":{"reason":1,"due_at":"2026-01-02T00:00:00Z","interval_segment":1}}
{"type":"approval","epoch":2,"number":7,"kind":1,"at":"2026-01-01T00:00:07Z","open":{"copy":"33333333-3333-4333-8333-333333333333","reason":2,"last_accepted":{"epoch":1,"number":6},"attempt":1,"manifest":"0a0b0c0d","interval_segment":2},"answers":{"epoch":1,"number":6,"reason":1}}
{"type":"close","epoch":2,"number":8,"kind":9,"at":"2026-01-01T00:00:08Z","close":{"outcome":1,"evidence":"evidence-1","totals":{"turns":1,"tool_calls":1,"input":1200,"cached_input":1000,"output":40}}}
```

- **The record is lossless.** `Pack` reads the lines of each entry back. If they do not give every byte of the body, for
  example because a newer version wrote a field that this one does not know, the first line of the entry also carries
  the whole body, `body`, in base64. `Unpack` then takes that.
- A field that is empty or zero is left out. Ids are UUIDs, hashes and digests are hexadecimal, `opaque` and `signature` are
  base64. Numbers such as `status` or `reason` mean what they mean in the journal.
- An entry of a session file is kept as the text of its line.
- What a person decided is not in the journal, only that the run went on; a comment comes as a `correction`. An
  assessment given after the run is stored by the host, and a record is never written again.
- A reader refuses a field it does not know. A change of the format is a new version with a converter.
- The record is plain text. `port.Objects` encrypts it. The caller names the object. The life cycle stores it compressed:
  `NewRecordWriter` writes Zstandard frames of at most 1 MiB of text each, and `NewRecordReader` reads them. It takes a
  record that was stored plain as well, which it tells apart by the first four bytes, so `Unpack` and `RecordRef` read both.
