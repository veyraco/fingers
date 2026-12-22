# Proposal FX-19-1: what a session made from a run cannot hold

Four points, for the owners of `conformance/DEVIATIONS.md` and of the interface of `session`, for the job that
builds `engine/compact`, and for the job that writes `KindSession` entries.

## 1. New entry for DEVIATIONS.md

`session/journal.go` writes these two texts. No frozen text exists for them, because the frozen code never made
a session from a journal.

> ## DV-46
>
> **A session made from a run's journal names what the journal does not hold.** Decision: FX-19.
>
> - Legacy: none. A session file holds every image and every result inside itself.
> - Engine (`session.FromJournal`): a journal holds an image, and a result too large for an entry, as a
>   reference to an object of the host. In their place the session has a text part:
>   - a result: `[This result is not in the session: it was too large for the journal of the run.]`
>   - an image: `[An image is not in the session: the journal of the run only names it.]`
>
>   Without them a model that goes on with the session would see an empty result, and take it for the truth.
> - Unchanged: requests of a run, and session files written by the command line.
> - Corpus: none. `session/journal_test.go` holds both texts.

## 2. The signature of FromRunRecord

`FromRunRecord(rec io.Reader, s journal.Sealer)` cannot do two things it is asked for:

- **Say whose record it is.** `journal.Unpack` takes a `journal.Ref`, and a sealer opens an entry only at its
  place. The function has to read the organization and the run from the first line of the record. A function of
  `journal` that returns them is needed.
- **Put images inline** (`docs/port/MAP.md`, section 7, point 5). The bytes are not in the record. It would take
  one more argument, a function that returns the bytes of an object, or nil for the texts above.

Until this is settled, `session.FromJournal` does the conversion and the two texts stand for the objects.

## 3. The facts that code adds to a compaction

In a run, code adds the plan, the open points, the changes made and the files to a compaction, because they must
not depend on the summary (FG26). `FromJournal` writes them into the member `details` of the compaction entry, and
`Project` does not read it. Whoever goes on with an exported session therefore does not know which changes were
already made.

The text in which a model reads these facts is not fixed yet, and this package does not make one up. The job that
fixes it (`engine/compact`) also puts it into the summary that `FromJournal` writes, so that a session says what
the run said.

## 4. Edits and labels of a message with a new id

A journal can carry a `context_edit` or a `label` whose `targetId` names a message that the journal holds as an
answer, a result or a steer message. `FromJournal` gives that message a new id, and the journal does not hold the
old one. The entry then has no effect: a label is lost, and content that an edit took out of the model's view comes
back.

`FromJournal` cannot repair this. The job that writes `KindSession` entries has to, for example by keeping the old
id of such a message beside it, or by carrying the message itself as a session entry.
