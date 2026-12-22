# Proposal FX-19-1: what a session made from a run cannot hold

Two points, for the owners of `conformance/DEVIATIONS.md` and of the interface of `session`.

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
