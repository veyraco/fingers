package port

import (
	"context"
	"errors"
	"time"

	"github.com/veyraco/fingers/core"
)

// ScriptRunner runs the code that a model wrote for the tool script__run. The code has no file, no network and no clock: all
// it can do is ask tool calls, and print. The runner asks no tool itself. It hands every question to the engine, which makes
// it an ordinary tool call of the run, and gets the answer back (TL28; engine/script, docs/architecture/script.md).
//
// A runner keeps the limits of ScriptLimits that concern the code (CPU, memory, printed text). The engine keeps the limits on
// questions and answers itself and trusts nobody's count.
type ScriptRunner interface {
	// Start begins the script of the call job.Key for the run of rc.
	Start(ctx context.Context, rc RunContext, job ScriptJob) (ScriptRun, error)
}

// ErrScriptGaveBack is what Next and Answer of a ScriptRun return, and Start, when the runner took the script's place back:
// it drains, or the script waited for answers for too long. The engine closes the instance and runs the script again with the
// same job; it asks the same questions and gets the same answers. It is no failure of the script.
var ErrScriptGaveBack = errors.New("port: the runner took the script's place back")

// ScriptRun is one script on its way (TL28). One method runs at a time, each in a task of its own, and Close is asked after
// the last one returned. The context of a method ends when the engine no longer waits for it, at the latest with the wall
// time of the script.
type ScriptRun interface {
	// Next runs the code until it ends, or until it can go on only with answers: then it returns all questions that it made
	// up to that point, in the order in which it made them.
	Next(ctx context.Context) (ScriptStep, error)
	// Answer gives the answers to the questions of the last step, one for each, in their order.
	Answer(ctx context.Context, answers []ScriptAnswer) error
	// Close throws the instance away. It is safe after the end.
	Close()
}

// ScriptJob is what a runner needs to run a script, and to run it again in the same way (TL28). The same job makes the code
// ask the same questions in the same order when it gets the same answers.
type ScriptJob struct {
	Key   core.ToolKey // of the call of script__run
	Code  []byte
	Tools []string // the tools that the script says it asks
	Input []byte   // JSON, or empty
	// The start values: the clock of the script stands still at NowMS, and its random numbers come from Seed.
	NowMS            int64
	Seed             uint64
	Locale, TimeZone string
	Limits           ScriptLimits
}

// ScriptLimits are the limits that the runner enforces (TL28).
type ScriptLimits struct {
	CPU, Wall    time.Duration
	MemoryBytes  int
	PrintedBytes int
}

// ScriptStep is what Next returns: either End is set, or there are Questions (TL28).
type ScriptStep struct {
	Questions []ScriptQuestion
	End       *ScriptEnd
}

// ScriptQuestion is one tool call that the code asks for (TL28).
type ScriptQuestion struct {
	Tool      string
	Arguments []byte // JSON
}

// ScriptAnswer is the answer to one question (TL28). Failed means that the call did not run or ended in an error; Body then
// says why.
type ScriptAnswer struct {
	Failed bool
	Body   []byte
}

// ScriptEnd is how a script ended (TL28). Printed is everything it printed, with a returned value last. Error is empty when
// it ran to its end, and otherwise says in words for the model why it did not.
type ScriptEnd struct {
	Printed []byte
	Error   string
}
