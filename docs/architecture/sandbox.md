# The sandbox

**Status: the engine's side is built** (`engine/sandbox`), and tested against the fake broker. `local` has a broker for
one machine; the broker of a cluster is not built. Decisions: FG2, FG38 to FG40, FG51, S-071, S-101, TL18.

The engine runs no shell and parses no file of a job. Code runs in a sandbox that a broker provides. The tools that
work there are the Rust library and tool host of this repository, which speak `toolhost.v1`:
[PROTOCOL.md](../../tools/PROTOCOL.md) is the contract. Both exist; the broker's side does not yet.

## What the broker must do

1. A sandbox belongs to one run and is never given to another.
2. The sandbox opens the only connection, outward. Nothing connects to it.
3. A command that is running when the engine copy changes goes on running. `Exec` with the same key returns its result
   and runs nothing twice.
4. `Save` stores the changed files, or all of them, and names what it stored. A new sandbox can start from it.
5. `Release` gives the sandbox back and says how long it was open. A repeat gives the same answer.
6. `Bind` for a run whose sandbox is open returns that sandbox again, with the same id. The engine depends on it: after a
   change of the copy, and after every call without an answer, it asks `Bind` whether the sandbox is still the one it had.
   Another id means that the old one is lost.

A broker proves the rules 1, 3, 5 and 6 with the kit in `conformance/kits/sandbox`; see
[conformance/README.md](../../conformance/README.md).

## What the engine does

- It opens a sandbox at the first call of a sandbox tool, not before. Calls that come at the same moment wait for the one
  sandbox.
- It saves the changed files at the end of a turn, and all files before it gives the sandbox back. The save of a turn goes
  on in the background: the next model step does not wait for it, the next command does. Which files are scratch and are
  not stored is the broker's to know.
- It gives the sandbox back when no command ran for 3 minutes, or for a tenth of the time that the run has left when that
  is less. A running command is not idle. The next call opens another sandbox from the saved files.
- It gives the sandbox back before the run parks or ends. A run that moves to another copy keeps it.
- When the run gets another sandbox than it had, the model is told in words, once at the end of the turn.
- Before a command starts, the broker has the run's flag "private data was read" and its hosts: also in a new sandbox, and
  also on another copy. While the broker does not take them, no command starts.
- Every result of a sandbox is content from outside, whatever the broker says about it.
- A picture that `read` returns goes to the object store of the run; the journal entry holds only a reference.
- A script in the sandbox may call tools. Each call comes back to the engine and is planned, recorded and run like any
  other.

## When something fails

| Failure | What the engine does |
| --- | --- |
| A command gets no answer, and the sandbox is still there | It asks again under the same key, for 30 seconds. Then nobody knows what became of the command, and the run parks, unless making the call again does no harm |
| The sandbox is lost during a call | A reading call, or a change that gives the same state twice, runs again in the next sandbox. Any other call does not: it may have reached something outside. Its result says that it was not run again |
| The copy dies during a command | The next copy asks under the key under which the call was planned first. The command runs once, and its result is found |
| The sandbox cannot be opened, or does not take the flags | It tries for 30 seconds. Then the call has failed, and nothing ran |
| Files cannot be saved | A command that waits goes first. The files are saved at the end of a later turn. While the run is here its sandbox is kept; when the run ends, it is given back all the same |
| A copy lost the run and wakes late, or loses it during the last save or between two tries to give the sandbox back | It leaves the sandbox alone. While it cannot prove its lease after the last save of a run, it waits for 30 seconds; then the sandbox stays open. Before each further try to give it back it looks again and does not wait: without a proved lease there is no further try, and the sandbox stays open. A call that is already on its way to the broker when the shard is lost cannot be stopped by the engine |

After a change of the copy the engine does not know which files were saved last, nor whether the sandbox is the one the run
had. The next sandbox starts from the checkpoint of the run row, and today that is always empty: `Park` in
`engine/lifecycle` writes no checkpoint, neither into the park entry nor into the row. This loses files without any failure,
and the model is not told:

- A run parks, and goes on on another copy, or on the same one after that copy has forgotten it (10 minutes). It starts
  from an empty sandbox.
- The sandbox was given back after the hold time, and the run then moves to another copy.

This needs a ruling before real use: [proposal-FX-28-1.md](../notes/proposal-FX-28-1.md) and, for the life cycle,
[proposal-FX-28-2.md](../notes/proposal-FX-28-2.md).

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
