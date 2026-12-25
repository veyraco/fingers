# Guidance for coding agents

- Read [CONTRIBUTING.md](CONTRIBUTING.md) first. "What must never be committed" binds every commit: this
  repository is public.
- The behaviour, formats and texts that Fingers keeps from the code it is ported from are recorded in
  `conformance/`. Nobody can record them again: do not edit a recording to make a test pass.
- Write new code in Go or Rust, never in TypeScript.
- CI is the place where checks run: push, read the run, fix. [CONTRIBUTING.md](CONTRIBUTING.md) lists them.
- [ARCHITECTURE.md](ARCHITECTURE.md) says what each package is for. `core/`, `port/`, `proto/` and every `api.go` are
  contracts: do not change one to make your own code fit, write a proposal in `docs/notes/`.
- `tools/PROTOCOL.md` is a contract. Change it only through a proposal in `docs/notes/`.
- Write a page `docs/built/<job>.md` for each finished job: what was built, what was decided, what is missing.
