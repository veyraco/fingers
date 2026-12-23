"""PROOF, taken back in the next commit: applies one fault at a time and shows which tests find it."""
import re, subprocess, sys

C, S, K = "engine/compact/control/control.go", "engine/compact/control/state.go", "engine/compact/control/compact.go"
FAULTS = [
    ("the facts are not added", [(K, "if err := c.facts(ctx, r, m); err != nil {", "if err := error(nil); err != nil {")]),
    ("only the newest answer is kept", [(K, "policy.PlanCut(infos, policy.KeepTokens(s.threshold))", "policy.PlanCut(infos, 1)")]),
    ("half of the threshold", [(K, "if used > s.threshold {", "if used > s.threshold/2 {")]),
    ("a compaction changes the prefix", [
        ("engine/context.go", 'import (\n', 'import (\n\t"bytes"\n'),
        ("engine/context.go", "\terr := a.rebuild(blocks)\n", '\tq := *a.prefix\n\tq.Encoded.Bytes = bytes.Replace(q.Encoded.Bytes, []byte("The tool look"), []byte("The tool lool"), 1)\n\ta.prefix = &q\n\terr := a.rebuild(blocks)\n'),
    ]),
    ("a change of the model drops the conversation", [("engine/step.go", "return a.rebuild(p.blocks)", "return a.rebuild(p.blocks[:1])")]),
    ("no way back to the first model", [(K, "\tc.home(ctx, r, report.After)\n", "")]),
    ("the summary never goes on from the request", [(K, "if s.levers.Continue && ", "if false && ")]),
    ("the summary goes on without room for it", [(K, "&& fits &&", "&& (fits || true) &&")]),
    ("any model may write the summary", [(K, "ok && conn != s.conn && slices.Contains(r.Context().Manifest.Doc.Models, conn)", "ok && conn != s.conn")]),
    ("a stop does not end the wait for a summary", [("engine/step.go", "BeforeStep(a.halt.work, a)", "BeforeStep(context.Background(), a)")]),
    ("StopWindow is no long conversation", [("engine/step.go", "an.stop == dialect.StopWindow || ", "")]),
    ("finished answers are never too long", [("engine/step.go", " || tooLongAfterAll(an.stop, input, an.usage.Output, a.model.Window)", " || input == 1")]),
    ("a busy provider ends the compaction", [(K.replace("compact.go", "control.go"), "case !passing(err):", "case err != nil:")]),
    ("the wait that a busy provider names is ignored", [(C, "again = max(again, busy.RetryAfter)", "_ = busy")]),
    ("a second compaction without an answer between", [(K, "\tif h.Fresh {\n\t\treturn errFresh\n\t}\n", "")]),
    ("an empty cut asks the model", [(K, "\tif kept <= cut.Start {\n\t\treturn false, errCut\n\t}\n", "\tkept = max(kept, 1)\n")]),
    ("half a summary is taken", [(K, "a.Stop = e.Stop", "a.Stop = dialect.StopEnd")]),
    ("the question stays in the conversation", [(K, "rebuild = rebuild || touched", "_ = touched")]),
    ("results of changes become notes", [(S, "noted || h.Changing[name] ||", "noted ||")]),
    ("pruning has no switch", [(S, "\tif !s.levers.Prune {\n\t\treturn 0\n\t}\n", ""), (C, "if s.levers.Prune && !nothing", "if !nothing")]),
    ("nothing is learned", [(S, "s.counter.Learn(s.name, size, count)", "_ = size")]),
    ("organizations share a counter", [(C, "\tnow := c.d.RT.Steady()\n\tc.mu.Lock()\n\tdefer c.mu.Unlock()\n\tif now-c.swept", "\torg = core.OrgID{}\n\tnow := c.d.RT.Steady()\n\tc.mu.Lock()\n\tdefer c.mu.Unlock()\n\tif now-c.swept")]),
    ("counters are never dropped", [(C, "return now-l.used > keepCounter", "return false")]),
    ("a run at work does not hold its counter", [(C, "\tc.use(r.Context().Org, s)\n", ""), (C, "\t\ts.counter.used = now\n", "")]),
    ("details of any tool are believed", [(S, "\tif files {\n", "\tif true {\n")]),
    ("JSON is not made compact", [(S, "body = compactJSON(body)", "_ = compactJSON")]),
    ("the export leaves the facts out", [("session/journal.go", "string(facts.Summary(m)), kept", "string(facts.Summary(&journalv1.Compacted{Summary: m.GetSummary()})), kept")]),
]

def change(edits):
    kept = {}
    for path, old, new in edits:
        text = open(path).read()
        kept.setdefault(path, text)
        if path == "engine/step.go" and "p.blocks" in old:
            assert text.count(old) == 1, (path, old)
        assert text.count(old) == 1, (path, old, text.count(old))
        open(path, "w").write(text.replace(old, new))
    return kept

def restore(kept):
    for path, text in kept.items():
        open(path, "w").write(text)

def main(run):
    for name, edits in FAULTS:
        kept = change(edits)
        try:
            if run:
                p = subprocess.run(["go", "test", "-count=1", "-timeout=120s", "./engine/compact/control", "./session"], capture_output=True, text=True)
                out = p.stdout + p.stderr
                failed = sorted(set(re.findall(r"--- FAIL: (\S+)", out)))
                print(f"PROOF {name}: {'FOUND by ' + ', '.join(failed) if failed else 'NOT FOUND, exit %d' % p.returncode}", flush=True)
                if not failed or "build failed" in out:
                    print(out[-2500:], flush=True)
        finally:
            restore(kept)
    if run:  # many seeds, without a fault
        kept = change([("engine/compact/control/rig_test.go", "range uint64(3)", "range uint64(60)")])
        p = subprocess.run(["go", "test", "-count=1", "-timeout=600s", "./engine/compact/control"], capture_output=True, text=True)
        print("PROOF 60 seeds:", (p.stdout + p.stderr)[-2500:], flush=True)
        restore(kept)

main(len(sys.argv) > 1)
