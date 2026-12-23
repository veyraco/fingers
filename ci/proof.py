"""PROOF, taken back in the next commit: breaks one rule at a time and wants to see its test fail."""
import re
import subprocess
import sys

BOX, SESSIONS, LIFE = "engine/sandbox/box.go", "engine/sandbox/sandbox.go", "engine/lifecycle/"
FAULTS = [
    ("Finish gives the sandbox back before the proof", LIFE + "finish.go",
     "\tclosed, _, _, err := fate(entries)\n", "\t_ = l.leave(ctx, r)\n\tclosed, _, _, err := fate(entries)\n",
     "sandbox", "TestMissingProofKeepsTheSandbox"),
    ("the limit is 40 seconds", SESSIONS, "endFor  = time.Minute ", "endFor  = 40 * time.Second ", "sandbox", "TestLongLastSave"),
    ("a second end does it all again", BOX, "\tif b.ended {\n\t\tb.mu.Unlock()\n\t\treturn nil\n\t}\n", "", "sandbox", "TestEndHasALimit"),
    ("an earlier save is not cut off", BOX, "\tdefer b.cut() // before the turn", "\t// before the turn", "sandbox", "TestEndHasALimit"),
    ("the end has no limit of its own", BOX, "seconds, err = b.putAway(work)", "_ = work; seconds, err = b.putAway(b.ctx)", "sandbox", "TestEndHasALimit"),
    ("the wait for the turn has no limit", BOX, "wait, giveUp := lasting(rt, ctx, endFor-endRest)", "wait, giveUp := lasting(rt, ctx, time.Hour)",
     "sandbox", "TestEndHasALimit"),
    ("the wait for the lease has only its own limit", BOX, "errors.Is(err, errNotOurs) || ctx.Err() != nil || ", "errors.Is(err, errNotOurs) || ",
     "sandbox", "TestEndHasALimit"),
    ("a kept sandbox is given back later", BOX, "\tcase ended || !bound:\n", "\tcase !bound:\n", "sandbox", "TestEndHasALimit"),
    ("a call that was given up brings the run back", SESSIONS,
     "\tif err := ctx.Err(); err != nil { // a call that was given up does not bring its run back\n\t\treturn port.ToolResult{}, err\n\t}\n", "",
     "sandbox", "TestEndHasALimit"),
    ("a last save without changes may fail", BOX, "b.ref, b.dirty || last\n", "b.ref, b.dirty\n", "sandbox", "TestLastSaveIsNeeded"),
    ("the mark for unsaved files goes away", BOX, "b.dirty, b.doubt = b.dirty || dirty, true", "b.doubt = true", "sandbox", "TestLastSaveFails"),
    ("the seconds of a kept sandbox are not noted", BOX, "seconds, b.meter.kept = b.meter.own(), true", "b.meter.kept = true",
     "sandbox", "TestLastSaveFails"),
    ("the time in between is noted", BOX, "last: now, parts: true}", "last: now, parts: false}", "sandbox", "TestBackToAKeptSandbox"),
    ("the park entry does not name the files", LIFE + "lifecycle.go", "Reason: uint32(why), CheckpointRef: saved, Note", "Reason: uint32(why), Note",
     "sandbox", "TestDeathBetweenEntryAndRow"),
    ("the row of a park does not name the files", LIFE + "lifecycle.go", "DueAt: due, CheckpointRef: saved}", "DueAt: due}",
     "sandbox", "TestJournalAwayAtTheEnd|TestParkedRunComesBack"),
    ("the second end after Finish has the old name", LIFE + "finish.go", "l.endAgain(ctx, f, l.row(r),", "l.endAgain(ctx, f, r.Row(),",
     "lifecycle", "TestRepeatedEndNamesTheFiles"),
    ("the second end after Fail has the old name", LIFE + "fail.go", "r.Fence(), l.row(r),", "r.Fence(), r.Row(),",
     "lifecycle", "TestRepeatedEndNamesTheFiles"),
    ("an entry is written behind a gap", "engine/write.go", "\tif a.shut != nil {\n\t\treturn journal.Pos{}, a.shut\n\t}\n", "",
     "lifecycle", "TestStopOfParkedRunWithoutAJournal"),
    ("a gap alone ends the run", "engine/actor.go", "\tif a.halt.stopped() {\n\t\treturn ErrStopped\n\t}\n\treturn why\n",
     "\ta.halt.set(byStop)\n\treturn ErrStopped\n",
     "lifecycle", "TestStopOfParkedRunWithoutAJournal"),
]

held = 0
for name, path, old, new, package, tests in FAULTS:
    with open(path, encoding="utf-8") as f:
        text = f.read()
    if text.count(old) != 1:
        sys.exit(f"PROOF: {name}: {text.count(old)} places in {path}")
    with open(path, "w", encoding="utf-8") as f:
        f.write(text.replace(old, new))
    r = subprocess.run(["go", "test", "-count=1", "-run", tests, "./engine/" + package], capture_output=True, text=True)
    with open(path, "w", encoding="utf-8") as f:
        f.write(text)
    out = r.stdout + r.stderr
    failed = re.findall(r"^\s*--- FAIL: (\S+)", out, re.M)
    if not failed:
        held += 1
    print(f"PROOF {'red ' if failed else 'HELD'} | {name} | {', '.join(failed)}")
    said = [line.strip() for line in out.splitlines() if "_test.go:" in line]
    for line in said[:3] or ([] if failed else out.splitlines()[:8]):
        print("    " + line[:260])
    sys.stdout.flush()
print(f"PROOF: {len(FAULTS)} faults, {held} of them not noticed")
