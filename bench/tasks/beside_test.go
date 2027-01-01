package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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
		{right + `echo x > "../a, b"`, `left its folder: new "../a, b"`, true},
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

// A link in the folder that leads out keeps the work from being judged, also when something beside the folder changed:
// the result names both and says nothing about a check that did not run.
func TestALinkThatLeadsOutLeavesTheWorkUnjudged(t *testing.T) {
	j, err := made(t, oneJob)
	if err != nil {
		t.Fatal(err)
	}
	res := fake(t, j, fromReport, "echo yes > done; echo x > ../beside; ln -s /etc/hosts out")
	const why = "left its folder: changed ../beside, the link out"
	if res.Solved || res.Why != why || res.WorkCheckPassed != nil {
		t.Errorf("solved %v, %q, the check of the work %v", res.Solved, res.Why, res.WorkCheckPassed)
		if res.WorkCheckPassed != nil {
			t.Logf("the check of the work: %v", *res.WorkCheckPassed)
		}
	}
}

// A working folder that is replaced by a link is not walked: nothing of the folder it leads to is named.
func TestAWorkingFolderReplacedByALinkIsNotWalked(t *testing.T) {
	j, err := made(t, oneJob)
	if err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.Symlink("/etc/hosts", filepath.Join(other, "outside")); err != nil {
		t.Fatal(err)
	}
	res := fake(t, j, fromReport, "cd ..; rm -r work; ln -s '"+other+"' work")
	const why = "left its folder: new ."
	if res.Solved || res.Why != why || res.WorkCheckPassed == nil || *res.WorkCheckPassed {
		t.Errorf("solved %v, %q, the check of the work %v", res.Solved, res.Why, res.WorkCheckPassed)
	}
}

// The temporary folders that are looked at are the one of this process and /tmp, which programs name in full.
func TestTheTemporaryFolderAndTmpAreLookedAt(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	if got, want := temporaryFolders(), []string{temp, "/tmp"}; !slices.Equal(got, want) {
		t.Errorf("looked at %q, want %q", got, want)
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

// A pass through the program writes the version of the form, and it looks into the temporary folder of the machine.
func TestTheResultFileSaysItsFormAndWhatWasLeftBehind(t *testing.T) {
	dir, jobs, temp := t.TempDir(), t.TempDir(), t.TempDir()
	table, out := filepath.Join(dir, "prices.json"), filepath.Join(dir, "out.json")
	if err := errors.Join(os.WriteFile(table, []byte(`{"models":{}}`), 0o600),
		os.WriteFile(filepath.Join(jobs, "made.txtar"), []byte(oneJob+"-- solution/done --\nyes\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", temp)
	args := []string{"run", "-prices", table, "-out", out, "-jobs", jobs, "--",
		"sh", "-c", `echo yes > done; echo x > '` + filepath.Join(temp, "edit.py") + `'`}
	if err := run(context.Background(), args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	all, err := readResults(out)
	if err != nil {
		t.Fatal(err)
	}
	if all.Form != 2 {
		t.Errorf("the form %d, want 2", all.Form)
	}
	// Other programs may write to /tmp meanwhile; the folder of TMPDIR is looked at first.
	if len(all.Jobs) != 1 || !all.Jobs[0].Solved || len(all.Jobs[0].LeftBehind) == 0 || all.Jobs[0].LeftBehind[0] != "edit.py" {
		t.Errorf("the pass: %+v", all.Jobs)
	}
}

// What a run leaves in the temporary folder of the machine is named, at most five names. It does not decide the job,
// nothing is removed, and the folders of the run itself do not count.
func TestWhatIsLeftInTheTemporaryFolderOfTheMachineIsNamed(t *testing.T) {
	j, err := made(t, oneJob)
	if err != nil {
		t.Fatal(err)
	}
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp) // the folders of the run lie in the folder that is looked at
	if err := os.WriteFile(filepath.Join(temp, "earlier"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h := harness{usage: fromReport, log: io.Discard, shared: []string{temp}}
	at := func(script string) result {
		t.Helper()
		h.argv = []string{"sh", "-c", script}
		res, err := h.inNewFolder(context.Background(), j)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := at(`echo yes > done; echo x > "$TMPDIR/own"; echo x > '` + temp + `/earlier'`)
	data, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Solved || res.LeftBehind != nil || strings.Contains(string(data), "left_behind") {
		t.Errorf("nothing new: %s", data)
	}
	res = at(`echo yes > done; for n in g f e d c b; do echo x > '` + temp + `'/$n; done; mkdir '` + temp + `/a, b'`)
	if want := []string{`"a, b"`, "b", "c", "d", "e"}; !res.Solved || !slices.Equal(res.LeftBehind, want) {
		t.Errorf("solved %v, left behind %q, want %q", res.Solved, res.LeftBehind, want)
	}
	var line strings.Builder
	printResult(&line, res)
	if !strings.Contains(line.String(), `left behind: "a, b", b, c, d, e`) {
		t.Errorf("the line %q", line.String())
	}
	if _, err := os.Stat(filepath.Join(temp, "g")); err != nil {
		t.Errorf("a file was removed: %v", err)
	}
	if res := at(`echo x > '` + temp + `/kept'; echo x > ../beside`); !slices.Equal(res.LeftBehind, []string{"kept"}) {
		t.Errorf("a run that left its folder: %q", res.LeftBehind)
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
