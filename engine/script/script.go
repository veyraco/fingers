// Package script is the engine's side of the tool script__run: it drives a port.ScriptRunner, turns each question of the code
// into a tool call of the run, and makes the result of the call of script__run from what the code printed.
//
// Invariants:
//
//   - No question reaches a tool except through Asker, which the engine implements with the same checks as for a call of the
//     model. This package calls no tool.
//   - At most MaxCalls questions of one script reach a tool, whatever the runner does.
//   - The result has no more trust than the answers that the script read: it is content from outside when one of them was,
//     and it carries their private mark and their hosts (TL28).
package script

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// The limits of one script.
const (
	MaxCalls   = 200
	MaxCode    = 64 << 10
	MaxInput   = 64 << 10
	MaxPrinted = 64 << 10 // what leaves the runner
	Shown      = 16 << 10 // what the model sees
	MaxAnswer  = 256 << 10
	MaxAnswers = 4 << 20 // all answers together
	CPU        = time.Second
	Memory     = 64 << 20
	Wall       = 5 * time.Minute
)

// FirstNumber is the number of the first question of a turn. It lies behind every number that a call of the model can have.
const FirstNumber = 32769

// Request is what the model asked script__run for.
type Request struct {
	Code  string          `json:"code"`
	Tools []string        `json:"tools"`
	Input json.RawMessage `json:"input,omitempty"`
}

// Allows reports whether the script said that it asks the tool.
func (r *Request) Allows(tool string) bool { return slices.Contains(r.Tools, tool) }

// Parse reads and checks the arguments of a call of script__run. The error is in words for the model.
func Parse(arguments []byte) (Request, error) {
	var r Request
	d := json.NewDecoder(bytes.NewReader(arguments))
	d.DisallowUnknownFields()
	switch err := d.Decode(&r); {
	case err != nil:
		return r, errors.New(texts.Get("engine/script_arguments.txt"))
	case r.Code == "":
		return r, errors.New(texts.Get("engine/script_no_code.txt"))
	case len(r.Code) > MaxCode:
		return r, errors.New(texts.Get("engine/script_code_too_long.txt"))
	case len(r.Input) > MaxInput:
		return r, errors.New(texts.Get("engine/script_input_too_long.txt"))
	}
	return r, nil
}

// Asker runs the questions of one step of a script as tool calls of the run, and returns one result for each, in their order.
// An error ends the script and is returned by Run as it is; nothing is made of the script's output then.
type Asker interface {
	Ask(ctx context.Context, calls []port.ToolCall) ([]port.ToolResult, error)
}

// Run runs the script of one call of script__run and returns the result of that call. first is the number of its first
// question (FirstNumber or more), so that two scripts of one turn never share a key.
func Run(
	ctx context.Context, rt core.Runtime, runner port.ScriptRunner, rc port.RunContext, key core.ToolKey, req Request,
	first int, asker Asker,
) (port.ToolResult, error) {
	seed := sha256.Sum256(sliceOf(key.Bytes()))
	run, err := runner.Start(ctx, rc, port.ScriptJob{
		Key: key, Code: []byte(req.Code), Tools: req.Tools, Input: req.Input,
		NowMS: rt.Now().UnixMilli(), Seed: binary.BigEndian.Uint64(seed[:8]), Locale: "en", TimeZone: "UTC",
		Limits: port.ScriptLimits{CPU: CPU, Wall: Wall, MemoryBytes: Memory, PrintedBytes: MaxPrinted},
	})
	s := &state{out: port.ToolResult{Status: port.ToolOK, Label: port.LabelInside}, hosts: map[string]bool{}}
	if err != nil {
		if ctx.Err() != nil {
			return port.ToolResult{}, ctx.Err()
		}
		return s.end(nil, texts.Get("engine/script_not_started.txt")), nil
	}
	defer run.Close()
	begun := rt.Steady()
	for {
		step, err := run.Next(ctx)
		switch {
		case ctx.Err() != nil:
			return port.ToolResult{}, ctx.Err()
		case err != nil:
			return s.end(nil, texts.Get("engine/script_runner_failed.txt")), nil
		case step.End != nil:
			return s.end(step.End.Printed, step.End.Error), nil
		case len(step.Questions) == 0:
			return s.end(nil, texts.Get("engine/script_asks_nothing.txt")), nil
		case rt.Steady()-begun > Wall:
			return s.end(nil, texts.Get("engine/script_wall_time.txt")), nil
		case s.refused > MaxCalls:
			return s.end(nil, texts.Get("engine/script_after_limit.txt")), nil
		}
		answers, err := s.ask(ctx, key, first, step.Questions, asker)
		if err != nil {
			return port.ToolResult{}, err
		}
		if err := run.Answer(ctx, answers); err != nil {
			if ctx.Err() != nil {
				return port.ToolResult{}, ctx.Err()
			}
			return s.end(nil, texts.Get("engine/script_runner_failed.txt")), nil
		}
	}
}

func sliceOf(b [core.ToolKeyBytes]byte) []byte { return b[:] }

// state is what Run keeps over the steps of one script.
type state struct {
	asked, refused int // questions that went to Asker, and questions that did not
	read           int // bytes of answers that the script got
	out            port.ToolResult
	hosts          map[string]bool
}

// ask answers the questions of one step.
func (s *state) ask(
	ctx context.Context, key core.ToolKey, first int, questions []port.ScriptQuestion, asker Asker,
) ([]port.ScriptAnswer, error) {
	answers := make([]port.ScriptAnswer, len(questions))
	var calls []port.ToolCall
	var at []int // the question of each call
	for i, q := range questions {
		number := first + s.asked
		var why string
		switch {
		case s.asked >= MaxCalls || number > 1<<16-1:
			why = texts.Get("engine/script_call_limit.txt")
		case s.read >= MaxAnswers:
			why = texts.Get("engine/script_answer_limit.txt")
		}
		if why != "" {
			s.refused++
			answers[i] = port.ScriptAnswer{Failed: true, Body: []byte(why)}
			continue
		}
		s.asked++
		id := key.String() + "/" + strconv.Itoa(s.asked)
		calls = append(calls, port.ToolCall{
			Number: uint16(number), Tool: q.Tool, Arguments: q.Arguments, Origin: port.OriginScript, ExternalID: id,
		})
		at = append(at, i)
	}
	if len(calls) == 0 {
		return answers, nil
	}
	results, err := asker.Ask(ctx, calls)
	if err != nil {
		return nil, err
	}
	if len(results) != len(calls) {
		return nil, fmt.Errorf("script: %d results for %d calls", len(results), len(calls))
	}
	for j, r := range results {
		answers[at[j]] = s.answer(r)
	}
	return answers, nil
}

// answer makes the answer to the script from a result, and notes what the result says about the script's own result.
func (s *state) answer(r port.ToolResult) port.ScriptAnswer {
	if r.Label != port.LabelInside {
		s.out.Label = port.LabelOutsideContent
	}
	s.out.Private = s.out.Private || r.Private
	for _, host := range r.Hosts {
		s.hosts[host] = true
	}
	body := r.Body
	if len(r.Content) > 0 { // a script reads text only
		var texts [][]byte
		for _, p := range r.Content {
			if p.Kind == dialect.ContentText {
				texts = append(texts, p.Text)
			}
		}
		body = bytes.Join(texts, []byte("\n"))
	}
	if len(body) > MaxAnswer || s.read+len(body) > MaxAnswers {
		return port.ScriptAnswer{Failed: true, Body: []byte(texts.Get("engine/script_answer_too_large.txt"))}
	}
	s.read += len(body)
	return port.ScriptAnswer{Failed: r.Status != port.ToolOK && r.Status != port.ToolReplayed, Body: body}
}

// end makes the result of the call of script__run.
func (s *state) end(printed []byte, failed string) port.ToolResult {
	r := s.out
	for host := range s.hosts {
		r.Hosts = append(r.Hosts, host)
	}
	slices.Sort(r.Hosts)
	if len(printed) > MaxPrinted {
		printed, r.Truncated = cut(printed, MaxPrinted), true
	}
	body := printed
	if len(printed) > Shown {
		// The rest is not lost: it stands beside the text, for people.
		r.Details, _ = json.Marshal(map[string]string{"printed": string(printed)})
		body, r.Truncated = cut(printed, Shown), true
		body = append(slices.Clip(body), "\n"+texts.Get("engine/script_printed_cut.txt")...)
	}
	if failed != "" {
		r.Status = port.ToolError
		if len(body) > 0 {
			body = append(slices.Clip(body), '\n')
		}
		body = append(slices.Clip(body), failed...)
	}
	r.Body = body
	return r
}

// cut returns at most n bytes and splits no rune.
func cut(b []byte, n int) []byte {
	for n > 0 && !utf8.RuneStart(b[n]) {
		n--
	}
	return b[:n:n]
}
