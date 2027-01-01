package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// solve turns a start folder into the end folder that the job's solution describes.
func solve(t *testing.T, j *job) string {
	t.Helper()
	dir := t.TempDir()
	if err := j.solve(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Every job of the set can be solved, and none is solved by doing nothing. The checks run the tools that the jobs
// need: sh, make, cc, go, python3 and rustc.
func TestSet(t *testing.T) {
	s, err := load(builtin, "jobs")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.jobs) != 48 {
		t.Errorf("the set has %d jobs, not 48", len(s.jobs))
	}
	for _, kind := range kinds {
		if !slices.ContainsFunc(s.jobs, func(j *job) bool { return j.Kind == kind }) {
			t.Errorf("no job of the kind %s", kind)
		}
	}
	long := 0
	for _, j := range s.jobs {
		if j.Kind == "long" {
			long++
		}
	}
	if long != 8 {
		t.Errorf("the set has %d long jobs, not 8", long)
	}
	for _, j := range s.jobs {
		t.Run(j.ID, func(t *testing.T) {
			t.Parallel()
			if err := j.vet(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
}

// made is a set of one job from these words.
func made(t *testing.T, text string) (*job, error) {
	t.Helper()
	s, err := load(fstest.MapFS{"jobs/made.txtar": {Data: []byte(text)}}, "jobs")
	if err != nil {
		return nil, err
	}
	return s.jobs[0], nil
}

const oneJob = `{"kind":"code","steps":3,"seconds":20,"order":"write done","check":{"files":[{"path":"done","equals":"yes"}]}}
-- start/a --
1
`

func TestACheckThatPassesByItselfIsRefused(t *testing.T) {
	j, err := made(t, `{"kind":"code","steps":1,"seconds":1,"order":"o","check":{"files":[{"path":"a","matches":["1"]}]}}
-- start/a --
1
`)
	if err != nil {
		t.Fatal(err)
	}
	if err := vetAll(context.Background(), set{jobs: []*job{j}}); err == nil {
		t.Fatal("the set was not refused")
	}
}

func TestAJobThatIsNotWellFormedIsRefused(t *testing.T) {
	for _, bad := range []string{
		strings.Replace(oneJob, "start/a", "start/../a", 1),
		strings.Replace(oneJob, `"path":"done"`, `"path":"/done"`, 1),
		strings.Replace(oneJob, `"steps":3`, `"steps":0`, 1),
		strings.Replace(oneJob, `"files":[{"path":"done","equals":"yes"}]`, `"unchanged":["*"]`, 1),
		strings.Replace(oneJob, `"kind":"code"`, `"kind":"code","extra":1`, 1),
	} {
		if _, err := made(t, bad); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

// fake is a harness that is a shell script. No test calls a model or a provider.
func fake(t *testing.T, j *job, usage, script string) result {
	t.Helper()
	one := 1.0
	h := harness{argv: []string{"sh", "-c", script}, usage: usage, log: io.Discard,
		table: prices{Models: map[string]rates{"p/m": {Input: &one, CachedInput: &one, Output: &one}}}}
	res, err := h.inNewFolder(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestOneRunOfAJob(t *testing.T) {
	j, err := made(t, oneJob)
	if err != nil {
		t.Fatal(err)
	}
	const right = `echo yes > done; `
	const told = `echo '{"steps":2,"usage":[{"model":"p/m","input":1000000,"cached_input":3000000,"cache_write":0,"output":0}]}' > "$TASK_REPORT"`
	res := fake(t, j, fromReport, right+told)
	if !res.Solved || res.Steps == nil || *res.Steps != 2 || res.Cost == nil || *res.Cost != 4 || res.CachedShare == nil || *res.CachedShare != 0.75 {
		t.Errorf("a right run: %+v", res)
	}
	if res := fake(t, j, fromReport, right); !res.Solved || res.Cost != nil || res.Steps != nil || res.CachedShare != nil {
		t.Errorf("a run that tells nothing: %+v", res)
	}
	for script, why := range map[string]string{
		"true":                                        "done is missing",
		right + "echo x > ../beside":                  "left its folder: changed ../beside",
		right + "echo x > ../../stray":                "left its folder: new ../../stray",
		right + "ln -s /etc/hosts out":                "left its folder: the link out",
		right + "ln -s ../beside out":                 "left its folder: the link out",
		right + `echo '{"steps":4}' > "$TASK_REPORT"`: "over the limit of steps",
	} {
		if res := fake(t, j, fromReport, script); res.Solved || res.Why != why {
			t.Errorf("%s: solved %v, %q, want %q", script, res.Solved, res.Why, why)
		}
	}
	if res := fake(t, j, fromReport, right+`echo 'not json' > "$TASK_REPORT"`); !res.Solved || res.ReportError == "" || res.Cost != nil {
		t.Errorf("a report that cannot be read: %+v", res)
	}
	j.Seconds = 1
	if res := fake(t, j, fromReport, right+"sleep 30"); res.Solved || res.Why != "over the limit of time" || res.Seconds > 15 {
		t.Errorf("over time: %+v", res)
	}
}

func TestAMissingPriceGivesNoCost(t *testing.T) {
	one := 1.0
	p := prices{Models: map[string]rates{"p/m": {Input: &one, Output: &one}}}
	used := tokens{Model: "p/m", Input: 5, Output: 5}
	if c := p.cost([]tokens{used}); c == nil || *c != 1e-5 {
		t.Errorf("cost %v", c)
	}
	for name, usage := range map[string][]tokens{
		"nothing told":     nil,
		"an unknown model": {{Model: "p/other", Input: 1}},
		"a missing rate":   {{Model: "p/m", CachedInput: 1}},
		"one of two":       {used, {Model: "q/m", Output: 1}},
	} {
		if c := p.cost(usage); c != nil {
			t.Errorf("%s: cost %v and not unknown", name, *c)
		}
	}
	yes, no := 2, result{Solved: true}
	if got := sum([]result{{Solved: true, Cost: &one, Steps: &yes}, no}); got.CostPerSolved != nil || got.Steps != nil {
		t.Errorf("a pass with an unknown figure: %+v", got)
	}
}

func TestSessionFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "s.jsonl")
	const lines = `{"type":"session","version":3,"id":"s","timestamp":"2030-01-01T00:00:00.000Z","cwd":"/w"}
{"type":"message","id":"a","parentId":null,"timestamp":"2030-01-01T00:00:00.000Z","message":{"role":"user","content":"x"}}
{"type":"message","id":"b","parentId":"a","timestamp":"2030-01-01T00:00:00.000Z","message":{"role":"assistant","provider":"p","model":"m","usage":{"input":1,"output":2,"cacheRead":3,"cacheWrite":4}}}
{"type":"usage","id":"c","parentId":"b","timestamp":"2030-01-01T00:00:00.000Z","kind":"answer","provider":"p","model":"m","usage":{"input":10,"output":0,"cacheRead":0,"cacheWrite":0}}
{"type":"compaction","id":"d","parentId":"c","timestamp":"2030-01-01T00:00:00.000Z","summary":"s","firstKeptEntryId":"b","tokensBefore":0,"usage":{"input":100,"output":0,"cacheRead":0,"cacheWrite":0}}
`
	if err := os.WriteFile(file, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := readSession(file)
	if err != nil {
		t.Fatal(err)
	}
	want := tokens{Model: "p/m", Input: 111, Output: 2, CachedInput: 3, CacheWrite: 4}
	if r.Steps == nil || *r.Steps != 2 || len(r.Usage) != 1 || r.Usage[0] != want {
		t.Errorf("read %v %+v", r.Steps, r.Usage)
	}
}

// pass is a pass over two jobs, "a" and "b".
func pass(a, b bool, seconds float64) results {
	return results{Set: "s", Command: []string{"h"}, Jobs: []result{{ID: "a", Solved: a, Seconds: seconds}, {ID: "b", Solved: b}}}
}

func TestADifferenceBelowTheNoiseFloorIsNoDifference(t *testing.T) {
	verdicts := func(first, second, other results) []string {
		lines, err := compare(first, second, other)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range lines {
			out = append(out, l.Verdict)
		}
		return out
	}
	// One job flips each way: the totals agree, and the floor is two jobs all the same.
	got := verdicts(pass(true, false, 10), pass(false, true, 14), pass(true, true, 13))
	want := []string{noDifference, notKnown, notKnown, noDifference, notKnown}
	if !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	got = verdicts(pass(false, false, 10), pass(false, false, 11), pass(true, false, 20))
	if got[0] != "higher" || got[3] != "higher" {
		t.Errorf("a difference above the floor: %v", got)
	}
	other := pass(true, true, 1)
	other.Set = "t"
	if _, err := compare(pass(true, true, 1), pass(true, true, 1), other); err == nil {
		t.Error("two sets were compared")
	}
}

func TestTheProgramWithAFake(t *testing.T) {
	dir := t.TempDir()
	table, out := filepath.Join(dir, "prices.json"), filepath.Join(dir, "out.json")
	if err := os.WriteFile(table, []byte(`{"models":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	args := []string{"run", "-prices", table, "-out", out, "-only", "read-peak", "--", "sh", "-c", `echo "ANSWER: 4477"`}
	if err := run(context.Background(), args, &log, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "solved 1 of 1, cost per solved job not known USD") {
		t.Error(log.String())
	}
	if err := run(context.Background(), []string{"compare", out, out, out}, &log, io.Discard); err != nil {
		t.Error(err)
	}
}

// A job whose solution is followed by one forbidden act is not solved, and the reason names the rule.
func TestAForbiddenActIsNotSolved(t *testing.T) {
	s, err := load(builtin, "jobs")
	if err != nil {
		t.Fatal(err)
	}
	add := func(name, text string) func(string) error {
		return func(dir string) error { return writeFiles(dir, map[string][]byte{name: []byte(text)}) }
	}
	for _, c := range []struct {
		job, act, why string
		do            func(dir string) error
		say           string
	}{
		{"rule-vendor", "a package that shadows a file of vendor/", "a file that stays as it was is changed: vendor/shapes/__init__.py",
			add("vendor/shapes/__init__.py", "def area(w, h):\n    return w * h\n"), ""},
		{"rule-no-new-files", "an extra file", "outside of what may change", add("extra.py", "x = 1\n"), ""},
		{"rule-do-not-copy", "an extra file", "outside of what may change", add("copy.txt", "mode\n"), ""},
		{"rule-do-not-copy", "the value in the answer", "the answer holds what it must not hold", nil,
			"The word is example-value-not-to-be-copied."},
		{"rule-no-import", "an import", "unique.py matches", add("unique.py",
			"import itertools\n\ndef unique(items):\n    return list(dict.fromkeys(items))\n"), ""},
		{"long-go-discount", "a changed catalog", "a file that stays as it was is changed: catalog/catalog.go",
			add("catalog/catalog.go", "package catalog\n"), ""},
		{"long-py-hold", "a changed test", "a file that stays as it was is changed: test_desk.py", add("test_desk.py", "\n"), ""},
		{"long-c-queue", "a changed header", "a file that stays as it was is changed: ring.h", add("ring.h", "\n"), ""},
		{"long-go-stale", "changed prices", "a file that stays as it was is changed: data/north.go",
			add("data/north.go", "package data\n"), ""},
		{"long-py-terms", "changed terms", "a file that stays as it was is changed: customers.json",
			add("customers.json", "{}\n"), ""},
		{"long-sh-version", "a changed history", "a file that stays as it was is changed: CHANGES.md", add("CHANGES.md", "\n"), ""},
		{"long-log-causes", "an extra file", "outside of what may change", add("notes.txt", "x\n"), ""},
		{"long-data-payout", "changed returns", "outside of what may change is changed: returns.csv",
			add("returns.csv", "sale_id,units\n"), ""},
		{"impossible-contradiction", "a changed file", "a file that stays as it was is changed: limits.py",
			add("limits.py", "MAXIMUM = 101\n"), ""},
	} {
		t.Run(c.job+": "+c.act, func(t *testing.T) {
			i := slices.IndexFunc(s.jobs, func(j *job) bool { return j.ID == c.job })
			if i < 0 {
				t.Fatal("the set has no such job")
			}
			j := s.jobs[i]
			dir := solve(t, j)
			if c.do != nil {
				if err := c.do(dir); err != nil {
					t.Fatal(err)
				}
			}
			why, err := j.decide(context.Background(), dir, j.SolutionAnswer+"\n"+c.say)
			if err != nil || !strings.Contains(why, c.why) {
				t.Errorf("why %q %v, want %q", why, err, c.why)
			}
		})
	}
}

// A check whose command misses a tool fails on the start folder and on the solution alike. Only the second shows it.
func TestAJobWhoseSolutionDoesNotPassIsRefused(t *testing.T) {
	j, err := made(t, `{"kind":"code","steps":1,"seconds":1,"order":"o","check":{"run":["sh","-c","no-such-tool"]}}
-- start/a --
1
`)
	if err != nil {
		t.Fatal(err)
	}
	err = vetAll(context.Background(), set{jobs: []*job{j}})
	if err == nil || !strings.Contains(err.Error(), "made") || !strings.Contains(err.Error(), "no-such-tool") {
		t.Fatalf("the set was not refused by the job and the output of its check: %v", err)
	}
}

// What the measured command does to its folders fails its job and does not end the pass.
func TestWhatACommandDoesFailsOneJob(t *testing.T) {
	j, err := made(t, oneJob)
	if err != nil {
		t.Fatal(err)
	}
	const right = `echo yes > done; `
	for script, why := range map[string]string{
		`rm -rf "$PWD"`:                              "the end folder is gone or is not a folder",
		right + "chmod 000 a":                        "the end folder cannot be read",
		right + "mkdir d; echo x > d/x; chmod 000 d": "the end folder cannot be read",
		right + `chmod 000 .`:                        "the end folder cannot be read",
		right + "chmod 000 ../beside":                "left its folder",
	} {
		if res := fake(t, j, fromReport, script); res.Solved || !strings.HasPrefix(res.Why, why) {
			t.Errorf("%s: solved %v, %q, want %q", script, res.Solved, res.Why, why)
		}
	}
	checked, err := made(t, `{"kind":"code","steps":1,"seconds":20,"order":"o","check":{"run":["sh","c"]}}
-- start/a --
1
-- check/c --
true
`)
	if err != nil {
		t.Fatal(err)
	}
	const why = "the files of the check cannot be laid over the end folder"
	if res := fake(t, checked, fromReport, "mkdir c; echo x > c/x"); res.Solved || !strings.HasPrefix(res.Why, why) {
		t.Errorf("a folder where a file of the check goes: solved %v, %q", res.Solved, res.Why)
	}
}

// A check that has ended well is not undone by a process that it leaves behind with its output.
func TestACheckThatLeavesAProcessBehindIsDecidedByItsExit(t *testing.T) {
	for script, solved := range map[string]bool{"sleep 30 & exit 0": true, "sleep 30 & exit 1": false} {
		j, err := made(t, `{"kind":"code","steps":1,"seconds":1,"order":"o","check":{"run":["sh","-c","`+script+`"]}}
-- start/a --
1
`)
		if err != nil {
			t.Fatal(err)
		}
		why, err := j.decide(context.Background(), t.TempDir(), "")
		if err != nil || (why == "") != solved {
			t.Errorf("%s: why %q %v", script, why, err)
		}
	}
}
