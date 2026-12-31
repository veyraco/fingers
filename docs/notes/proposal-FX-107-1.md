# Proposal FX-107-1: the journal says that a machine was replaced

**Status: ordered with the job and applied by FX-107** ([FX-107.md](../built/FX-107.md)).

## What changes

`proto/veyra/fingers/journal/v1/journal.proto`, message `Flags`, gets one field:

```
uint32 machines_replaced = 3;
```

The engine writes a flags entry that holds only this number: how many machines the run lost and got another for since
the line before it.

## Why

A run on a machine that the host may take back goes on without a word to the person. Support has to see afterwards that
it happened.

## Why a field of kind 6 and not a kind of its own

An older version refuses a journal with a kind that it does not know. It reads a journal with a field that it does not
know, keeps its bytes, and sees a flags entry with no flags, which adds nothing to what a run has read.

## Who is affected

- A reader of the journal or of the record: one more field, absent in every older journal.
- The record (`runrecord.v1`): `flags.machines_replaced`, left out when it is zero.
- Every implementation of `engine.LostWork`: the method `NoteReplaced`.
