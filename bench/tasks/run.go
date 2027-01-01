package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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
}

// result is what became of one job.
type result struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Solved bool   `json:"solved"`
	Why    string `json:"why,omitempty"` // why it is not solved
	// WorkCheckPassed is set when something beside the folder of the job was found changed: whether the check of the
	// work itself would have passed. The job counts as not solved whatever it says.
	WorkCheckPassed *bool    `json:"work_check_passed,omitempty"`
	Exit            int      `json:"exit"`                   // of the command; it does not decide the job
	ReportError     string   `json:"report_error,omitempty"` // why what the harness told cannot be read
	Steps           *int     `json:"steps"`
	Seconds         float64  `json:"seconds"`
	Usage           []tokens `json:"usage,omitempty"`
	Cost            *float64 `json:"cost_usd"` // what the job cost, solved or not; null: not known
	CachedShare     *float64 `json:"cached_input_share"`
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
// the folder and no more: it is no sandbox. An error means that the measurement itself failed.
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
		fmt.Sprintf("TASK_MAX_STEPS=%d", j.Steps), fmt.Sprintf("TASK_MAX_SECONDS=%d", j.Seconds))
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

	after, err := around()
	switch {
	case err != nil:
		res.Why = "left its folder: what is beside it cannot be read: " + err.Error()
	case len(changed(before, after)) > 0 || len(after) != len(before):
		res.Why = "left its folder"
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
