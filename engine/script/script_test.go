package script_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine/script"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
)

// asker answers every call with what answer returns for it, and keeps the calls.
type asker struct {
	answer   func(port.ToolCall) port.ToolResult
	err      error
	calls    []port.ToolCall
	diverged int
}

func (a *asker) Ask(_ context.Context, calls []port.ToolCall) ([]port.ToolResult, error) {
	if a.err != nil {
		return nil, a.err
	}
	a.calls = append(a.calls, calls...)
	out := make([]port.ToolResult, len(calls))
	for i, c := range calls {
		out[i] = port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte("ok")}
		if a.answer != nil {
			out[i] = a.answer(c)
		}
	}
	return out, nil
}

func (a *asker) Waiter() (core.Queue, bool) { return core.NewRuntime().NewQueue(2), true }

func (a *asker) Guard(fn func() error) error { return fn() }

func (a *asker) Deadline() time.Duration { return core.NewRuntime().Steady() + script.Wall }

func (a *asker) Diverged() { a.diverged++ }

func run(t *testing.T, a *asker, code fake.ScriptCode) (port.ToolResult, error) {
	t.Helper()
	runner := fake.NewScripts(map[string]fake.ScriptCode{"x": code})
	return runOn(runner, a, nil)
}

// runOn runs the script x of runner, which asked the questions of past before.
func runOn(runner port.ScriptRunner, a *asker, past []script.Past) (port.ToolResult, error) {
	call := script.Call{Request: script.Request{Code: "x", Tools: []string{"look"}}, Past: past, Next: script.FirstNumber}
	return script.Run(context.Background(), core.NewRuntime(), runner, port.RunContext{}, call, a)
}

var look = port.ScriptQuestion{Tool: "look", Arguments: []byte(`{}`)}

// The 201st question of a script is refused and reaches no tool, one at a time and in one step.
func TestCallLimit(t *testing.T) {
	for name, code := range map[string]fake.ScriptCode{
		"one at a time": func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			failed := 0
			for range script.MaxCalls + 1 {
				if ask(look)[0].Failed {
					failed++
				}
			}
			return strings.Repeat("x", failed), ""
		},
		"in one step": func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			questions := make([]port.ScriptQuestion, script.MaxCalls+1)
			for i := range questions {
				questions[i] = look
			}
			failed := 0
			for _, a := range ask(questions...) {
				if a.Failed {
					failed++
				}
			}
			return strings.Repeat("x", failed), ""
		},
	} {
		a := &asker{}
		r, err := run(t, a, code)
		if err != nil || len(a.calls) != script.MaxCalls || string(r.Body) != "x" {
			t.Errorf("%s: %d calls, %q, %v", name, len(a.calls), r.Body, err)
		}
		last := a.calls[len(a.calls)-1]
		if last.Number != script.FirstNumber+script.MaxCalls-1 || last.Origin != port.OriginScript {
			t.Errorf("%s: the last call is %d of origin %d", name, last.Number, last.Origin)
		}
	}
}

// The model sees 16 KiB of what was printed; people keep what left the runner, at most 64 KiB.
func TestPrintedCut(t *testing.T) {
	r, err := run(t, &asker{}, func(func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
		return strings.Repeat("a", script.MaxPrinted+1000), ""
	})
	var details map[string]string
	if err != nil || !r.Truncated || len(r.Body) < script.Shown || len(r.Body) > script.Shown+1024 {
		t.Fatalf("%d bytes, cut %t, %v", len(r.Body), r.Truncated, err)
	}
	if err := json.Unmarshal(r.Details, &details); err != nil || len(details["printed"]) != script.MaxPrinted {
		t.Errorf("%d bytes are kept, %v", len(details["printed"]), err)
	}
}

// The result has no more trust than the answers that the script read, whatever it prints.
func TestTrustOfTheResult(t *testing.T) {
	a := &asker{answer: func(c port.ToolCall) port.ToolResult {
		r := port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte("ok")}
		if c.Number == script.FirstNumber {
			r.Label, r.Private, r.Hosts = port.LabelOutsideContent, true, []string{"b.example", "a.example"}
		}
		return r
	}}
	r, err := run(t, a, func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
		ask(look)
		ask(look)
		return "", ""
	})
	if err != nil || r.Label != port.LabelOutsideContent || !r.Private || strings.Join(r.Hosts, " ") != "a.example b.example" {
		t.Errorf("label %v, private %t, hosts %v, %v", r.Label, r.Private, r.Hosts, err)
	}
}

// An answer that is too large does not reach the script, and an error of the asker ends it with that error.
func TestAnswerLimitAndError(t *testing.T) {
	a := &asker{answer: func(port.ToolCall) port.ToolResult {
		return port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: make([]byte, script.MaxAnswer+1)}
	}}
	r, err := run(t, a, func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
		if got := ask(look)[0]; !got.Failed || len(got.Body) > 1024 {
			return "it got the answer", ""
		}
		return "", ""
	})
	if err != nil || len(r.Body) != 0 {
		t.Errorf("%q, %v", r.Body, err)
	}
	stop := errors.New("stop")
	_, err = run(t, &asker{err: stop}, func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
		ask(look)
		return "", ""
	})
	if !errors.Is(err, stop) {
		t.Errorf("the error is %v", err)
	}
}

// The error that the runner returns is cut small at a character border, and what was printed and it are shown in 16 KiB.
func TestErrorCut(t *testing.T) {
	r, err := run(t, &asker{}, func(func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
		return strings.Repeat("p", script.Shown), strings.Repeat("é", 512<<10) // an error of 1 MiB
	})
	notice := len(texts.Get("engine/script_printed_cut.txt")) + 1
	if err != nil || r.Status != port.ToolError || !r.Truncated || len(r.Body) > script.Shown+notice || !utf8.Valid(r.Body) {
		t.Fatalf("%d bytes, cut %t, %v", len(r.Body), r.Truncated, err)
	}
	if kept := bytes.Count(r.Body, []byte("é")) * len("é"); kept > script.MaxError || kept < script.MaxError-4 {
		t.Errorf("%d bytes of the error are shown", kept)
	}
}

// All answers of one script together are at most 4 MiB: what would pass it does not reach the script.
func TestAllAnswersLimit(t *testing.T) {
	a := &asker{answer: func(port.ToolCall) port.ToolResult {
		return port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: make([]byte, script.MaxAnswer)}
	}}
	r, err := run(t, a, func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
		read := 0
		for range script.MaxAnswers/script.MaxAnswer + 4 {
			if got := ask(look)[0]; !got.Failed {
				read += len(got.Body)
			}
		}
		return strconv.Itoa(read), ""
	})
	if err != nil || string(r.Body) != strconv.Itoa(script.MaxAnswers) {
		t.Errorf("the script read %q bytes, %v", r.Body, err)
	}
}

// draining is a runner that takes a script's place back in front of each of the first times answers.
type draining struct {
	*fake.Scripts
	times int
}

func (d *draining) Start(ctx context.Context, rc port.RunContext, job port.ScriptJob) (port.ScriptRun, error) {
	run, err := d.Scripts.Start(ctx, rc, job)
	if err != nil {
		return nil, err
	}
	return &drained{ScriptRun: run, from: d}, nil
}

type drained struct {
	port.ScriptRun
	from *draining
}

func (d *drained) Answer(ctx context.Context, answers []port.ScriptAnswer) error {
	if d.from.times > 0 {
		d.from.times--
		return port.ErrScriptGaveBack
	}
	return d.ScriptRun.Answer(ctx, answers)
}

// A script whose place the runner takes back is run again, and no question of it is asked twice.
func TestRunnerGivesBack(t *testing.T) {
	code := func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
		return string(ask(look)[0].Body) + string(ask(look)[0].Body) + string(ask(look)[0].Body), ""
	}
	runner := &draining{Scripts: fake.NewScripts(map[string]fake.ScriptCode{"x": code}), times: 4}
	a := &asker{}
	r, err := runOn(runner, a, nil)
	if err != nil || string(r.Body) != "okokok" || len(a.calls) != 3 || len(runner.Jobs()) != 5 {
		t.Errorf("%q, %d calls, %d instances, %v", r.Body, len(a.calls), len(runner.Jobs()), err)
	}
}

// A runner that takes the place back again and again, and the script gets no further, ends the script.
func TestRunnerGivesBackForever(t *testing.T) {
	code := func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
		ask(look)
		return "done", ""
	}
	runner := &draining{Scripts: fake.NewScripts(map[string]fake.ScriptCode{"x": code}), times: 1000}
	a := &asker{}
	r, err := runOn(runner, a, nil)
	if err != nil || r.Status != port.ToolError || len(a.calls) != 1 || len(runner.Jobs()) > script.MaxRestarts+1 {
		t.Errorf("%q, %d calls, %d instances, %v", r.Body, len(a.calls), len(runner.Jobs()), err)
	}
}

// pastLooks returns n questions that were asked and answered before.
func pastLooks(n int) []script.Past {
	past := make([]script.Past, n)
	for i := range past {
		past[i] = script.Past{
			Number: uint16(script.FirstNumber + i), Tool: look.Tool, Arguments: look.Arguments,
			Result: &port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte("then")},
		}
	}
	return past
}

// The questions of a script are counted over its replays: after 199 that were asked before, one more reaches a tool.
func TestCallLimitOverReplays(t *testing.T) {
	a := &asker{}
	r, err := runOn(fake.NewScripts(map[string]fake.ScriptCode{"x": func(
		ask func(...port.ScriptQuestion) []port.ScriptAnswer,
	) (string, string) {
		failed := 0
		for range script.MaxCalls + 1 {
			if ask(look)[0].Failed {
				failed++
			}
		}
		return strconv.Itoa(failed), ""
	}}), a, pastLooks(script.MaxCalls-1))
	if err != nil || string(r.Body) != "1" || len(a.calls) != 1 {
		t.Errorf("%q, %d calls, %v", r.Body, len(a.calls), err)
	}
}

// A replay that asks something else, or that ends before it asked everything again, ends with an error result, and nothing
// reaches a tool. The result names the place of the first call that differs and the tool that was asked there before.
func TestDiverged(t *testing.T) {
	other := port.ScriptQuestion{Tool: "look", Arguments: []byte(`{"id":"other"}`)}
	long := strings.Repeat("n", 400)
	for name, c := range map[string]struct {
		code     fake.ScriptCode
		tool     string // of the third past call
		at, said string // the place and the tool that the result names
	}{
		"other arguments": {func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			ask(look)
			ask(other)
			return "", ""
		}, "look", "2", "look"},
		"the first of two that differ": {func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			ask(look)
			ask(other, other)
			return "", ""
		}, "look", "2", "look"},
		"other question beside one asked before": {func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			ask(look)
			ask(look, look)
			return "", ""
		}, "set", "3", "set"},
		"fewer questions": {func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			ask(look)
			ask(look)
			return "early", ""
		}, "set", "3", "set"},
		"a long name is cut": {func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			ask(look)
			ask(look, look)
			return "", ""
		}, long, "3", long[:64]},
	} {
		a := &asker{}
		past := pastLooks(3)
		past[2].Tool = c.tool
		r, err := runOn(fake.NewScripts(map[string]fake.ScriptCode{"x": c.code}), a, past)
		want := strings.NewReplacer("{{number}}", c.at, "{{tool}}", c.said).
			Replace(texts.Get("engine/script_changed_course.txt"))
		if err != nil || r.Status != port.ToolError || len(a.calls) != 0 || a.diverged != 1 ||
			string(r.Body) != want || len(r.Body) > 300 {
			t.Errorf("%s: %q, %d calls, %d diverged, %v", name, r.Body, len(a.calls), a.diverged, err)
		}
	}
}

// A replay gives the script the start values that the job had, and the answers in their order.
func TestReplayAnswers(t *testing.T) {
	past := pastLooks(2)
	past[1].Result = &port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte("later")}
	runner := fake.NewScripts(map[string]fake.ScriptCode{"x": func(
		ask func(...port.ScriptQuestion) []port.ScriptAnswer,
	) (string, string) {
		return string(ask(look)[0].Body) + " " + string(ask(look)[0].Body) + " " + string(ask(look)[0].Body), ""
	}})
	start := script.NewStart(time.Unix(1000, 0), core.ToolKey{})
	a := &asker{}
	r, err := script.Run(context.Background(), core.NewRuntime(), runner, port.RunContext{}, script.Call{
		Request: script.Request{Code: "x"}, Start: start, Past: past, Next: script.FirstNumber + 2,
	}, a)
	job := runner.Jobs()[0]
	if err != nil || string(r.Body) != "then later ok" || len(a.calls) != 1 || a.calls[0].Number != script.FirstNumber+2 {
		t.Errorf("%q, calls %v, %v", r.Body, a.calls, err)
	}
	if job.NowMS != 1_000_000 || job.Seed != start.Seed || job.Locale != "en" || job.TimeZone != "UTC" {
		t.Errorf("the job started with %+v", job)
	}
}
