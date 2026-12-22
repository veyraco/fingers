# Proposal FX-18-2: three corrections to documents

**Status: proposed, not applied.** Files touched: `docs/port/MAP.md`, `NOTICE`, `tools/PROTOCOL.md`. FX-18 does not own
them.

## Terminal codes stay in the output of `bash`

The row of `fingers-tools` `text` in `docs/port/MAP.md` says "ANSI sequences are removed (TS7)". The vector
`colour-codes` of `conformance/tools/bash.json` holds the opposite: the old tool gives them to the model as they are.
FX-18 follows the vector. Either the sentence goes away, or removing them becomes a deviation with vectors of its own.
Then FX-23 calls `split_unfinished_ansi` and `strip_ansi` in front of the accumulator; both are ready.

## Two notices

`edit/line_diff.rs` is a port of the algorithm of jsdiff (BSD 3-Clause, Kevin Decker), and `text/ansi.rs` takes its
rules from ansi-regex and strip-ansi (MIT, Sindre Sorhus). Both files hold the full notice. A program that is given out
without its source has to carry them too, so `NOTICE` should name both.

## The grouped form in the protocol

`tools/PROTOCOL.md` names the two search forms. For somebody who reads only that document, one sentence helps: in the
grouped form the byte limit counts the text in that form, the path lines included.
