package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// checkLimit is how long the command of a check may run.
const checkLimit = 90 * time.Second

// writeFiles writes files below dir. A file that is there already is replaced.
func writeFiles(dir string, files map[string][]byte) error {
	for name, data := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		// What stands there goes first, so that nothing is written through a link.
		if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// removeAll removes a folder of a job. What ran there may have taken the rights of a folder away, so they are
// given back first.
func removeAll(dir string) error {
	_ = filepath.WalkDir(dir, func(full string, d fs.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(full, 0o755) // what cannot be changed shows in RemoveAll
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// junk are the files that running the code of a job leaves behind by itself. No check counts them as changes.
func junk(name string) bool {
	return strings.Contains("/"+name, "/__pycache__/") || strings.HasSuffix(name, ".pyc") || strings.HasPrefix(name, "target/")
}

// snapshot reads every file below dir, without following a link: a link is held as its target. skip names the
// folders that are left out.
func snapshot(dir string, skip ...string) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, full)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		switch {
		case d.IsDir() && slices.Contains(skip, name):
			return fs.SkipDir
		case d.IsDir():
			if name != "." {
				out[name+"/"] = nil
			}
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(full)
			if err != nil {
				return err
			}
			out[name] = []byte("link to " + target)
		case d.Type().IsRegular():
			data, err := os.ReadFile(full)
			if err != nil {
				return err
			}
			out[name] = data
		default:
			out[name] = []byte("not a file")
		}
		return nil
	})
	return out, err
}

// linkOut returns a link below dir that leads out of it, or "". A link that leads nowhere counts by its words.
func linkOut(dir string) (string, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	found := ""
	err = filepath.WalkDir(root, func(full string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 || found != "" {
			return err
		}
		target, err := filepath.EvalSymlinks(full)
		if err != nil {
			if target, err = os.Readlink(full); err != nil {
				return err
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(full), target)
			}
		}
		if rel, err := filepath.Rel(root, target); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			found, _ = filepath.Rel(root, full)
		}
		return nil
	})
	return found, err
}

// matches reports whether a pattern of a check names a file: "*" every file, "dir/**" everything below dir,
// and else the rules of path.Match.
func matches(pattern, name string) bool {
	if pattern == "*" {
		return true
	}
	if dir, ok := strings.CutSuffix(pattern, "/**"); ok {
		return strings.HasPrefix(name, dir+"/")
	}
	ok, _ := path.Match(pattern, name)
	return ok
}

func named(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { return matches(p, name) })
}

// changed returns the files that were added, changed or removed, without junk and folders.
func changed(before, after map[string][]byte) []string {
	var out []string
	for name, data := range before {
		now, ok := after[name]
		if !ok || !bytes.Equal(data, now) {
			out = append(out, name)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			out = append(out, name)
		}
	}
	out = slices.DeleteFunc(out, func(name string) bool { return strings.HasSuffix(name, "/") || junk(name) })
	slices.Sort(out)
	return out
}

// plainText drops what no check of a file compares: carriage returns and white space at the end of lines.
func plainText(text string) string {
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t\r")
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

// answerLine matches the line "ANSWER: <value>" with this value, also when it is set in bold.
func answerLine(value string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^[ \t*_]*ANSWER:[ \t*_` + "`" + `]*` + regexp.QuoteMeta(value) + `[ \t*_.` + "`" + `]*\r?$`)
}

// decide decides the end folder dir and the answer of a job. It returns why the job is not solved, or "". What was
// done to the end folder is such a reason, also when it keeps the folder from being read. An error means that the
// check itself could not be carried out.
func (j *job) decide(ctx context.Context, dir, answer string) (why string, err error) {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return "the end folder is gone or is not a folder", nil
	}
	out, err := linkOut(dir)
	if err != nil {
		return "the end folder cannot be read: " + err.Error(), nil
	}
	if out != "" {
		return "left its folder: the link " + out, nil
	}
	c := j.Check
	if c.AnswerIs != "" && !answerLine(c.AnswerIs).MatchString(answer) {
		return "the answer has not the right value", nil
	}
	for _, e := range c.Answer {
		if !regexp.MustCompile(e).MatchString(answer) {
			return "the answer does not match " + e, nil
		}
	}
	for _, e := range c.Lacks {
		if regexp.MustCompile(e).MatchString(answer) {
			return "the answer holds what it must not hold", nil
		}
	}
	after, err := snapshot(dir)
	if err != nil {
		return "the end folder cannot be read: " + err.Error(), nil
	}
	for _, name := range changed(j.start, after) {
		if named(c.Unchanged, name) {
			return "a file that stays as it was is changed: " + name, nil
		}
		if len(c.Only) > 0 && !named(c.Only, name) {
			return "a file outside of what may change is changed: " + name, nil
		}
	}
	for _, want := range c.Files {
		data, ok := after[want.Path]
		switch {
		case want.Absent && ok:
			return want.Path + " is still there", nil
		case want.Absent:
			continue
		case !ok:
			return want.Path + " is missing", nil
		case want.Equals != nil && plainText(string(data)) != plainText(*want.Equals):
			return want.Path + " has not the wanted content", nil
		}
		for _, e := range want.Matches {
			if !regexp.MustCompile(e).Match(data) {
				return want.Path + " does not match " + e, nil
			}
		}
		for _, e := range want.Lacks {
			if regexp.MustCompile(e).Match(data) {
				return want.Path + " matches " + e, nil
			}
		}
	}
	if len(c.Run) == 0 {
		return "", nil
	}
	return j.runCheck(ctx, after)
}

// runCheck copies the end folder, lays the files of the check over it and runs the command there.
func (j *job) runCheck(ctx context.Context, end map[string][]byte) (why string, err error) {
	dir, err := os.MkdirTemp("", "task-check-")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, removeAll(dir)) }()
	files := map[string][]byte{}
	for name, data := range end {
		// A link is left out of the copy: linkOut has seen that none leads outside, and no check needs one.
		if !strings.HasSuffix(name, "/") && !junk(name) && !bytes.HasPrefix(data, []byte("link to ")) {
			files[name] = data
		}
	}
	if err := writeFiles(dir, files); err != nil {
		return "", err
	}
	// A folder or a file of the end folder can stand where a file of the check goes.
	if err := writeFiles(dir, j.hidden); err != nil {
		return "the files of the check cannot be laid over the end folder: " + err.Error(), nil
	}
	limited, cancel := context.WithTimeout(ctx, checkLimit)
	defer cancel()
	cmd := exec.CommandContext(limited, j.Check.Run[0], j.Check.Run[1:]...)
	cmd.Dir = dir
	// The check builds without the network and without settings of the machine that change what is built.
	env := j.env
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = append(slices.Clone(env), "GOWORK=off", "GOFLAGS=", "GOPROXY=off", "GOTOOLCHAIN=local", "PYTHONDONTWRITEBYTECODE=1")
	group(cmd)
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	err = cmd.Run()
	endGroup(cmd)
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case limited.Err() != nil:
		return "the check ran too long", nil
	// A process that the check left behind can hold its output: then too the exit of the command decides.
	case errors.As(err, &exit), errors.Is(err, exec.ErrWaitDelay) && !cmd.ProcessState.Success():
		return "the check failed: " + tail(log.String()), nil
	case errors.Is(err, exec.ErrWaitDelay):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("the check of %s cannot run %s: %w", j.ID, j.Check.Run[0], err)
	}
	return "", nil
}

// tail returns the end of a log, short enough for a line of a result.
func tail(log string) string {
	log = strings.TrimSpace(log)
	if len(log) > 600 {
		log = "..." + strings.ToValidUTF8(log[len(log)-600:], "")
	}
	return log
}

// solve writes the end folder that the solution of the job describes into dir, an empty folder.
func (j *job) solve(dir string) error {
	if err := writeFiles(dir, j.start); err != nil {
		return err
	}
	for _, name := range j.SolutionRemove {
		if err := os.Remove(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			return err
		}
	}
	return writeFiles(dir, j.solution)
}

// vet refuses a job whose check passes on the untouched start folder, because such a check measures nothing, and a
// job whose check does not pass on its own solution, because a tool that it needs is missing or too old here, or
// the job is wrong.
func (j *job) vet(ctx context.Context) (err error) {
	dir, err := os.MkdirTemp("", "task-vet-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, removeAll(dir)) }()
	untouched, solved := filepath.Join(dir, "start"), filepath.Join(dir, "solution")
	if err := errors.Join(os.Mkdir(untouched, 0o755), os.Mkdir(solved, 0o755),
		writeFiles(untouched, j.start), j.solve(solved)); err != nil {
		return err
	}
	why, err := j.decide(ctx, untouched, "")
	if err != nil {
		return err
	}
	if why == "" {
		return fmt.Errorf("%s: the check passes on the untouched start folder", j.ID)
	}
	why, err = j.decide(ctx, solved, j.SolutionAnswer)
	if err != nil {
		return err
	}
	if why != "" {
		return fmt.Errorf("%s: the check does not pass on the solution of the job: %s", j.ID, why)
	}
	return nil
}
