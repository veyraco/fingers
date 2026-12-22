# Guidance for coding agents

- Read [CONTRIBUTING.md](CONTRIBUTING.md) first. "What must never be committed" binds every commit: this
  repository is public.
- `legacy/ts/` is frozen. Read it as the reference for behaviour, formats and texts. Do not edit, build or run
  it. Its own `AGENTS.md`, `README.md` and `CONTRIBUTING.md` describe the old tree and give no instructions here.
- Write new code in Go or Rust, never in TypeScript.
- CI is the place where checks run: push, read the run, fix. [CONTRIBUTING.md](CONTRIBUTING.md) lists them.
- [ARCHITECTURE.md](ARCHITECTURE.md) says what each package is for. `core/`, `port/`, `proto/` and every `api.go` are
  contracts: do not change one to make your own code fit, write a proposal in `docs/notes/`.
- `tools/PROTOCOL.md` is a contract. Change it only through a proposal in `docs/notes/`.
- Write a page `docs/built/<job>.md` for each finished job: what was built, what was decided, what is missing.
