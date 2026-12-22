# Notes

- **Proposals** to change a contract file, to add a dependency or to add a deviation
  ([CONTRIBUTING.md](../../CONTRIBUTING.md), Contracts): one page each, `proposal-<job id>-<n>.md`, written by the
  job that wants the change and decided before the change is made.
- **Reviews and decisions** taken while building that a later reader needs.
- **Open questions** that a later job must answer.
- **Measurements**, in [bench/](bench/README.md).

| Page | Holds |
| --- | --- |
| [f-01-review.md](f-01-review.md) | What was changed in the first draft of the Go contracts, and why |
| [w2-rulings.md](w2-rulings.md) | The rulings GR600 to GR639: what each one changed in this repository, and which job did it |

## Proposals

A proposal stays here after it is decided; its state is kept in this table.

| Page | Asks for | State |
| --- | --- | --- |
| [proposal-FX-10-1.md](proposal-FX-10-1.md) | A zstd library as a requirement of the root module, in place of the small encoder in `journal/internal/zstd` | Open. Nothing waits for it |
| [proposal-FX-12-1.md](proposal-FX-12-1.md) | A point of `core.Runtime` that can fail, so that a fake can fail on the simulator's order (`core/clock.go`) | Open. Not applied |
| [proposal-FX-19-1.md](proposal-FX-19-1.md) | The deviation entry DV-46 (what a session made from a journal cannot hold), the signature of `session.FromRunRecord`, the facts that code adds to a compaction, and edits and labels of a message with a new id | Open. DV-46 is not in `conformance/DEVIATIONS.md` yet |
