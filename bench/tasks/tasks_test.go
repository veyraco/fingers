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
	if err := writeFiles(dir, j.start); err != nil {
		t.Fatal(err)
	}
	for _, name := range j.SolutionRemove {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeFiles(dir, j.solution); err != nil {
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
	if len(s.jobs) != 40 {
		t.Errorf("the set has %d jobs, not 40", len(s.jobs))
	}
	for _, kind := range kinds {
		if !slices.ContainsFunc(s.jobs, func(j *job) bool { return j.Kind == kind }) {
			t.Errorf("no job of the kind %s", kind)
		}
	}
	for _, j := range s.jobs {
		t.Run(j.ID, func(t *testing.T) {
			t.Parallel()
			if err := j.vet(context.Background()); err != nil {
				t.Error(err)
			}
			why, err := j.decide(context.Background(), solve(t, j), j.SolutionAnswer)
			if err != nil || why != "" {
				t.Errorf("the solution does not solve the job: %q %v", why, err)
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
		right + "echo x > ../beside":                  "left its folder",
		right + "echo x > ../../stray":                "left its folder",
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
