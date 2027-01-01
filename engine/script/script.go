// Package script is the engine's side of the tool script__run: it drives a port.ScriptRunner, turns each question of the code
// into a tool call of the run, and makes the result of the call of script__run from what the code printed.
//
// Invariants:
//
//   - No question reaches a tool except through Asker, which the engine implements with the same checks as for a call of the
//     model. This package calls no tool.
//   - At most MaxCalls questions of one script reach a tool, whatever the runner does.
//   - A script that is run again is told the answers that it got before (replay.go).
//   - The result has no more trust than the answers that the script read: it is content from outside when one of them was,
//     and it carries their private mark and their hosts (TL28).
package script

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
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
	Shown      = 16 << 10 // what the model sees, of the printed text and the error together
	MaxError   = 2 << 10  // of the error that the runner returns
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
	// Waiter returns the queue on which the runner is awaited. A nil value on it means that the run gives the wait up, as it
	// does for a tool. ok is false when nobody waits any more.
	Waiter() (answers core.Queue, ok bool)
	// Guard calls fn and returns a panic of it as an error. It is asked in a task of its own.
	Guard(fn func() error) error
	// Deadline is the steady time at which the wall time of the script is over. It moves back by the time that a question
	// waited for the yes of a person.
	Deadline() time.Duration
	// Diverged notes that a replay of the script asked other questions than the script asked before. That is a hole in the
	// determinism of the runner or of the engine, never a fault of who wrote the script.
	Diverged()
}

// Call says which script Run runs, and what it did before.
type Call struct {
	Key     core.ToolKey // of the call of script__run
	Request Request
	Start   Start  // the values that the script started with
	Past    []Past // the questions that it asked before, in their order; nil for a script that starts now
	// Next is the number of the first question that was not asked before (FirstNumber or more), so that two scripts of one
	// turn never share a key.
	Next int
}

// Run runs the script of one call of script__run and returns the result of that call. No method of the runner is awaited
// past asker.Deadline.
//
// The instance of a script gives its place back when the answers of a step take longer than GiveBack, and when the runner
// asks for that (port.ErrScriptGaveBack). The script is then run again from its first line and told the same answers.
func Run(
	ctx context.Context, rt core.Runtime, runner port.ScriptRunner, rc port.RunContext, call Call, asker Asker,
) (port.ToolResult, error) {
	req := call.Request
	job := port.ScriptJob{
		Key: call.Key, Code: []byte(req.Code), Tools: req.Tools, Input: req.Input,
		NowMS: call.Start.NowMS, Seed: call.Start.Seed, Locale: call.Start.Locale, TimeZone: call.Start.TimeZone,
		Limits: port.ScriptLimits{CPU: CPU, Wall: Wall, MemoryBytes: Memory, PrintedBytes: MaxPrinted},
	}
	s := &state{out: port.ToolResult{Status: port.ToolOK, Label: port.LabelInside}, hosts: map[string]bool{}, next: call.Next}
	for _, p := range call.Past {
		s.log = append(s.log, &entry{Past: p})
	}
	answers, ok := asker.Waiter()
	if !ok {
		return port.ToolResult{}, context.Canceled
	}
	w := &waiting{rt: rt, asker: asker, answers: answers}
	for got, restarts := 0, 0; ; {
		result, err := s.attempt(ctx, w, runner, rc, job, asker)
		if !errors.Is(err, port.ErrScriptGaveBack) {
			return result, err
		}
		if restarts++; len(s.log) > got {
			got, restarts = len(s.log), 0
		}
		if restarts >= MaxRestarts {
			return s.end(nil, texts.Get("engine/script_runner_failed.txt")), nil
		}
	}
}

// attempt runs one instance of the script. port.ErrScriptGaveBack means that the instance is gone and the script has to be
// run again.
func (s *state) attempt(
	ctx context.Context, w *waiting, runner port.ScriptRunner, rc port.RunContext, job port.ScriptJob, asker Asker,
) (port.ToolResult, error) {
	// failed ends the script after a method of the runner that did not do its work.
	failed := func(err error, text string) (port.ToolResult, error) {
		switch {
		case ctx.Err() != nil:
			return port.ToolResult{}, ctx.Err()
		case errors.Is(err, errGivenUp):
			return port.ToolResult{}, context.Canceled
		case errors.Is(err, errWallTime):
			return s.end(nil, texts.Get("engine/script_wall_time.txt")), nil
		case errors.Is(err, port.ErrScriptGaveBack):
			return port.ToolResult{}, port.ErrScriptGaveBack
		}
		return s.end(nil, texts.Get(text)), nil
	}

	var run port.ScriptRun
	busy, err := w.await(ctx, func(ctx context.Context) (err error) {
		run, err = runner.Start(ctx, rc, job)
		return err
	}, func() {
		if run != nil {
			run.Close()
		}
	})
	if err != nil {
		// While busy the task closes what it starts, and run is not ours to read. A Start that returned just too late is
		// closed here.
		if !busy && run != nil {
			run.Close()
		}
		return failed(err, "engine/script_not_started.txt")
	}
	// A method that nobody waits for any more may still run: its task closes the script after it (port.ScriptRun).
	gone := false // the instance gave its place back
	defer func() {
		if !busy && !gone {
			run.Close()
		}
	}()
	for at := 0; ; { // at is the place of the next question
		var step port.ScriptStep
		var next port.ScriptStep // the task's own, which only a task that was awaited hands over
		busy, err = w.await(ctx, func(ctx context.Context) (err error) {
			next, err = run.Next(ctx)
			return err
		}, run.Close)
		if !busy {
			step = next
		}
		switch {
		case ctx.Err() != nil || err != nil:
			return failed(err, "engine/script_runner_failed.txt")
		case step.End != nil:
			if step.End.Error == "" && at < len(s.log) {
				return s.diverged(asker, at), nil
			}
			return s.end(step.End.Printed, step.End.Error), nil
		case len(step.Questions) == 0:
			return s.end(nil, texts.Get("engine/script_asks_nothing.txt")), nil
		case s.refused > MaxCalls:
			return s.end(nil, texts.Get("engine/script_after_limit.txt")), nil
		}
		for i, q := range step.Questions { // before anything of the step reaches a tool
			if at+i < len(s.log) && !s.log[at+i].same(q) {
				return s.diverged(asker, at+i), nil
			}
		}
		var answers []port.ScriptAnswer
		answers, gone, err = s.ask(ctx, w.rt, job.Key, at, step.Questions, run, asker)
		if err != nil {
			return port.ToolResult{}, err
		}
		if gone {
			return port.ToolResult{}, port.ErrScriptGaveBack
		}
		at += len(step.Questions)
		busy, err = w.await(ctx, func(ctx context.Context) error { return run.Answer(ctx, answers) }, run.Close)
		if err != nil || ctx.Err() != nil {
			return failed(err, "engine/script_runner_failed.txt")
		}
	}
}

// diverged ends a replay that asks other questions than the script asked before. The result names the first call that
// differs: its place, counted from 1, and the tool that the script asked there before.
func (s *state) diverged(asker Asker, at int) port.ToolResult {
	asker.Diverged()
	tool := s.log[at].Tool
	if len(tool) > maxNamedTool {
		cut := maxNamedTool
		for cut > 0 && !utf8.RuneStart(tool[cut]) {
			cut--
		}
		tool = tool[:cut]
	}
	text := strings.NewReplacer("{{number}}", strconv.Itoa(at+1), "{{tool}}", tool).
		Replace(texts.Get("engine/script_changed_course.txt"))
	return s.end(nil, text)
}

// maxNamedTool is how much of a tool's name the text of a script that left its course holds, in bytes.
const maxNamedTool = 64

// keepPlace calls fn and throws the instance away when fn takes longer than GiveBack. No method of the instance
// runs while fn does. gone says that the instance is thrown away.
func keepPlace(rt core.Runtime, run port.ScriptRun, guard func(func() error) error, fn func()) (gone bool) {
	var decided atomic.Bool
	done := rt.NewQueue(1)
	rt.Go("engine/script/place", func() {
		if _, ok := done.Take(GiveBack); !ok && !decided.Swap(true) {
			_ = guard(func() error { run.Close(); return nil })
		}
	})
	defer func() {
		gone = decided.Swap(true)
		done.Put(nil)
	}()
	fn()
	return
}

var (
	errWallTime = errors.New("script: the wall time is over")
	errGivenUp  = errors.New("script: the run gives the wait up")
)

// waiting runs the methods of the runner, each in a task of its own, so that a runner that hangs or panics does not hold or
// end the run.
type waiting struct {
	rt      core.Runtime
	asker   Asker
	answers core.Queue
}

// answered is what the task of a method puts on the queue.
type answered struct{ err error }

// await calls fn and waits for it until the deadline at the longest. busy means that fn may still run: then nothing that fn
// writes may be read, and its task calls drop when fn has returned.
func (w *waiting) await(ctx context.Context, fn func(context.Context) error, drop func()) (busy bool, err error) {
	left := w.asker.Deadline() - w.rt.Steady()
	if left <= 0 {
		return false, errWallTime
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var passed atomic.Bool // set by whoever is done with the method first: its task, or the one who waits no longer
	w.rt.Go("engine/script", func() {
		err := w.asker.Guard(func() error { return fn(ctx) })
		if passed.Swap(true) {
			_ = w.asker.Guard(func() error { drop(); return nil })
			return
		}
		w.answers.Put(answered{err})
	})
	v, inTime := w.answers.Take(left)
	if a, ok := v.(answered); ok {
		return false, a.err
	}
	why := errWallTime
	if inTime {
		why = errGivenUp
	}
	return !passed.Swap(true), why
}

func sliceOf(b [core.ToolKeyBytes]byte) []byte { return b[:] }

// state is what Run keeps over the steps of one script, and over its instances.
type state struct {
	log     []*entry // every question of the script, in the order in which it was asked
	next    int      // the number of the next question that was not asked before
	refused int      // questions that reached no tool
	read    int      // bytes of answers that the script got
	out     port.ToolResult
	hosts   map[string]bool
}

// ask answers the questions of one step, which begin at the place at. The questions that have an answer from before get it;
// the others reach their tools. gone says that the instance gave its place back meanwhile.
func (s *state) ask(
	ctx context.Context, rt core.Runtime, key core.ToolKey, at int, questions []port.ScriptQuestion, run port.ScriptRun,
	asker Asker,
) (answers []port.ScriptAnswer, gone bool, err error) {
	var calls []port.ToolCall
	var asked []*entry // the entry of each call
	for i, q := range questions {
		if at+i < len(s.log) {
			e := s.log[at+i]
			switch {
			case e.answer != nil:
			case e.Result != nil:
				a := s.answer(*e.Result)
				e.answer = &a
			default: // asked before, and nothing came of it: it is asked again, under its number
				calls = append(calls, s.call(e.Number, e.ExternalID, q))
				asked = append(asked, e)
			}
			continue
		}
		e := &entry{}
		e.Tool, e.Arguments, e.ArgumentsError = Kept(q.Tool, q.Arguments)
		s.log = append(s.log, e)
		var why string
		switch {
		case at+i >= MaxCalls || s.next > 1<<16-1:
			why = texts.Get("engine/script_call_limit.txt")
		case s.read >= MaxAnswers:
			why = texts.Get("engine/script_answer_limit.txt")
		}
		if why != "" {
			s.refused++
			e.answer = &port.ScriptAnswer{Failed: true, Body: []byte(why)}
			continue
		}
		e.Number, e.ExternalID = uint16(s.next), key.String()+"/"+strconv.Itoa(at+i+1)
		s.next++
		calls = append(calls, s.call(e.Number, e.ExternalID, q))
		asked = append(asked, e)
	}
	if len(calls) > 0 {
		var results []port.ToolResult
		gone = keepPlace(rt, run, asker.Guard, func() { results, err = asker.Ask(ctx, calls) })
		if err != nil {
			return nil, gone, err
		}
		if len(results) != len(calls) {
			return nil, gone, fmt.Errorf("script: %d results for %d calls", len(results), len(calls))
		}
		for j, r := range results {
			a := s.answer(r)
			asked[j].answer = &a
		}
	}
	answers = make([]port.ScriptAnswer, len(questions))
	for i := range questions {
		answers[i] = *s.log[at+i].answer
	}
	return answers, gone, nil
}

// call is the tool call of the run that a question becomes.
func (s *state) call(number uint16, externalID string, q port.ScriptQuestion) port.ToolCall {
	return port.ToolCall{
		Number: number, Tool: q.Tool, Arguments: q.Arguments, Origin: port.OriginScript, ExternalID: externalID,
	}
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
	// The runner wrote the error, and it can hold anything that the script read: nothing is believed about its size.
	if len(failed) > MaxError {
		failed, r.Truncated = string(cut([]byte(failed), MaxError)), true
	}
	room := Shown
	if failed != "" {
		room -= len(failed) + 1
	}
	body := printed
	if len(printed) > room {
		// The rest is not lost: it stands beside the text, for people.
		r.Details, _ = json.Marshal(map[string]string{"printed": string(printed)})
		body, r.Truncated = cut(printed, room), true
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
