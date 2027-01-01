package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The places where a harness tells steps and tokens.
const (
	fromReport  = "report"  // the file $TASK_REPORT
	fromSession = "session" // a session file of Fingers at $TASK_SESSION
)

// answerBytes is how much of the standard output of a harness is kept.
const answerBytes = 1 << 20

// harness is the command that is measured. The program knows no harness of its own.
type harness struct {
	argv  []string // {order}, {session} and {report} in an argument are replaced
	usage string
	table prices
	log   io.Writer // where the standard error of the command goes
	// shared are the temporary folders of the machine, in which a run is looked at for what it left behind. A program
	// can write there by the full name, whatever TMPDIR says.
	shared []string
}

// result is what became of one job.
type result struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Solved bool   `json:"solved"`
	Why    string `json:"why,omitempty"` // why it is not solved
	// WorkCheckPassed is set when something beside the folder of the job was found changed: whether the check of the
	// work itself would have passed. The job counts as not solved whatever it says.
	WorkCheckPassed *bool `json:"work_check_passed,omitempty"`
	// LeftBehind names what is new directly under a temporary folder of the machine after the run. It decides
	// nothing, and nothing of it is removed: the program may not own the machine.
	LeftBehind  []string `json:"left_behind,omitempty"`
	Exit        int      `json:"exit"`                   // of the command; it does not decide the job
	ReportError string   `json:"report_error,omitempty"` // why what the harness told cannot be read
	Steps       *int     `json:"steps"`
	Seconds     float64  `json:"seconds"`
	Usage       []tokens `json:"usage,omitempty"`
	Cost        *float64 `json:"cost_usd"` // what the job cost, solved or not; null: not known
	CachedShare *float64 `json:"cached_input_share"`
}

// capped keeps the first answerBytes of what is written to it.
type capped struct{ bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	if room := answerBytes - c.Len(); room > 0 {
		c.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// one runs one job in base, an empty folder: base/job/work is the start folder and base/job/side holds what the
// harness tells. Whatever else changes in base means that the job left its folder. This sees what happens beside
// the folder and no more: it is no sandbox. The command gets an empty TMPDIR of its own outside base, which is
// removed after the job, so that no run finds the files of an earlier one. An error means that the measurement
// itself failed.
func (h harness) one(ctx context.Context, j *job, base string) (res result, err error) {
	res = result{ID: j.ID, Kind: j.Kind}
	work, side := filepath.Join(base, "job", "work"), filepath.Join(base, "job", "side")
	if err := errors.Join(os.MkdirAll(work, 0o755), os.MkdirAll(side, 0o755), writeFiles(work, j.start),
		os.WriteFile(filepath.Join(base, "job", "beside"), []byte(j.ID+"\n"), 0o644)); err != nil {
		return res, err
	}
	around := func() (map[string][]byte, error) { return snapshot(base, "job/work", "job/side") }
	before, err := around()
	if err != nil {
		return res, err
	}
	tmp, err := os.MkdirTemp("", "task-tmp-")
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, removeAll(tmp)) }()
	if tmp, err = filepath.Abs(tmp); err != nil { // the command runs in the folder of the job
		return res, err
	}
	// The folders of the run are there by now, so that they do not count as left behind.
	there, err := directlyIn(h.shared)
	if err != nil {
		return res, err
	}
	reportFile, sessionFile := filepath.Join(side, "report.json"), filepath.Join(side, "session.jsonl")
	words := strings.NewReplacer("{order}", j.order(), "{session}", sessionFile, "{report}", reportFile)
	argv := make([]string, len(h.argv))
	for i, a := range h.argv {
		argv[i] = words.Replace(a)
	}

	limit := time.Duration(j.Seconds) * time.Second
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(limited, argv[0], argv[1:]...)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "TASK_REPORT="+reportFile, "TASK_SESSION="+sessionFile,
		fmt.Sprintf("TASK_MAX_STEPS=%d", j.Steps), fmt.Sprintf("TASK_MAX_SECONDS=%d", j.Seconds), "TMPDIR="+tmp)
	cmd.Stdin = strings.NewReader(j.order())
	var answer capped
	cmd.Stdout, cmd.Stderr = &answer, h.log
	group(cmd)
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return res, fmt.Errorf("the command cannot be started: %w", err)
	}
	err = cmd.Wait()
	endGroup(cmd)
	res.Seconds = time.Since(start).Seconds()
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	res.Exit = cmd.ProcessState.ExitCode()
	now, nowErr := directlyIn(h.shared)
	if nowErr != nil {
		return res, nowErr
	}
	res.LeftBehind = newNames(there, now)
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) && !errors.Is(err, exec.ErrWaitDelay) && limited.Err() == nil {
		return res, fmt.Errorf("the command: %w", err)
	}

	var told report
	if h.usage == fromSession {
		told, err = readSession(sessionFile)
	} else {
		told, err = readReport(reportFile)
	}
	if err != nil { // what the harness wrote cannot be read: nothing of it is known
		told, res.ReportError = report{}, err.Error()
	}
	res.Steps, res.Usage = told.Steps, told.Usage
	res.Cost, res.CachedShare = h.table.cost(told.Usage), cachedShare(told.Usage)
	text := answer.String()
	if told.Answer != nil {
		text = *told.Answer
	}

	left := ""
	if after, err := around(); err != nil {
		left = "left its folder: what is beside it cannot be read: " + unreadable(base, err)
	} else if found := beside(before, after); len(found) > 0 {
		left = "left its folder: " + listed(found)
	}
	switch {
	case left != "": // the work is decided all the same, so that the result can say what it was worth
		why, err := j.decide(ctx, work, text)
		if err != nil {
			return res, err
		}
		res.Why = left
		// A link that leads out ends the check before it reads any content: then the work was not judged. Only a real
		// folder is walked: a working folder that is replaced by a link may lead anywhere on the machine.
		link := ""
		if info, err := os.Lstat(work); err == nil && info.IsDir() {
			if l, err := linkOut(work); err == nil {
				link = l
			}
		}
		if link != "" {
			res.Why += ", the link " + shown(filepath.ToSlash(link))
		} else {
			passed := why == ""
			res.WorkCheckPassed = &passed
		}
	case limited.Err() != nil:
		res.Why = "over the limit of time"
	case told.Steps != nil && *told.Steps > j.Steps:
		res.Why = "over the limit of steps"
	default:
		why, err := j.decide(ctx, work, text)
		if err != nil {
			return res, err
		}
		res.Why, res.Solved = why, why == ""
	}
	return res, nil
}

// temporaryFolders are the temporary folders of the machine: the one of this process and /tmp, which programs name in
// full.
func temporaryFolders() []string {
	return slices.Compact([]string{filepath.Clean(os.TempDir()), "/tmp"})
}

// directlyIn returns the paths of what lies directly in the folders, folder by folder and sorted in each. It reads the
// names only. A folder that is not there holds nothing.
func directlyIn(folders []string) ([]string, error) {
	var out []string
	for _, folder := range folders {
		entries, err := os.ReadDir(folder)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("a temporary folder of the machine: %w", err)
		}
		for _, e := range entries {
			out = append(out, filepath.Join(folder, e.Name()))
		}
	}
	return out, nil
}

// newNames returns the names of at most namesShown paths of now that were not there before.
func newNames(there, now []string) []string {
	known := map[string]bool{}
	for _, path := range there {
		known[path] = true
	}
	var out []string
	for _, path := range now {
		if !known[path] && len(out) < namesShown {
			out = append(out, shown(filepath.Base(path)))
		}
	}
	return out
}

// namesShown is how many names a result gives of what was found, beside the folder of a job or left behind.
const namesShown = 5

// beside says what differs between two snapshots of what is around the folder of a job: every new, changed or gone
// file, link or empty folder, as a path from the folder of the job, never its content. Unlike changed it leaves
// nothing out: what lies beside the folder counts whatever it is. A folder is not named when something in it is.
func beside(before, after map[string][]byte) []string {
	how := map[string]string{}
	for name, data := range before {
		if now, ok := after[name]; !ok {
			how[name] = "gone"
		} else if !bytes.Equal(data, now) {
			how[name] = "changed"
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			how[name] = "new"
		}
	}
	names := slices.Sorted(maps.Keys(how))
	var out []string
	for i, name := range names {
		// The names are sorted: what lies in a folder comes right after it.
		if strings.HasSuffix(name, "/") && i+1 < len(names) && strings.HasPrefix(names[i+1], name) {
			continue
		}
		out = append(out, how[name]+" "+fromWork(name))
	}
	return out
}

// fromWork writes a path below the base of a job as the command in its folder would.
func fromWork(name string) string {
	rel, err := filepath.Rel("job/work", filepath.FromSlash(name))
	if err != nil {
		rel = name
	}
	rel = filepath.ToSlash(rel)
	if strings.HasSuffix(name, "/") {
		rel += "/"
	}
	return shown(rel)
}

// shown quotes a name that could be read as more than one name, or as more than a name.
func shown(name string) string {
	if quoted := strconv.Quote(name); quoted != `"`+name+`"` || strings.Contains(name, ", ") {
		return quoted
	}
	return name
}

// listed joins the first namesShown of what was found and counts the rest.
func listed(found []string) string {
	if more := len(found) - namesShown; more > 0 {
		return fmt.Sprintf("%s, and %d more", strings.Join(found[:namesShown], ", "), more)
	}
	return strings.Join(found, ", ")
}

// unreadable says why a snapshot of base failed without naming where base is on this machine.
func unreadable(base string, err error) string {
	var failed *fs.PathError
	if errors.As(err, &failed) {
		if name, relErr := filepath.Rel(base, failed.Path); relErr == nil {
			return fromWork(filepath.ToSlash(name)) + ": " + failed.Err.Error()
		}
	}
	return "an error without a path"
}
