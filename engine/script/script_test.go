package script_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine/script"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
)

// asker answers every call with what answer returns for it, and keeps the calls.
type asker struct {
	answer func(port.ToolCall) port.ToolResult
	err    error
	calls  []port.ToolCall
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

func run(t *testing.T, a *asker, code fake.ScriptCode) (port.ToolResult, error) {
	t.Helper()
	runner := fake.NewScripts(map[string]fake.ScriptCode{"x": code})
	req := script.Request{Code: "x", Tools: []string{"look"}}
	rt := core.NewRuntime()
	return script.Run(context.Background(), rt, runner, port.RunContext{}, core.ToolKey{}, req,
		script.FirstNumber, rt.Steady()+script.Wall, a)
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
