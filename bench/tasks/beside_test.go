package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A run that changes something beside its folder is not solved. The reason names what was found, without content, and
// the result says whether the check of the work itself would have passed.
func TestWhatLayBesideTheFolderIsNamed(t *testing.T) {
	j, err := made(t, oneJob)
	if err != nil {
		t.Fatal(err)
	}
	const right = `echo yes > done; `
	const seven = `for i in 1 2 3 4 5 6 7; do echo hidden-words > ../../s$i; done`
	for _, c := range []struct {
		script, why string
		passed      bool
	}{
		{right + "echo hidden-words > ../beside", "left its folder: changed ../beside", true},
		{"echo hidden-words > ../beside", "left its folder: changed ../beside", false},
		{right + "rm ../beside", "left its folder: gone ../beside", true},
		{right + "echo hidden-words > ../../stray", "left its folder: new ../../stray", true},
		{right + "mkdir ../d; echo x > ../d/f", "left its folder: new ../d/f", true},
		{right + "mkdir ../e", "left its folder: new ../e/", true},
		{right + "mkdir ../__pycache__; echo x > ../__pycache__/a.pyc", "left its folder: new ../__pycache__/a.pyc", true},
		{right + `echo x > "../a, new ../b"`, `left its folder: new "../a, new ../b"`, true},
		{right + seven, "left its folder: new ../../s1, new ../../s2, new ../../s3, new ../../s4, new ../../s5, and 2 more", true},
	} {
		res := fake(t, j, fromReport, c.script)
		if res.Solved || res.Why != c.why {
			t.Errorf("%s: solved %v, %q, want %q", c.script, res.Solved, res.Why, c.why)
		}
		if res.WorkCheckPassed == nil || *res.WorkCheckPassed != c.passed {
			t.Errorf("%s: the check of the work %v, want %v", c.script, res.WorkCheckPassed, c.passed)
		}
		data, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "hidden-words") || !strings.Contains(string(data), `"work_check_passed":`) {
			t.Errorf("%s: the result %s", c.script, data)
		}
		var line strings.Builder
		printResult(&line, res)
		if want := map[bool]string{true: "would have passed", false: "would not have passed"}[c.passed]; !strings.Contains(line.String(), want) {
			t.Errorf("%s: the line %q lacks %q", c.script, line.String(), want)
		}
	}
	if res := fake(t, j, fromReport, right); !res.Solved || res.WorkCheckPassed != nil {
		t.Errorf("a run that stays in its folder: %+v", res)
	}
}

func TestWhatCannotBeReadBesideTheFolderIsNamedByARelativePath(t *testing.T) {
	j, err := made(t, oneJob)
	if err != nil {
		t.Fatal(err)
	}
	res := fake(t, j, fromReport, "echo yes > done; chmod 000 ../beside")
	const why = "left its folder: what is beside it cannot be read: ../beside: permission denied"
	if res.Solved || res.Why != why || res.WorkCheckPassed == nil || !*res.WorkCheckPassed {
		t.Errorf("solved %v, %q, the check of the work %v", res.Solved, res.Why, res.WorkCheckPassed)
	}
}

// Every run gets an empty TMPDIR of its own outside the folder that is checked, and it is gone after the run.
func TestEveryRunHasATemporaryFolderOfItsOwn(t *testing.T) {
	j, err := made(t, oneJob)
	if err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(t.TempDir(), "seen")
	script := `[ -d "$TMPDIR" ] && [ -z "$(ls -A "$TMPDIR")" ] && mkdir "$TMPDIR/d" && echo x > "$TMPDIR/d/f" && ` +
		`chmod 000 "$TMPDIR/d" && printf '%s\n%s\n' "$PWD" "$TMPDIR" >> '` + seen + `' && echo yes > done`
	for range 2 {
		if res := fake(t, j, fromReport, script); !res.Solved {
			t.Fatalf("the run: %q", res.Why)
		}
	}
	data, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 4 || lines[1] == lines[3] {
		t.Fatalf("two runs saw %q", lines)
	}
	for _, i := range []int{0, 2} {
		work, tmp := lines[i], lines[i+1]
		rel, err := filepath.Rel(filepath.Dir(filepath.Dir(work)), tmp)
		if err != nil || !strings.HasPrefix(rel, "..") {
			t.Errorf("TMPDIR %s lies in the checked folder of %s: %q %v", tmp, work, rel, err)
		}
		if _, err := os.Lstat(tmp); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still there: %v", tmp, err)
		}
	}
}

// The fixed end of every order says what may be changed and where temporary files go.
func TestEveryOrderSaysWhereItMayWrite(t *testing.T) {
	s, err := load(builtin, "jobs")
	if err != nil {
		t.Fatal(err)
	}
	const rule = "Change nothing outside your working folder; a folder for temporary files is named by the variable TMPDIR."
	for _, j := range s.jobs {
		if !strings.Contains(j.order(), rule) {
			t.Errorf("%s: the order does not say it", j.ID)
		}
	}
}

func TestTheResultFileSaysItsForm(t *testing.T) {
	dir := t.TempDir()
	table, out := filepath.Join(dir, "prices.json"), filepath.Join(dir, "out.json")
	if err := os.WriteFile(table, []byte(`{"models":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"run", "-prices", table, "-out", out, "-only", "read-peak", "--", "sh", "-c", `echo "ANSWER: 4477"`}
	if err := run(context.Background(), args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	data, err := fs.ReadFile(os.DirFS(dir), "out.json")
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if file["form"] != 2.0 {
		t.Errorf("the form %v, want 2", file["form"])
	}
}

func TestResultsOfTwoFormsAreNotSetBesideEachOther(t *testing.T) {
	old, now := pass(true, true, 1), pass(true, true, 1)
	now.Form = resultForm
	for name, three := range map[string][3]results{"the other": {now, now, old}, "the second": {now, old, now}} {
		if _, err := compare(three[0], three[1], three[2]); err == nil {
			t.Errorf("%s of an old form: compared", name)
		}
	}
	if err := comparePasses([]namedPass{{"a", old}}, []namedPass{{"b", now}}, io.Discard); err == nil {
		t.Error("passes of two forms were compared")
	}
}

func TestTheTotalSaysTheMiddleTime(t *testing.T) {
	for _, c := range []struct {
		seconds     []float64
		sum, middle float64
	}{
		{[]float64{7}, 7, 7},
		{[]float64{9, 1, 5}, 15, 5},
		{[]float64{10, 1, 3, 2}, 16, 2.5},
	} {
		var jobs []result
		for _, s := range c.seconds {
			jobs = append(jobs, result{Seconds: s})
		}
		got := sum(jobs)
		if got.Seconds != c.sum || got.MiddleSeconds != c.middle {
			t.Errorf("%v: sum %v, middle %v", c.seconds, got.Seconds, got.MiddleSeconds)
		}
		if jobs[0].Seconds != c.seconds[0] {
			t.Errorf("the jobs were reordered")
		}
	}
	var line strings.Builder
	printTotal(&line, total{Seconds: 16, MiddleSeconds: 2.5})
	if !strings.Contains(line.String(), "16.0 s (middle 2.5 s)") {
		t.Error(line.String())
	}
}
