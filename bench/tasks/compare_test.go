package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// run1 is the result of one job in one pass; a cost below zero is not known.
func run1(id string, solved bool, cost float64, steps int) result {
	r := result{ID: id, Solved: solved, Seconds: float64(steps), Steps: &steps}
	if cost >= 0 {
		r.Cost = &cost
	}
	return r
}

func passOf(file string, jobs ...result) namedPass {
	return namedPass{file, results{Set: "s", Command: []string{"h"}, Jobs: jobs}}
}

// Passes of one job are averaged before the jobs are drawn again, so a program that is better in every job is
// "higher", one that is better in one and worse in another shows no difference, and the same files give the same
// answer.
func TestSeveralPassesArePairedJobByJob(t *testing.T) {
	var base, other []namedPass
	for _, name := range []string{"1", "2", "3"} {
		base = append(base, passOf("b"+name, run1("a", false, 1, 4), run1("b", false, 2, 6)))
		other = append(other, passOf("o"+name, run1("a", true, 3, 2), run1("b", true, 4, 8)))
	}
	ids, sides, err := byJob(base, other)
	if err != nil {
		t.Fatal(err)
	}
	solved, cost, steps := paired(ids, sides, measures[0]), paired(ids, sides, measures[1]), paired(ids, sides, measures[2])
	// Every job differs by the same, so the interval is the difference itself: three passes do not make it three.
	if *solved.Diff != 2 || solved.Low != 2 || solved.High != 2 || solved.Verdict != "higher" {
		t.Errorf("solved: %+v", solved)
	}
	if *cost.Base != 3 || *cost.Other != 7 || cost.Low != 4 || cost.High != 4 {
		t.Errorf("cost: %+v", cost)
	}
	if steps.Low != -4 || steps.High != 4 || steps.Verdict != noDifferenceSeen {
		t.Errorf("steps: %+v", steps)
	}
	var first, second strings.Builder
	if err := comparePasses(base, other, &first); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(other)
	if err := comparePasses(base, other, &second); err != nil {
		t.Fatal(err)
	}
	if first.String() != second.String() || !strings.Contains(first.String(), "seed 1") {
		t.Errorf("not the same answer, or no seed:\n%s\n%s", first.String(), second.String())
	}
}

// The jobs differ by 1, 2, 4 and so on, so almost every draw of jobs has a sum of its own and the ends of the interval
// hang on the seed. A seed that changes from call to call, or another one, does not give these figures.
func TestTheSeedOfTheIntervalIsFixed(t *testing.T) {
	var base, other []result
	for i := range 10 {
		id := string(rune('a' + i))
		base = append(base, run1(id, true, 0, 1))
		other = append(other, run1(id, true, float64(int(1)<<i), 1))
	}
	ids, sides, err := byJob([]namedPass{passOf("b", base...)}, []namedPass{passOf("o", other...)})
	if err != nil {
		t.Fatal(err)
	}
	if d := paired(ids, sides, measures[1]); d.Low != 222 || d.High != 2092 {
		t.Errorf("cost: from %v to %v", d.Low, d.High)
	}
}

func TestPassesThatDoNotFitAreNotCompared(t *testing.T) {
	whole := passOf("whole", run1("a", true, 1, 1), run1("b", true, 1, 1))
	otherSet := passOf("other-set", run1("a", true, 1, 1), run1("b", true, 1, 1))
	otherSet.Set = "t"
	otherCommand := passOf("other-command", run1("a", true, 1, 1), run1("b", true, 1, 1))
	otherCommand.Command = []string{"i"}
	for why, passes := range map[string][]namedPass{
		"different sets":        {whole, otherSet},
		"short lacks the job b": {whole, passOf("short", run1("a", true, 1, 1))},
		"the job a twice":       {whole, passOf("twice", run1("a", true, 1, 1), run1("a", true, 1, 1), run1("b", true, 1, 1))},
		"not of one command":    {whole, otherCommand},
	} {
		// In either program.
		for _, sides := range [][2][]namedPass{{passes, {whole}}, {{whole}, passes}} {
			if err := comparePasses(sides[0], sides[1], io.Discard); err == nil || !strings.Contains(err.Error(), why) {
				t.Errorf("%s: %v", why, err)
			}
		}
	}
}

func TestAnUnknownCostStaysUnknownInTheComparison(t *testing.T) {
	base := []namedPass{passOf("b1", run1("a", true, 1, 1)), passOf("b2", run1("a", true, -1, 1))}
	other := []namedPass{passOf("o1", run1("a", true, 2, 1))}
	ids, sides, err := byJob(base, other)
	if err != nil {
		t.Fatal(err)
	}
	if d := paired(ids, sides, measures[1]); d.Base != nil || d.Diff != nil || d.Verdict != notKnown || d.Other == nil || *d.Other != 2 {
		t.Errorf("cost: %+v", d)
	}
	var out strings.Builder
	if err := comparePasses(base, other, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "base not known, other 2, difference not known, 95 % interval not known: not known") {
		t.Error(out.String())
	}
}

// write puts v into a file of dir.
func write(t *testing.T, dir, name string, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestTheProgramComparesBothWays(t *testing.T) {
	dir := t.TempDir()
	p := passOf("", run1("a", true, 1, 1)).results
	a, b, c := write(t, dir, "a.json", p), write(t, dir, "b.json", p), write(t, dir, "c.json", p)
	for _, args := range [][]string{{"compare", a, b, c}, {"compare", "-base", a + "," + b, "-other", c}} {
		if err := run(context.Background(), args, io.Discard, io.Discard); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, args := range [][]string{{"compare", "-base", a}, {"compare", "-base", a, "-other", b, c}, {"compare", "-base", a + "," + a, "-other", c}} {
		if err := run(context.Background(), args, io.Discard, io.Discard); err == nil {
			t.Errorf("accepted: %v", args)
		}
	}
}

// A folder of jobs from outside has the same proofs as the set of the program.
func TestJobsOfAFolder(t *testing.T) {
	dir := t.TempDir()
	put := func(text string) {
		if err := os.WriteFile(filepath.Join(dir, "made.txtar"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func() (string, error) {
		var out strings.Builder
		err := run(context.Background(), []string{"check", "-jobs", dir}, &out, io.Discard)
		return out.String(), err
	}
	put(oneJob + "-- solution/done --\nyes\n")
	if out, err := check(); err != nil || !strings.Contains(out, "1 jobs, every check") {
		t.Errorf("a right folder: %q %v", out, err)
	}
	table, results := filepath.Join(dir, "prices.json"), filepath.Join(dir, "out.json")
	if err := os.WriteFile(table, []byte(`{"models":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	args := []string{"run", "-jobs", dir, "-prices", table, "-out", results, "--", "sh", "-c", "echo yes > done"}
	if err := run(context.Background(), args, &log, io.Discard); err != nil || !strings.Contains(log.String(), "solved 1 of 1") {
		t.Errorf("a run of the folder: %q %v", log.String(), err)
	}
	put(`{"kind":"code","steps":1,"seconds":1,"order":"o","check":{"files":[{"path":"a","matches":["1"]}]}}
-- start/a --
1
`)
	if _, err := check(); err == nil || !strings.Contains(err.Error(), "passes on the untouched start folder") {
		t.Errorf("a job that passes untouched: %v", err)
	}
	if err := run(context.Background(), args, io.Discard, io.Discard); err == nil {
		t.Error("a folder with such a job was run")
	}
	if err := run(context.Background(), []string{"check", "-jobs", filepath.Join(dir, "absent")}, io.Discard, io.Discard); err == nil {
		t.Error("a folder that is not there was accepted")
	}
}

// The key that the settings name reaches the harness and no check.
func TestAKeyOfTheSettingsReachesNoCheck(t *testing.T) {
	t.Setenv("FX168_TEST_KEY", "placeholder")
	dir := t.TempDir()
	settings := write(t, dir, "settings.json", map[string]any{"models": []map[string]string{{"key_env": "FX168_TEST_KEY"}}})
	job := `{"kind":"code","steps":1,"seconds":20,"order":"o","check":{"run":["sh","-c","test -f done && test -z \"${FX168_TEST_KEY:-}\""]}}
-- solution/done --
yes
`
	if err := os.WriteFile(filepath.Join(dir, "made.txtar"), []byte(job), 0o600); err != nil {
		t.Fatal(err)
	}
	table, out := write(t, dir, "prices.json", map[string]any{"models": map[string]any{}}), filepath.Join(dir, "out.json")
	const harness = `test -n "${FX168_TEST_KEY:-}" && echo yes > done`
	for name, args := range map[string][]string{
		"-settings":     {"-settings", settings, "--", "sh", "-c", harness},
		"-config":       {"--", "sh", "-c", harness, "sh", "-config", settings},
		"-config= ":     {"--", "sh", "-c", harness, "sh", "--config=" + settings},
		"other -config": {"-settings", settings, "--", "sh", "-c", harness, "sh", "-config", table + ".absent"},
	} {
		var log strings.Builder
		all := append([]string{"run", "-jobs", dir, "-prices", table, "-out", out}, args...)
		if err := run(context.Background(), all, &log, io.Discard); err != nil {
			t.Errorf("%s: %v", name, err)
		} else if !strings.Contains(log.String(), "withheld from the checks: FX168_TEST_KEY") || !strings.Contains(log.String(), "solved 1 of 1") {
			t.Errorf("%s: %s", name, log.String())
		}
	}
	all := []string{"run", "-jobs", dir, "-prices", table, "-out", out, "--", "sh", "-c", harness, "sh", "-config", settings + ".absent"}
	if err := run(context.Background(), all, io.Discard, io.Discard); err == nil {
		t.Error("a -config that cannot be read was passed over in silence")
	}
}

// What stands in key_env and is no name of a variable may be the key itself: it is refused and never shown.
func TestAValueInKeyEnvIsNotShown(t *testing.T) {
	const value = "placeholder-written-in-the-wrong-place"
	settings := write(t, t.TempDir(), "settings.json", map[string]any{"models": []map[string]string{{"key_env": value}}})
	var out, errs strings.Builder
	err := run(context.Background(), []string{"check", "-settings", settings}, &out, &errs)
	if err == nil || !strings.Contains(err.Error(), settings) {
		t.Errorf("not refused by the name of the settings: %v", err)
	}
	if shown := out.String() + errs.String() + fmt.Sprint(err); strings.Contains(shown, value) {
		t.Errorf("the value is shown:\n%s", shown)
	}
}
