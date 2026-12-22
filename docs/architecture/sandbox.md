# The sandbox

**Status: contract only.** `port.SandboxBroker` exists; the sandbox session of a run does not. Decisions: FG2, FG38 to
FG40, FG51, S-071, S-101, TL18.

The engine runs no shell and parses no file of a job. Code runs in a sandbox that a broker provides. The tools that
work there are the Rust library and tool host of this repository, which speak `toolhost.v1`:
[PROTOCOL.md](../../tools/PROTOCOL.md) is the contract. The messages exist; the tools behind them do not yet.

## What the broker must do

1. A sandbox belongs to one run and is never given to another.
2. The sandbox opens the only connection, outward. Nothing connects to it.
3. A command that is running when the engine copy changes goes on running. `Exec` with the same key returns its result
   and runs nothing twice.
4. `Save` stores the changed files, or all of them, and names what it stored. A new sandbox can start from it.
5. `Release` gives the sandbox back and says how long it was open.

## What the engine does

- It opens a sandbox at the first call of a sandbox tool, not before.
- It saves the changed files at the end of a turn, and all files before it gives the sandbox back.
- When a sandbox is lost, a new one starts from the last saved files, and the model is told in words.
- Before a sandbox gets content from outside, the broker gets the run's flag "private data was read" and its hosts.
- A picture that `read` returns goes to the object store of the run; the journal entry holds only a reference.
- A script in the sandbox may call tools. Each call comes back to the engine and is planned, recorded and run like any
  other.

## What a call carries

| Part of `toolhost.v1` | Rule |
| --- | --- |
| `id` | The text form of the tool key. The binary form goes to owners of changing tools, never to the tool host |
| `args` | Canonical JSON. The host recognises a repeated call by these bytes, so the adapter sends what was planned and writes nothing anew |
| `limits` | The caller sets all four for every call. Nothing runs without an upper time limit, and no tool has a default of its own |
| `searchForm` | Left out by the engine and the command line: `grep` then groups its matches by file. The vectors of the old form send `lines` |
| `text`, `images` | For the model, unchanged |
| `details` | For programs and people: hash, size, exit code, and the diff of an edit. The model never sees them |

The ranges of the limits are part of the contract: they keep every answer below the largest line, so the adapter can
end a host that sends a longer one. A call that cannot run gets an error under its own id, and the model reads it. A
fault says that the stream or the adapter is broken: the adapter ends the host, and the open calls are unknown.
