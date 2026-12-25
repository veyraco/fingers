# FX-31c: pictures in a carried session, and the schemas of managed RPC

A run can go on with an older session that holds large pictures. Before this, a message with about 750 KB of pictures was too
large for an entry of the journal, and the session could not be carried. The answer is A of
[proposal-FX-31-1.md](../notes/proposal-FX-31-1.md). The second part takes the contract of managed RPC out of the old tree, so
that the tree can go.

## What was built

| Part | Where |
| --- | --- |
| A session as bodies of the journal, with its large pictures as objects | `CarryObjects` in `session/carry.go`; `Carry` is the same for a host without objects |
| Which pictures leave their line, found in one pass over the line | `session/pictures.go` |
| The question whether every body fits into the journal, asked before the first object is written | `carrier.fits` in `session/carry.go` |
| The export puts the pictures back, after it checked place, size and hash | `withPictures`, `stored` in `session/journal.go`; the same for `FromRunRecord` and `Exporter` |
| The order of a run in front of the summary of an exported session | `compacted` in `session/journal.go`, `projector.compaction` in `session/project.go` |
| The JSON Schemas of the protocol | `conformance/rpc/contract.json`, moved out of the old tree; the text of the schemas did not change |
| The tests that read the old tree no longer do | `rpc/contract_test.go`, `conformance/format_test.go` |

## How a picture is carried

1. A picture is an object `{"type":"image","data":…,"mimeType":…}` at any depth of a line. Above 64 KiB it leaves the line.
2. Its text must be the base64 that Go writes: standard alphabet, padding, no loose bits, no escape. Any other form could not be
   made again byte for byte, so it stays in the line.
3. The object is kept under the SHA-256 of the picture in 64 hexadecimal digits. `ImageRef.locator` stays empty, which means
   that. A picture that comes more than once is one object.
4. The line is stored without the text. `SessionPicture.offset` is the place of the text in the line as it is stored.
5. A line that is still too large ends the whole import. The error names the entry and wraps `journal.ErrTooLarge`.

## Decisions

- **The journal's own sealer says whether a body fits**, with a key made up for the question. The answer depends on how the body
  compresses, and a copy of that rule could differ from the real one.
- **Nothing is written before every body fits.** A refused import leaves no object behind. Objects that were written before an
  error of the host itself stay, and no entry names them.
- **The export refuses a line whose picture it cannot get**, with `ErrNoObject`. A picture of a new message has a text in its
  place (DV-46). In a carried line the text would make another line than the one the person had, so this is not done.
- **A compaction entry holds the order in the member `orderMessage`**, beside `systemMessage` and in the form of a user message
  ([compaction.md](../architecture/compaction.md), "The compaction in an exported session"). It is written when the compaction
  covers the turn of the order, and again by every later one, as the run itself does in `past.compact`.
- **The schemas are a JSON file and not TypeScript**, because no source of TypeScript stands outside `legacy/`. The members are
  `command`, `response`, `event` and `common`.
- **The transcripts are held by the hashes of the originals.** The test turns the two replaced host names back and compares the
  SHA-256, so it needs no file of the old tree.
- **A contract that is missing makes the tests fail.** Before, they were skipped.

## How it is tested

Fast tests in the job `test`, without a network, a disk store or a clock.

| Rule | Test |
| --- | --- |
| Every line comes back byte for byte through the sealer and the packed record; 64 KiB stays, one byte more goes; one object for the same picture | `session`: `TestCarriedPicturesComeBack` |
| Only a picture that can be written again leaves its line; the last member of a name counts | `session`: `TestWhichPicturesLeaveTheirLine` |
| The one pass finds what a walk from object to object finds, on random lines | `session`: `TestPicturesAgreeWithTheWalk` |
| Twenty pictures in one message are carried | `session`: `TestCarryObjectsNeedsLessRoom` |
| A line that stays too large ends the import, is named, and nothing was written | `session`: `TestCarryRefusesAsAWhole` |
| An error of the host ends the import at once | `session`: `TestCarryEndsWithTheErrorOfTheHost` |
| A wrong place, order, size, hash or a missing object ends the export | `session`: `TestExportRefusesOtherPictures` |
| After a compaction and after a second one the session gives system text, order, summary, kept turns; the order keeps its picture | `session`: `TestCompactionsKeepTheOrder`, `TestCompactedJournal` |
| An order among the turns that stayed comes once | `session`: `TestCompactedJournal`, through turn 0 |
| Every record and command fits the contract, and the contract must be there | `rpc`: `TestCommandsAreThoseOfTheContract`, `TestReaderKeepsTheContract` and every test that receives a record |
| The transcripts and the sources of the scenarios are the recorded ones | `conformance`: `TestTranscriptsAreTheLegacyOnes`, `TestScenariosFollowTheFormat` |

The rules were seen failing in three runs, each on a commit marked PROOF that the next one takes back.

Run [51714266450](https://github.com/veyraco/fingers/actions/runs/51714266450):

| Broken rule | Tests that failed |
| --- | --- |
| A picture of 64 KiB stays in its line | `TestWhichPicturesLeaveTheirLine/64_KiB`, `TestCarriedPicturesComeBack` |
| A text with loose bits stays in its line | `TestWhichPicturesLeaveTheirLine/with_loose_bits` |
| The last member of a name counts | `TestWhichPicturesLeaveTheirLine/no_text_in_the_end`, `TestPicturesAgreeWithTheWalk` |
| The same picture is put once | `TestCarriedPicturesComeBack` |
| A place counts the line without the texts before it, however many there are | `TestCarryObjectsNeedsLessRoom` |
| A line that is too large is refused, also without objects | `TestCarryObjectsNeedsLessRoom` |
| The error names the entry, and nothing is put before every body fits | `TestCarryRefusesAsAWhole` |
| An error of the host ends the import at once | `TestCarryEndsWithTheErrorOfTheHost` |
| A place stands between two quotes, each once, and belongs to an entry in its order | `TestExportRefusesOtherPictures`: a place inside a text, a place twice, entries in another order, an entry that is not there |
| Size and hash of an object are checked | `TestExportRefusesOtherPictures`, `TestRecordRefusesOtherObjects` |
| A missing object is no fault of the journal | `TestExportRefusesOtherPictures`: gone, no function |
| A contract that is missing makes the tests fail | `TestCommandsAreThoseOfTheContract`, `TestReaderKeepsTheContract` and every replay in `rpc` |
| The transcripts are the recorded ones | `TestTranscriptsAreTheLegacyOnes` |
| A scenario comes from a known file | `TestScenariosFollowTheFormat` |

The same run showed that `TestCarriedPicturesComeBack` was wrong itself: its journal did not begin with an open entry. It was
corrected.

Run [51715490845](https://github.com/veyraco/fingers/actions/runs/51715490845):

| Broken rule | Tests that failed |
| --- | --- |
| A picture names the number of its entry in the body, so that the line comes back through the sealer and the record | `TestCarriedPicturesComeBack` |

Run [51718098413](https://github.com/veyraco/fingers/actions/runs/51718098413):

| Broken rule | Tests that failed |
| --- | --- |
| The order stands in front of the summary, not behind it | `TestCompactedJournal`, through turns 1 to 3; `TestCompactionsKeepTheOrder`, after the first compaction |
| An order among the turns that stayed comes once | `TestCompactedJournal`, through turn 0 |
| A second compaction keeps the order | `TestCompactionsKeepTheOrder`, after the second compaction |
| The order keeps its picture, or the text in its place | `TestCompactionsKeepTheOrder`, both cases with a picture |

## Who still reads the old tree

No test outside `legacy/` reads a file in it. Every `*_test.go` and every Rust source was searched for it. These programs still do,
and the job that removes the tree has to change them:

- `conformance/texts/extract.py --check`, called by `ci/lint.sh`; it passes over the tree when it is gone;
- `ci/check-public.sh`, which compares the licence of `legacy/ts/ee`;
- `ci/repocheck/layout.go`, which asks for `legacy/go.mod`;
- `.github/workflows/legacy-extract.yml`, the recorder that is started by hand.

## Not covered

- **The command line does not call `CarryObjects` yet.** `cmd/fingers` belongs to another job. A host that calls it must give the
  exporter an object function that finds what `put` wrote.
- **Many pictures of at most 64 KiB in one line** can still make it too large. The import then fails and names the line.
- **Objects that no entry names**, left by an error in the middle of an import, are for the sweeper of the host's store.
