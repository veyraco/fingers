# Proposal FX-20-1: what the token-saving policy misses in its contract, and one text

**Status: proposed.** Contract files touched: `engine/compact/api.go`, `conformance/texts/`. The code of FX-20 works
without the change; each point says what is lost until then. Nothing in this pull request changes a contract file.

## 1. `PieceInfo` says nothing about the result it stands for

The note of a pruned result names the tool, what the call was about and the size: "This earlier read result of src/a.go
(3 lines, about 3000 tokens)". `PieceInfo` carries only the tokens, so today the note reads "This earlier tool result
(about 3000 tokens)", and a model that needs the text again must find the call itself. It can: the call stays in the
transcript in front of the note.

Proposed, all set for a tool result only:

```go
	Tool   string // the tool that was called
	Target string // what the call was about, as its plan names it
	Lines  int    // lines of its text
	Images int
	Failed bool
```

`ee/saving` already writes the whole note from these facts (`resultFacts`), and `conformance/context/prune.json` tests it.

## 2. A `Saver` is not told when the context was rebuilt

The note of a repeated read says that the text stands further up. After a compaction that is no longer true. `Saver` has
no method for it, so `ee/saving` has one of its own, `ContextRebuilt()`, and the wiring has to find it with a type
assertion on `interface{ ContextRebuilt() }`. After its own pruning the `Saver` forgets the reads by itself.

Proposed: `ContextRebuilt()` becomes a method of `compact.Saver`, and `SaveNothing` does nothing in it.

## 3. When `full` is set

The contract says that `full` is empty when the body is complete. Then an output of 5,000 short lines that the tool host
did not have to cut is never trimmed, although that is the usual case: the old code wrote such an output to a file and
named the file.

Proposed text: "full is where the unshortened body can be fetched again; it is empty when it cannot be fetched." The
wiring then stores a long result as an object of the run and gives that reference.

## 4. The price of a plan

`PlanPrune` returns the edits only. `(*saving.Saver).Plan` returns them with the tokens they free and the tokens the
provider has to cache again. The decision already weighs both, so nothing depends on this; a contract that returned the
two numbers would let the run record them.

## 5. The text "No prior history."

When a turn is split and nothing stands before it, the stored summary begins with this line. The model reads it, but it
has no file under `conformance/texts/`; `engine/compact/policy` holds it as a constant.

Proposed: `conformance/texts/compaction/no_prior_history.txt`, taken from
`packages/coding-agent/src/core/compaction/compaction.ts` 981, and `texts.Get` in place of the constant.

## If it is refused

Points 1 and 4 cost some clarity. Points 2 and 3 can be met by the wiring as described. Point 5 leaves one text outside
the folder.
