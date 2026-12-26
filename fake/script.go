package fake

import (
	"context"
	"errors"
	"sync"

	"github.com/veyraco/fingers/port"
)

// ScriptTool is the name of the tool that runs a script of the agent. A manifest of a test names it in its tools when the
// run may use it; the gateway plans it with port.ToolPlan.Script.
const ScriptTool = "script__run"

// ScriptCode is what stands for the code of one script in the simulator: a Go function that asks its questions through ask
// and returns what it printed and, when it failed, why. It takes nothing from outside its arguments, so a run of it can be
// repeated.
type ScriptCode func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (printed, failed string)

// Scripts is the simulator of port.ScriptRunner: the code of a job is the name of a ScriptCode.
type Scripts struct {
	mu   sync.Mutex
	code map[string]ScriptCode
	jobs []port.ScriptJob
}

// NewScripts returns a runner that knows the scripts of code.
func NewScripts(code map[string]ScriptCode) *Scripts { return &Scripts{code: code} }

// Jobs returns the scripts that were started, in order.
func (s *Scripts) Jobs() []port.ScriptJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]port.ScriptJob(nil), s.jobs...)
}

// Start implements port.ScriptRunner.
func (s *Scripts) Start(_ context.Context, _ port.RunContext, job port.ScriptJob) (port.ScriptRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	code := s.code[string(job.Code)]
	if code == nil {
		return nil, errors.New("fake: no such script")
	}
	s.jobs = append(s.jobs, job)
	return &scriptRun{code: code}, nil
}

// scriptRun runs a ScriptCode step by step without a task of its own: every step runs the function from the start, gives it
// the answers it had already, and stops it at the first question that has none.
type scriptRun struct {
	code    ScriptCode
	answers [][]port.ScriptAnswer
}

// waiting stops the function at a question without an answer.
type waiting struct{ questions []port.ScriptQuestion }

// Next implements port.ScriptRun.
func (r *scriptRun) Next(context.Context) (step port.ScriptStep, err error) {
	defer func() {
		switch v := recover().(type) {
		case nil:
		case waiting:
			step = port.ScriptStep{Questions: v.questions}
		default:
			panic(v)
		}
	}()
	at := 0
	printed, failed := r.code(func(questions ...port.ScriptQuestion) []port.ScriptAnswer {
		if at == len(r.answers) {
			panic(waiting{questions})
		}
		at++
		return r.answers[at-1]
	})
	return port.ScriptStep{End: &port.ScriptEnd{Printed: []byte(printed), Error: failed}}, nil
}

// Answer implements port.ScriptRun.
func (r *scriptRun) Answer(_ context.Context, answers []port.ScriptAnswer) error {
	r.answers = append(r.answers, answers)
	return nil
}

// Close implements port.ScriptRun.
func (r *scriptRun) Close() {}
