# The journal

**Status: contract only.** `journal/api.go` and the entry bodies in `proto/veyra/fingers/journal/v1/journal.proto`
exist. The codec, the sealer, `Fold`, `Pack`, `Unpack` and the in-memory store do not. Decisions: FG27, FG34, FG36,
FG46, FG52, S-072, FP5, FP6.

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
| 6 | flags | "Private data was read" and the hosts reached |
| 7 | sdk | One batch of opaque session entries of a vendor's SDK |
| 8 | park | Reason, due time, saved files |
| 9 | close | Outcome, evidence, totals |
| 10 | session | Session entries kept byte for byte |

The transcript is neutral, so a run can go on with a model of another request family. Images are references: the
bytes are stored once per run under their hash.

Kind 10 carries what a session file holds and no other kind says. Any of the eleven entry types of a session file,
version 3, fits into it unchanged.

## The epoch rule

The journal has no transactions. A new holder of a run writes an `open` entry under its higher epoch, and names in it
the last position it accepted. A reader goes through the entries in the order of epoch and number, and ignores the
entries of an older epoch beyond the position that a later `open` names. What an old holder writes too late is
therefore never part of the run.

## Sealing

A body is its Protobuf message, compressed, then encrypted under the organization's data key. The position and the
kind are bound into the seal, so a body cannot be moved to another place in any journal.

## Stop and steer

A message to a running run is stored in the table of signals, and the run row counts it (`SignalSeq`). The holder
reads the table when it is woken for a signal, when its sweep names the run, and once after a takeover or a resume. It
writes the `steer` entry and then acknowledges (`runstate.Store.AckSignals`). A lost wake-up therefore delays a stop
and never loses it.

## After the run

`Pack` writes the accepted entries as one record, `runrecord.v1`: JSON lines that carry the position of the entry they
come from. The record is lossless: `Unpack` gives back every accepted entry.
