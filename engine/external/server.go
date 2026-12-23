package external

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// askLook is how often the caller of a request looks whether its context has ended.
const askLook = time.Second

var (
	errNotServed = errors.New("external: the run has no methods for an external loop")
	errRequest   = errors.New("external: a call needs its origin, an id and a tool, and a batch its number")
	errGap       = errors.New("external: a batch before this one is missing")
	errOutcome   = errors.New("external: an unknown outcome of an external loop")

	errDone = errors.New("external: every result of the last calls ends the run") // not a failure

	errDropped   = errors.New("external: a batch of the mirrored session was lost")
	errUncovered = errors.New("external: the loop is gone, and the mirrored session does not know every change it made")
	errNoGain    = errors.New("external: the loop ended twice without a new batch of its session")
	errFailed    = errors.New("external: the worker says that the loop failed")
)

// Config holds the times of the package. One that is zero takes the default named beside it.
type Config struct {
	StartFor time.Duration // 1 min: how long a start of the loop is tried again
	CallFor  time.Duration // 10 s: the longest that the worker may take to answer one Start or Stop
	EndFor   time.Duration // 10 s: how long a loop that was told to stop may take for its last batch and its end
	Quiet    time.Duration // 5 min: after so long without a request the engine asks for the loop by starting it again
	Silent   time.Duration // 15 min: after so long a loop that cannot be started again counts as gone
}

func (c Config) withDefaults() Config {
	for _, f := range [...]struct {
		field *time.Duration
		value time.Duration
	}{
		{&c.StartFor, time.Minute}, {&c.CallFor, 10 * time.Second}, {&c.EndFor, 10 * time.Second},
		{&c.Quiet, 5 * time.Minute}, {&c.Silent, 15 * time.Minute},
	} {
		if *f.field <= 0 {
			*f.field = f.value
		}
	}
	return c
}

// Server runs the jobs of one engine copy whose loop runs outside (FG8). It is safe for any number of tasks.
type Server struct {
	rt     core.Runtime
	worker port.ExternalLoop
	runs   func(error) bool
	c      Config

	mu    sync.Mutex // never held while something waits
	loops map[journal.Ref]*loop
}

var _ engine.ExternalLoopServer = (*Server)(nil)

// New returns the server for the loops of a worker. runs says of an error of worker.Start whether it means that the loop
// of the run is running already: after a takeover that is the normal answer.
func New(rt core.Runtime, worker port.ExternalLoop, runs func(error) bool, c Config) *Server {
	return &Server{rt: rt, worker: worker, runs: runs, c: c.withDefaults(), loops: map[journal.Ref]*loop{}}
}

// Run implements engine.ExternalLoopServer. An error is the reason why the run parks or closes; the engine does that.
func (s *Server) Run(ctx context.Context, r engine.Run) (engine.Verdict, error) {
	run, ok := r.(engine.ExternalRun)
	if !ok {
		return engine.Ended, errNotServed
	}
	ref := refOf(r)
	l := &loop{s: s, run: run, gained: true}
	s.mu.Lock()
	s.loops[ref] = l
	s.mu.Unlock()
	lost := false
	defer func() {
		s.mu.Lock()
		delete(s.loops, ref)
		s.mu.Unlock()
		l.close(lost)
	}()
	verdict, err := l.play(ctx)
	lost = verdict == engine.Lost || errors.Is(err, engine.ErrLost)
	if !lost && l == nil { // PROOF: the worker is not told; the next holder goes on with a loop that is lost here
		l.stop(ctx)
	}
	return verdict, err
}

// ToolCall implements engine.ExternalLoopServer.
func (s *Server) ToolCall(ctx context.Context, r engine.Run, in engine.ExternalCall) (engine.ExternalResult, error) {
	if in.Origin != port.OriginSDKLoop || in.ID == "" || in.Tool == "" {
		return engine.ExternalResult{}, errRequest
	}
	a := s.ask(ctx, r, &request{call: &in})
	return a.result, a.err
}

// Mirror implements engine.ExternalLoopServer. The number that comes back can be lower than sequence: the batch behind a
// lost one is not stored.
func (s *Server) Mirror(ctx context.Context, r engine.Run, sequence uint64, entries [][]byte, droppedBefore bool) (accepted uint64, err error) {
	if sequence == 0 {
		return 0, errRequest
	}
	a := s.ask(ctx, r, &request{batch: &batch{sequence: sequence, entries: entries, dropped: droppedBefore}})
	return a.accepted, a.err
}

// End implements engine.ExternalLoopServer.
func (s *Server) End(ctx context.Context, r engine.Run, outcome engine.ExternalOutcome) error {
	if outcome.Kind < finished || outcome.Kind > failed {
		return errOutcome
	}
	return s.ask(ctx, r, &request{end: &outcome}).err
}

// The kinds of engine.ExternalOutcome.
const (
	finished   uint8 = 1
	outOfTurns uint8 = 2
	stopped    uint8 = 3
	failed     uint8 = 4
)

func refOf(r engine.Run) journal.Ref {
	rc := r.Context()
	return journal.Ref{Org: rc.Org, Run: rc.Run}
}

// request is what the worker wants from a run: one of call, batch and end.
type request struct {
	call  *engine.ExternalCall
	batch *batch
	end   *engine.ExternalOutcome

	answers core.Queue
}

type batch struct {
	sequence uint64
	entries  [][]byte
	dropped  bool // a batch before this one was lost
	during   bool // it came while calls ran, so it does not know their results
}

type answer struct {
	result   engine.ExternalResult
	accepted uint64
	err      error
}

func (q *request) answer(a answer) { q.answers.Put(a) }

// ask leaves a request in the mailbox of the run and waits for the answer. A caller that gives up takes nothing back: the
// run does what was asked, and the same request again finds the result.
func (s *Server) ask(ctx context.Context, r engine.Run, q *request) answer {
	s.mu.Lock()
	l := s.loops[refOf(r)]
	s.mu.Unlock()
	q.answers = s.rt.NewQueue(1)
	if l == nil || !l.post(q) {
		return answer{err: engine.ErrNoLoop}
	}
	for {
		if v, ok := q.answers.Take(askLook); ok {
			return v.(answer)
		}
		if err := ctx.Err(); err != nil {
			return answer{err: err}
		}
	}
}

// bounded calls the worker with a context that ends after CallFor.
func (s *Server) bounded(ctx context.Context, fn func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer s.rt.After(s.c.CallFor, cancel)()
	return fn(ctx)
}

// aborted is the result of a call that does not run because the loop ends.
func aborted() port.ToolResult {
	return port.ToolResult{Status: port.ToolError, Body: []byte(texts.Get("loop/aborted.txt")), Label: port.LabelInside}
}
