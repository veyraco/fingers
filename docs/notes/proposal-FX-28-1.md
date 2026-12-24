# Proposal FX-28-1: the sandbox of a run that changed its copy

**Status: accepted with changes, and built.** `SandboxBroker.Find` came with FX-50, and the engine asks it since FX-52
([FX-52.md](../built/FX-52.md)). What follows describes the engine before that. Contract file: `port/sandbox.go`.

## What is missing

The session of a run knows its sandbox and the newest saved files only in the memory of its copy. The run row has a field
for a checkpoint, meant to be written when the run parks or ends, and no journal entry of a turn names one. The life cycle
of today (`engine/lifecycle`) does not fill the field, so it is empty for every run: that is point 3 of
[proposal-FX-28-2.md](proposal-FX-28-2.md). After a copy died the next holder calls `Bind` with the checkpoint of the row.
While the old sandbox is open this is right: the broker returns it. In five cases it is not:

1. **The sandbox was given back before the run moved.** After the hold time (3 minutes, or a tenth of the time left) the
   session saves all files and gives the sandbox back. The name of these files is only in the memory of that copy. Then
   the run moves to another copy, by a planned hand-over or because the copy dies. The next copy calls `Bind` with the
   checkpoint of the row:
   - For a run that never parked it is empty. All files are gone, and the model gets no notice, because nothing was
     restored and this copy knew no sandbox before.
   - For a run that parked once it is empty too, because `Park` in `engine/lifecycle` names no files: the same loss,
     without a notice. Once the life cycle writes the checkpoint, the row names the files of that park; then all later
     changes are gone, and the model gets the notice.

   The same happens when a copy dies between `Release` and the write of the park. Until the life cycle writes the
   checkpoint a park alone is enough: a run that parks and goes on on another copy, or on the same one after
   that copy has forgotten it (`forgetFor`, 10 minutes), starts from an empty sandbox, and the model is not told.
2. **The sandbox is lost together with the copy.** The new one starts from the checkpoint of the row, which is empty
   today, although newer files were saved at the end of the last turn.
3. **Nobody can tell the model.** `SandboxRef` does not say that this sandbox is another one than before. A run whose
   sandbox was lost with its copy gets no notice. A run whose open sandbox itself started from saved files, after a pause
   longer than the hold time or after a park, gets a notice after a takeover although nothing was replaced.
4. **A command can run twice.** A command that was running, or had ended without its result being written, runs again in
   the new sandbox. Its files are those from before it, so for files this is right; what it did outside happens twice.
5. **The sandbox can stay open.** When the run needs no command on its new copy and parks, that copy never bound the
   sandbox and has nothing to give back.

## Asked for

One method of `port.SandboxBroker`:

```go
// Find returns the sandbox the run has, and the name of the newest saved files of the run. ref is empty when no sandbox
// is open. It opens nothing.
Find(ctx context.Context, rc RunContext) (ref SandboxRef, checkpoint string, err error)
```

The broker made both, so it need not be told anything new. The session calls `Find` once when it meets a run under a new
epoch. It then restores the newest files, tells the model exactly when it must, does not run a command again that is not
to run twice, and can release a sandbox it never used.

The other way is to write the id of the sandbox and the checkpoint into the `Results` entry. It costs two fields and no
call, but the save of a turn ends after that entry, so the entry would always name the files of the turn before.

## Until then

The session does what `Bind` allows, and all five cases can happen. Case 1 needs no failure at all: a pause between two
commands that is longer than the hold time, and then a planned hand-over; or only a park, and another copy or more than 10
minutes before the run goes on. With a crash in place of the hand-over it needs one failure. Cases 2 and 4 need the sandbox
to be lost as well as the copy. In case 3 the missing notice needs that too; the false one needs only a sandbox that started
from saved files, and then a move of the run. Case 5 needs a run without further commands.

## Who is affected

| Place | Change |
| --- | --- |
| `port/sandbox.go`, `fake/sandbox.go`, `local/sandbox.go` | The method |
| `engine/sandbox` | Calls it in `Sessions.box`, for a run that had another epoch |
| The broker of a cluster | Answers from its own records |
