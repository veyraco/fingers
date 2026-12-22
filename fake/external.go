package fake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// ErrLoopRuns is what Start returns when the loop of the run is running already.
var ErrLoopRuns = errors.New("fake: the external loop of this run is running")

// For how long, and after what pause, the worker repeats a request that got no answer. A takeover is over long before:
// the lease of an engine copy lasts 10 seconds (docs/architecture/limits-and-clock.md).
const (
	externalPatience = time.Minute
	externalPause    = time.Second
)

// EngineDoor is what the worker of an external loop calls on the engine: the three external operations of
// EngineService (FG8, RC82). A test, or the server of the engine, implements it.
type EngineDoor interface {
	// ToolCall plans, records and executes one call. A repeated ExternalID gets the first result.
	ToolCall(ctx context.Context, rc port.RunContext, call port.ToolCall) (ExternalReply, error)
	// Mirror stores one batch of session entries and returns the highest batch number stored.
	Mirror(ctx context.Context, rc port.RunContext, batch MirrorBatch) (accepted uint64, err error)
	// End reports that the loop is over.
	End(ctx context.Context, rc port.RunContext, end ExternalEnd) error
}

// ExternalReply is the engine's answer to a tool call of an external loop (FG8). Stop means that the loop must end
// after this call.
type ExternalReply struct {
	Result port.ToolResult
	Stop   bool
}

// MirrorBatch is one batch of mirrored session entries (FG8). Batches are numbered from 1 without gaps; a batch the
// worker lost has no number, and the next one says DroppedBefore.
type MirrorBatch struct {
	Sequence      uint64
	Entries       [][]byte
	DroppedBefore bool
}

// ExternalOutcome says how an external loop ended (FG8). The numbers are those of the message in proto/.
type ExternalOutcome uint8

// The outcomes of an external loop.
const (
	ExternalFinished ExternalOutcome = 1
	ExternalMaxTurns ExternalOutcome = 2
	ExternalStopped  ExternalOutcome = 3
	ExternalFailed   ExternalOutcome = 4
)

// ExternalEnd is the worker's last word about a loop (FG8). Turns counts those of this attempt.
type ExternalEnd struct {
	Outcome   ExternalOutcome
	FinalText string
	Turns     uint32
}

// ExternalTurn is one scripted turn of an external loop (FG8): what the model says, then its calls, one after
// another. The loop is over after the first turn without a call.
type ExternalTurn struct {
	Text  string
	Calls []ExternalCall
	Takes time.Duration // the time of the model
	// LoseMirror loses the session entry of the turn on its way to the engine.
	LoseMirror bool
}

// ExternalCall is one scripted tool call of an external loop (FG8).
type ExternalCall struct {
	ID        string // the external_call_id, unique within the run
	Tool      string
	Arguments string
	// Twice sends the request a second time after its answer, as a worker does that lost the answer.
	Twice bool
}

// External is the worker that runs the loop of a vendor's SDK outside the engine (FG8, RC82). The loop is a script.
// It goes on when the engine copy that started it dies, repeats a request that got no answer until the next holder
// serves it, mirrors its session one turn at a time, and starts a resumed session after the last turn that was mirrored.
type External struct {
	rt core.Runtime

	mu      sync.Mutex
	door    EngineDoor
	scripts map[core.RunID][]ExternalTurn
	loops   map[core.RunID]*externalLoop
	replies map[core.RunID][]ExternalReply
	starts  []port.ExternalStart
}

type externalLoop struct {
	ctx    context.Context    // cancelled by Stop
	cancel context.CancelFunc // what Stop calls: ends the loop, and once that is over the repeats of its report
	over   bool
}

// NewExternal returns a worker that runs on rt, the runtime of its own machine.
func NewExternal(rt core.Runtime) *External {
	return &External{
		rt: rt, scripts: map[core.RunID][]ExternalTurn{}, loops: map[core.RunID]*externalLoop{},
		replies: map[core.RunID][]ExternalReply{},
	}
}

// Serve sets the engine the worker calls. After a takeover it is the door of the next holder.
func (x *External) Serve(door EngineDoor) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.door = door
}

// Script sets what the loop of a run does.
func (x *External) Script(run core.RunID, turns ...ExternalTurn) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.scripts[run] = turns
}

// Replies returns every answer to a tool call of a run, in order.
func (x *External) Replies(run core.RunID) []ExternalReply {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.replies[run])
}

// Starts returns what every loop was started with.
func (x *External) Starts() []port.ExternalStart {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.starts)
}

// Connect returns the worker as one engine copy sees it.
func (x *External) Connect(rt core.Runtime) port.ExternalLoop { return externalWorker{x, rt} }

type externalWorker struct {
	x  *External
	rt core.Runtime
}

func (c externalWorker) Start(ctx context.Context, rc port.RunContext, in port.ExternalStart) error {
	return tell(ctx, c.rt, "external/Start", func() error { return c.x.start(rc, in) })
}

func (c externalWorker) Stop(ctx context.Context, rc port.RunContext) error {
	return tell(ctx, c.rt, "external/Stop", func() error {
		c.x.mu.Lock()
		defer c.x.mu.Unlock()
		if loop := c.x.loops[rc.Run]; loop != nil {
			loop.cancel()
		}
		return nil
	})
}

func (x *External) start(rc port.RunContext, in port.ExternalStart) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	script := x.scripts[rc.Run]
	switch {
	case rc.Loop != core.LoopSDK:
		return fmt.Errorf("fake: run %s does not use an external loop", rc.Run)
	case x.door == nil:
		return errors.New("fake: the worker has no engine to call; see External.Serve")
	case len(script) == 0:
		return fmt.Errorf("fake: there is no script for the external loop of run %s", rc.Run)
	case in.Conn.Connection.IsZero() || in.Conn.Model == "" || in.MaxTurns == 0 || len(in.Prompt) == 0:
		return errors.New("fake: an external loop needs a connection, a prompt and at least one turn")
	case len(in.Resume) > len(script):
		return errors.New("fake: the session to resume is longer than the script")
	}
	for i, entry := range in.Resume {
		if want := sessionEntry(i+1, script[i]); string(entry) != string(want) {
			return fmt.Errorf("fake: session entry %d is not the one that was mirrored", i+1)
		}
	}
	if loop := x.loops[rc.Run]; loop != nil && !loop.over {
		return ErrLoopRuns
	}
	loop := &externalLoop{}
	loop.ctx, loop.cancel = context.WithCancel(context.Background())
	x.loops[rc.Run] = loop
	x.starts = append(x.starts, in)
	x.rt.Go("external loop", func() {
		end := x.play(loop.ctx, rc, in, script)
		// The report has a context of its own: a loop that was stopped says so too. A Stop that comes from now on
		// ends the repeats of the report.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		x.mu.Lock()
		loop.cancel()
		loop.cancel = cancel
		x.mu.Unlock()
		_ = x.repeat(ctx, func(ctx context.Context, door EngineDoor) error { return door.End(ctx, rc, end) })
		x.mu.Lock()
		defer x.mu.Unlock()
		loop.over = true
	})
	return nil
}

// play runs the script from the first turn that is not in the session yet.
func (x *External) play(ctx context.Context, rc port.RunContext, in port.ExternalStart, script []ExternalTurn) ExternalEnd {
	var end ExternalEnd
	over := func(outcome ExternalOutcome, text string) ExternalEnd {
		end.Outcome, end.FinalText = outcome, text
		if ctx.Err() != nil {
			end.Outcome = ExternalStopped
		}
		return end
	}
	sequence, dropped := uint64(len(in.Resume)), false
	for i := len(in.Resume); i < len(script); i++ {
		turn := script[i]
		if end.Turns == in.MaxTurns {
			return over(ExternalMaxTurns, "")
		}
		if err := pause(ctx, x.rt, turn.Takes); err != nil {
			return over(ExternalStopped, "")
		}
		end.Turns++
		for _, call := range turn.Calls {
			stop, err := x.call(ctx, rc, in, call)
			if err != nil {
				return over(ExternalFailed, err.Error())
			}
			if stop {
				return over(ExternalStopped, "")
			}
		}
		if turn.LoseMirror {
			dropped = true
		} else {
			sequence++
			batch := MirrorBatch{Sequence: sequence, Entries: [][]byte{sessionEntry(i+1, turn)}, DroppedBefore: dropped}
			dropped = false
			err := x.repeat(ctx, func(ctx context.Context, door EngineDoor) error {
				accepted, err := door.Mirror(ctx, rc, batch)
				if err == nil && accepted < batch.Sequence {
					err = fmt.Errorf("fake: batch %d was answered with %d", batch.Sequence, accepted)
				}
				return err
			})
			if err != nil {
				return over(ExternalFailed, err.Error())
			}
		}
		if len(turn.Calls) == 0 {
			return over(ExternalFinished, turn.Text)
		}
	}
	return over(ExternalFailed, "fake: the script ends with a turn that calls a tool")
}

// call sends one tool call to the engine.
func (x *External) call(ctx context.Context, rc port.RunContext, in port.ExternalStart, call ExternalCall) (stop bool, err error) {
	if !slices.ContainsFunc(in.Tools, func(def port.ToolDef) bool { return def.Name == call.Tool }) {
		return false, fmt.Errorf("fake: the loop was not given the tool %s", call.Tool)
	}
	times := 1
	if call.Twice {
		times = 2
	}
	for range times {
		err := x.repeat(ctx, func(ctx context.Context, door EngineDoor) error {
			reply, err := door.ToolCall(ctx, rc, port.ToolCall{
				Tool: call.Tool, Arguments: []byte(call.Arguments), Origin: port.OriginSDKLoop, ExternalID: call.ID,
			})
			if err != nil {
				return err
			}
			x.mu.Lock()
			defer x.mu.Unlock()
			x.replies[rc.Run] = append(x.replies[rc.Run], reply)
			stop = stop || reply.Stop
			return nil
		})
		if err != nil {
			return stop, err
		}
	}
	return stop, nil
}

// repeat makes one request to whoever serves the run now, and makes it again when it got no answer, until its patience
// or its context ends.
func (x *External) repeat(ctx context.Context, request func(ctx context.Context, door EngineDoor) error) error {
	until := x.rt.Steady() + externalPatience
	for {
		x.mu.Lock()
		door := x.door
		x.mu.Unlock()
		err := request(ctx, door)
		if err == nil || ctx.Err() != nil || x.rt.Steady() >= until {
			return err
		}
		if err := pause(ctx, x.rt, externalPause); err != nil {
			return err
		}
	}
}

// sessionEntry is the opaque session entry of a turn.
func sessionEntry(number int, turn ExternalTurn) []byte {
	entry := struct {
		Turn  int      `json:"turn"`
		Text  string   `json:"text"`
		Calls []string `json:"calls"`
	}{Turn: number, Text: turn.Text, Calls: []string{}}
	for _, call := range turn.Calls {
		entry.Calls = append(entry.Calls, call.ID)
	}
	out, err := json.Marshal(entry)
	if err != nil {
		panic(err) // numbers and texts always have a JSON form
	}
	return out
}
