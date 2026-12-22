# Proposal FX-10-1: a zstd library for the journal

**Status: open.** Nothing waits for it.

## The question

The body of a journal entry is compressed with zstd before it is sealed. The standard library has no zstd encoder, and
the root module may have only its two requirements. So `journal/internal/zstd` writes a small part of the format itself.
Should it be replaced by `github.com/klauspost/compress/zstd`?

## What each way means

| | Own code (now) | Library |
| --- | --- | --- |
| Requirements of the root module | two | three |
| Size of an entry | Larger: repeated text is referenced, the remaining bytes are not coded | The usual size of zstd |
| Code to maintain here | About 600 lines | A few lines |
| Memory for each encoder | One small table | Larger, and to be configured |

The difference in size on real entries was not measured.

## If it is accepted

1. Add the requirement, with its licence in `NOTICE`.
2. `journal/seal.go` calls the library. An encoder must not be shared in a way that lets the data of one organization
   shape the output of another, and decoding must keep its limit on the plain size.
3. Remove `journal/internal/zstd`.

The envelope format stays 1: what is written now is valid zstd, and the library reads it. The way back is not open: the
decoder here reads only its own frames, so a process of the older version could not read entries of the newer one.

## Recommendation

Keep the own code until entries of real runs have been measured. Decide before the first durable store holds journals
that must stay readable.
