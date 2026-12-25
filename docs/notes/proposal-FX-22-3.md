# Proposal FX-22-3: a conversation is held once

**Status: accepted, applied by [FX-55](../built/FX-55.md).** File touched: `prompt/pieces.go` (FX-16).

## What is missing

A message is to be held once: as its encoded piece and a small index entry, never as a decoded block after its turn.
The engine does that; `Run.Transcript` reads the journal. But `prompt.Pieces` keeps the decoded blocks beside the
pieces, for the whole run, without the bytes of images. So a conversation takes about twice its size, and the bound of
1 MB per waiting run is reached at half the conversation.

It keeps them because `dialect.Fit` wants the whole transcript whenever something is encoded, although everything
before the last answer comes out as before.

## The change

`Fit` has rules for single blocks, and rules for an answer with everything up to the next answer. So what it returns
for the blocks in front of the last answer never changes. `Pieces` can keep the blocks from the last answer on, hand
only those to `Fit`, and drop the older ones once they are encoded. Everything it does with the older ones today is
counting them.

A test proves it: over the conversations of `conformance/dialect`, the bytes of a transcript that was added block by
block are those of `Reset` with all of it.

`Reset` gets all blocks from its caller and is not affected.

## Who is affected

Only `prompt`. No signature changes.

## If it is refused

Everything works, with about twice the memory per run. A run that waits for long gives up its pieces when memory is
short (FG55).
