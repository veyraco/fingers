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
   Another id means that the old one is lost. While a command that may not run twice has no result in the journal, the engine
   asks `Find` instead, because `Bind` would open the next sandbox at once. So `Find` has to answer with the truth of that
   moment too.
7. A sandbox that had no call for longer than the engine holds one (3 minutes), and in which no command runs, is saved and
   closed by the broker itself. The engine leaves a sandbox to the broker when it could not save or release it at the end
   of a run, and nobody asks for it any more. The time after the last call is the broker's own: no run pays for it.
8. `Find` says what the broker holds for a run: its newest sandbox, whether that one is open, and the newest saved files. It opens
   nothing. Any other call that names a sandbox which no longer exists gets `port.ErrSandboxGone`, so nobody takes a sandbox
   that was closed for one that does not answer. Only a repeated `Release` gets its first answer again.
9. When the tool host kept a whole output in a file, `Details` names the path in `full`. Two limits hold for these files, and
   they are not the same:
   - In the open sandbox, the host may limit what the files hold together (`GuardLimits::all_outputs_bytes` of the Rust
     library, 1 GiB). Above it the oldest files of finished calls go first.
   - A `Save` of all files stores the newest outputs, up to a size that the broker sets (20 MB). It may shorten a large output
     and then says so in the file. A save does not fail because of these files.

   So a path is good in the next sandbox only for an output that was stored, and `read` says when the file is gone.

10. A broker may put a sandbox on a machine that the host may take back, and says so with `Spare`. It does that only when
    `Bind` is called with `mayStartAgain`, which the engine sets only for a `port.SpareSandboxBroker` that says
    `MayGiveSpare`. It may always ignore it. A broker without such machines needs no change.
11. `Save` answers without an error only when the files are stored. A broker, or an adapter, that has only taken them in
    returns an error. It keeps the position that it was given with the files and returns it as `SandboxState.Position`.

12. A sandbox that is about to go, because its machine is to be removed, says `Leaving` on every answer of `Exec` from then
    on and goes on working, `Save` and `Release` too, for as long as the step that runs in it takes. After the release
    `Bind` gives another sandbox. A sandbox that is leaving is given to no run that does not have it already.

13. A broker without room for a sandbox answers `Bind` with `port.ErrNoCapacity`, by value, and opens nothing. It gives one
    answer for one call and keeps no wait of its own: it may say in `RetryAfter` when to ask again. A run that has an open
    sandbox keeps it.

`Exec` with another command under a key that was used runs nothing and gives `ToolDigestMismatch`. The longest time of a
call (`ToolPlan.MaxTime`) is no part of the command: the same command with another time is the same command. A broker
takes the smallest of what the call asks for, its own limit and that time.

A broker proves the rules 1, 3, 5, 6, 8, 9 and 13 with the kit in `conformance/kits/sandbox`; see
[conformance/README.md](../../conformance/README.md). Of rule 4 the kit sees only that the next sandbox starts from the saved
files. The rules 2 and 7 have no proof there. The Go package `tools/hostresult` turns an answer of the tool host into the result
of the port, `full` included, so an adapter does not have to.

A command of `bash` that is stopped ends with everything it started: the tool marks its processes with the id of the call.
A host of a sandbox can also set limits of memory and disk with one `Guard` per sandbox and `Guard::run`; without that
there are none, and `fingers-toolhost` sets none.

## What the engine does

- It opens a sandbox at the first call of a sandbox tool, not before. Calls that come at the same moment wait for the one
  sandbox.
- When the broker has no room (`port.ErrNoCapacity`), it asks again by itself, after `RetryAfter`, until 5 minutes have
  passed since the first refusal. The wait is not in the run's clock and not in the time limit of the call. A stop or a
  loss of the run ends it at once. After the 5 minutes the run parks as for a service that is away, never fails, and the
  call is made when the run has its place again. The note of the park is `engine.NoteNoRoomForSandbox`, and a life cycle
  does not count the park as a try of a proof check. One exception: a command that may not run twice and may have run in a
  sandbox that is gone is not left for later, because a park says that it was never sent; the model reads that it did not
  run again, and a later call that finds no room is waited for anew.
- Right before a command is sent, it sets `ToolPlan.MaxTime`: the time that the run has left, less the smaller of 60 s and a
  tenth of the limit that ends first, and at least 10 s.
- It saves the changed files at the end of a turn, and all files before it gives the sandbox back. The save of a turn goes
  on in the background: the next model step does not wait for it, the next command does. Which files are scratch and are
  not stored is the broker's to know.
- It gives the sandbox back when no command ran for 3 minutes, or for a tenth of the time that the run has left when that
  is less. A running command is not idle. The next call opens another sandbox from the saved files.
- It gives the sandbox back before it writes that the run parks or ends. So the park entry and the row name the newest saved
  files, and the seconds of the sandbox are noted while the run has its place. A proof that is missing sends the run back to
  work in the same sandbox. A run that moves to another copy keeps it. This also holds for a run that is parked or ended by a
  copy that never ran it: recovery, or a copy that took it over only to end it, finds the sandbox through the broker.
- A sandbox that is about to go (`Leaving`) takes all calls of the step. Behind the step the engine saves all files and,
  only when that save succeeded, gives the sandbox back without the hold time; the next call opens one from those files.
  Nothing runs again and no time counts as lost. The model is told as after the hold time. When the save fails, the
  changed files are saved as at the end of any step, the sandbox is kept and held as any other and the end of the next step
  tries again; one that goes before that is lost like any other. A step that waits past the hold time gives it back then,
  also only behind a save that succeeded.
- A broker that says that a sandbox no longer exists while the engine saves it or gives it back ends this at once: nothing is
  left to try. The seconds up to the last call that the broker answered are noted.
- The end of a sandbox takes 60 seconds at most, all together. Then the end of the run is written.
- When the run gets another sandbox than it had, the model is told in words, once at the end of the turn.
- Before a command starts, the broker has the run's flag "private data was read" and its hosts: also in a new sandbox, and
  also on another copy. While the broker does not take them, no command starts.
- Every result of a sandbox is content from outside, whatever the broker says about it.
- A picture that `read` returns goes to the object store of the run; the journal entry holds only a reference.
- A script in the sandbox may call tools. Each call comes back to the engine while its command runs and is planned,
  recorded and run like any other. Only a command that changes something has this door; a command that only reads has none.
  The call stands in the journal under the turn and number of the command before it goes out, so the engine can say
  whether a command changed something (`engine.ScriptRecords`). A call that needs the yes of a person is refused, and so
  are sandbox tools and `script__run`. The same id under the same command gets the first result.
  The door has a type and a way of its own: `engine.ScriptToolCall`, served by `Engine.ScriptToolCall`. Over the engine
  service it is `ExternalToolCall` with the origin `SANDBOX_SCRIPT` and the key of the command as `parent_key`; the server
  refuses such a call without that key.

### A machine that the host may take back

A run is on such a machine only while everything since its last save can be done again without an effect outside.

- `mayStartAgain` is true when nobody waits for the order (its priority is ordered or background) and neither this attempt
  nor an earlier one has a row of an act outside.
- Before a call that changes something outside, the engine writes the answer of the model, waits for the commands that
  run, saves all files, releases the sandbox, and only then writes the change row. The act follows the row. The next
  command opens a sandbox on a machine that stays.
- A save that fails is tried three times within a minute. Then the sandbox is released all the same and the engine opens
  one on a machine that stays, from the last saved files, before the act. The model is told that the sandbox was replaced.
- When the broker does not confirm the release, or gives no sandbox that stays, the call does not run and has no row.
- While a person is waited for, the sandbox is saved and released at once, without the time it is else kept.
- Leaving, and the release before a person is waited for, run in a task of their own, which the run waits for as for a
  tool: a stop ends the wait after the stop grace, a loss at once, and the second also ends with the yes. When the wait
  to leave was given up, the call has no row and nothing acts.
- A copy that takes a run over asks the broker (`Find`) before the first act outside, also when the older holder only
  read in the sandbox and so planned no change there.

### Why a call ended

The context of a call, and of a command that runs again, says why it ended (`context.Cause`). `port.ErrStopped`: a
person stopped the run, and the adapter may cancel the command under the key. `port.ErrLost`: this copy lost the run,
and the adapter must not cancel, because the next holder asks with the same key. Every other cause, such as the time
limit of the call, says nothing about the run, and the command is not cancelled for it. This holds for a broker that
another copy of the engine can ask under the same key. A broker on one machine that no other copy can reach (package
`local`) may end the command whenever the context ends. A run that is stopped or lost sends no further repeated command.

### Commands that were lost

The broker says why a sandbox is gone (`SandboxState.Cause`). Only a machine that was taken away is made good, and
so is a sandbox that the engine gave up itself. After memory that ran out, a crash, a sandbox that was closed, or a
cause that the broker does not know, the calls of that sandbox end with words that name the cause: nothing runs again,
no time is noted as lost, the model is told that the sandbox was replaced, and the run takes no such machine again.

When a machine that may be taken back is taken away, or its sandbox given up without a save:

- A spare sandbox that gives no answer is asked about every 5 seconds and given up 2 minutes after the loss of the call.
  A broken stream alone is no sign: the time counts from the break, and anew after a try that stayed attached. A given-up
  sandbox is not worked in again: the run goes on only when the broker has released it or says that it is gone. Nothing
  is saved from it, also not when the run rests or ends or the hold time passes: it is only released.
- The run notes that it owes a repeat before another sandbox is opened, with the lost time so far, and stays on a machine
  that stays from then on. A later holder goes on with the repeat. While one is owed, no files are stored.
- The changing commands after the position of the stored files run again, in their order, under their keys. No model is
  asked. When the sandbox of the repeat is lost, the repeat stops: nothing runs a third time.
- A command without a result is sent once more at most, and only after a spare sandbox. Before the engine asks what its
  code called, the door of the command is cut: calls that wait are not served, no new one is taken, and the call that is
  served ends first.
- A command whose code made a call that changes something or is counted is not run again; a call that failed in planning
  ran nothing and does not count. A command whose code only read runs again, and its code gets the results that the
  record holds for the same id, tool and arguments: no call is made. Code that asks for anything else is refused, and
  its command is named as lost. A
  call that cannot be planned a second time stops the repeat. At most 10 commands and 5 minutes of recorded time run
  again. Where the repeat stops, and where a command ends differently, the model is told which commands are lost, and as
  many model steps as were lost are sent with `Redo`. The notice quotes the names of the planned calls of a command, 20
  at most. Another output with the same end is said in one line.
- The lost time is noted on the run (`FaultSeconds`) and taken out of the time limits. It counts from the start of the
  earliest call without an answer. The time limit of a waiting call leaves out up to 7 minutes of it.
- The journal gets the line "machine replaced" once the run goes on with another sandbox, in front of its next entry,
  also when everything was stored and nothing runs again ([journal.md](journal.md)).
- The code of a command that runs on such a machine gets no act outside: the call is refused without a change row and the
  sandbox is given up.

A sandbox that stays and is lost with changes that were not stored keeps the run off spare machines from then on, since
its commands may have acted outside.

## When something fails

| Failure | What the engine does |
| --- | --- |
| A command gets no answer, and the sandbox is still there | It asks again under the same key, for 30 seconds. Then nobody knows what became of the command, and nobody can be asked: its row says unknown, and the model reads that the command may have run. The run goes on (FG33). A command that does no harm when it runs again gets a plain error instead |
| The sandbox is lost during a call | On a spare machine, see "Commands that were lost". On a machine that stays: a reading call, or a change that gives the same state twice, runs again in the next sandbox. Any other call does not: it may have reached something outside. Its result says that it was not run again, and its row says so before the run gets another sandbox |
| The copy dies during a command | The next copy asks under the key under which the call was planned first; the change row says which calls work in the sandbox (`ChangeRow.Sandbox`). The command runs once, and its result is found. When the sandbox is gone too, see below |
| The sandbox cannot be opened, or does not take the flags | It tries for 30 seconds. Then the call has failed, and nothing ran |
| Files cannot be saved | A command that waits goes first. The files are saved at the end of a later turn, and until then the sandbox is kept. When the last save fails, before the run parks or ends, the sandbox is not given back: it stays with the broker, and the row names the files that were saved before |
| The broker hangs while the run parks or ends | After 55 seconds the engine cuts off whatever runs in the sandbox, a save too. The sandbox stays with the broker, and the end of the run is written |
| A copy lost the run and wakes late, or loses it during the last save or between two tries to give the sandbox back | It leaves the sandbox alone. While it cannot prove its lease after the last save of a run, it waits for 30 seconds; then the sandbox stays open. Before each further try to give it back it looks again and does not wait: without a proved lease there is no further try, and the sandbox stays open. A call that is already on its way to the broker when the shard is lost cannot be stopped by the engine |

A sandbox that stayed with the broker can hold newer files than the row names. When the run goes on there while the sandbox is
still open, it has all its files. Whoever reads the files of a job that has ended asks the broker first, and takes the name of
the row only when the broker has no record. The run pays for such a sandbox up to the last call that the broker answered.

## A run that changed its copy

What a copy knows of the sandbox of a run ends with the copy. So the engine asks the broker what it holds for the run
(`SandboxBroker.Find`), once under each epoch that it did not know, before it gives the run a sandbox or gives one back. It
asks for 30 seconds. Without an answer it does neither: a call fails as when the sandbox cannot be opened, and nothing runs.
A run is never started from older files because the question had no answer.

| What the broker says | What happens |
| --- | --- |
| The run never had a sandbox | There is nothing to tell and nothing to give back |
| The newest sandbox of the run is open | It is the run's sandbox again, with its files and its commands. The end of the run saves it and gives it back, also when this copy never ran a command in it |
| The newest sandbox of the run does not exist any more | The next one starts from the newest saved files that the broker names, and the model is told once, at the end of a turn, that the workspace was replaced |

The model is told exactly in the third case. That a sandbox itself started from saved files (`Restored`) tells nothing: it
may be the one the run had all along.

The files that the broker names count. The name in the run row, which is written when the run parks, is used only when the
broker has no record of the run at all.

A command that an older holder sent to the sandbox, and that may not run twice, does not run again when that sandbox is
gone: the model reads that it was not run again (FG39, FG59). A command that was only planned when the run parked was never
sent, and runs. A command that does no harm runs in any case.

### Two failures after each other

The sandbox is lost under a command that may not run twice, and then the copy dies. The broker knows only the newest sandbox of
the run, so a next holder that finds the second one there would take it for the sandbox of the command and send the command
again. So the order is fixed. The copy first writes into the row of every such command what became of it, and only then asks for
another sandbox:

| The command | Its row says |
| --- | --- |
| It was answered, and its result is not in the journal yet | Done, with that result |
| It had no answer, or an older holder may have sent it and its result is missing | Done, with the result "not run again" |
| Its call was given up before | Unknown |

This holds for commands that run beside each other too: the list has all of them. While the rows cannot be written, the run
gets no other sandbox, and the call fails as when the sandbox cannot be opened. The next holder reads the rows, gives each call
the result that stands there, and sends none of them. Once the results of a turn are in the journal, nothing is written about
its commands any more. A run whose sandbox is never lost makes no extra write.

A sandbox that a copy finds open for a run that had parked is noted with the time of this copy alone, because `Find` does not
say what was noted before. So a part of its time can be missing from the count. For a run that never parked the broker's own
number is noted.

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
