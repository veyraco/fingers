# Proposal FX-31-1: pictures in a session that is carried on

**Status: accepted, answer A.** A picture of more than 64 KiB becomes an object with a reference. The export gives back the
same bytes. A line that is still too large makes the import fail as a whole and is named. The new list in the body of
`journal.KindSession` comes with FX-50; `session.Carry` and the exporter with part 2 of FX-31, the command line. The package
`rpc` carries no sessions.

## The question

A session file holds its pictures inline, as base64. `session.Carry` turns the entries of an older session into bodies of
`journal.KindSession`, byte for byte. A sealed body of more than `journal.MaxEntryBytes` (1 MiB) is refused by the store
with `journal.ErrTooLarge`. Base64 of a picture hardly compresses, so a message with about 750 KB of pictures cannot be
carried (`docs/built/FX-24.md`, "Open point: a large message cannot be carried"). A managed prompt may have 20 pictures.
The same holds for a checkpoint: `rpc` reads one of up to 512 MiB and hands its entries to the Host, which has to keep them.

What becomes of such a message?

## What each way means

| | A: the picture becomes an object | B: a larger entry | C: the picture is left out |
| --- | --- | --- | --- |
| What is stored | The entry with a reference in place of the base64, and the picture beside it, as for a new message | The entry as it is | The entry with a text in place of the picture |
| The session after an export | The same bytes: base64 has one form, and the reference has the place | The same bytes | Another conversation |
| What the model sees | The same | The same | Less than before, and the provider cache is lost |
| What changes | `session.Carry` gets a way to store an object; the body of `KindSession` gets references with their places; the exporter puts them back | A limit that every store relies on | A new text |
| Risk | An object is written before its entry and can stay behind, so a sweeper has to know it | Memory of every reader of a journal, and stores that hold an entry in one row | A person asks about a picture that is not there |

## If A is accepted

1. The body of `KindSession` gets a list: for each picture the number of the entry, the place of its base64 text in the line,
   and the reference of the object with its size and hash. The line is kept without these texts.
2. `session.Carry` takes a function that stores an object, writes each picture of more than 64 KiB through it, and returns the
   bodies with the references. A line whose base64 has another form than the one that the encoder writes stays as it is, so
   that the bytes stay the same.
3. The exporter puts the texts back, and checks size and hash as it does for the pictures of new messages.
4. A line that is too large without its pictures, which is a text of more than 1 MiB that does not compress, stays refused.
   The import then fails as a whole and names the entry. Nothing is cut without a word.

## Recommendation

A. It keeps the promise of the export, "the same bytes", and it is the way that pictures of new messages go already. Until it
is ruled, a carried session with a large picture fails with an error that names the entry; part 2 must not leave pictures out.
