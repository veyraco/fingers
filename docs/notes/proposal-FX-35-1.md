# Proposal FX-35-1: four crates for the Rust twin of a benchmark

**Status: accepted (2026-12-23), for `bench/lang/rs` only.** No crate of the twin may become a dependency of anything else.

## The question

`bench/lang/rs` does the work of the turn kernel in Rust, to be measured against the Go code of the engine. Go brings
its scheduler, its cryptography and its fast byte search with the standard library. Rust does not. May the twin use
crates for them?

| Crate | Version | Licence | Stands for |
| --- | --- | --- | --- |
| `tokio` | 1.55.0 | MIT | The scheduler and the timers of goroutines |
| `ring` | 0.17.14 | Apache-2.0 AND ISC | `crypto/aes`, `crypto/cipher`, `crypto/sha256`, in assembly as in Go |
| `memchr` | 2.8.4 | Unlicense OR MIT | `bytes.IndexByte`, with vector instructions as in Go |
| `rustix` | 1.1.7 | Apache-2.0 WITH LLVM-exception OR Apache-2.0 OR MIT | `clock_gettime` with the processor clock of the process, without unsafe code here. The Go program reads the same quantity with `getrusage` |

## What it means

- Only the twin has them. It is a workspace of its own, no program of this repository links it, and nothing of it is
  released.
- `ci/twins.sh` checks licences, advisories and sources with the rules of `tools/`, in `bench/lang/rs/deny.toml`. The one
  difference: `tools/` forbids an async runtime, and the twin needs one.
- With slower code of its own in their place, the twin would measure that code and not the language.

## Recommendation

Accept, for `bench/lang/rs` only. If the decision goes against Rust, the folder and the four crates leave together.
