package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine/script"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// This file serves the tool calls of the code that runs in a sandbox, while the command that started the code runs (TL18).
//
// The task of the run waits for the command, and it alone writes the journal. So a request is left at the door of the
// command and rings the queue on which the task waits; the task answers it and waits on. A call is planned, checked and run
// as a call of the model is. Its entry (journal.KindScriptCalls, under the turn and number of the command) stands before it
// goes out.
//
// A command that has ended and is run again, because its files are lost (repeat.go), has a door too (ReplayScript). It
// answers from the record alone: nothing is planned, nothing goes out and no entry is written, so it needs no turn of the
// task of the run and is open whatever that task waits for.
//
// Invariants: one command runs one changing call of a script at a time. A script never waits for a person: a call that needs
// a yes is refused. A script has no door to the sandbox or to another script. A command makes Config.ScriptCalls calls at
// most, counted from the journal. The same id under the same command gets the first result.

var (
	_ ScriptRecords  = (*actor)(nil)
	_ ScriptRequests = (*Engine)(nil)
)

// ScriptCalls implements ScriptRecords. A key of another organization or run is an error: an empty list would read as
// "nothing was changed".
func (a *actor) ScriptCalls(command core.ToolKey) ([]journal.ScriptCall, error) {
	if command.Org != a.ref.Org || command.Run != a.ref.Run {
		return nil, errors.New("engine: the command of these calls is of another run")
	}
	entries, _, err := a.read()
	if err != nil {
		return nil, err
	}
	return journal.ScriptCallsOf(entries, command.Turn, command.Call)
}

// replayDoor answers the code of a command that has ended and is run again.
//
// Invariant: a call gets a result only when the record holds one for the same id, tool and arguments. Any other call is
// refused and noted, because the engine never makes a call for a command that it runs again by itself. Arguments that are
// too large for the record to keep cannot be told apart, so a call with such arguments is refused too.
type replayDoor struct {
	key    core.ToolKey
	past   map[string]script.Past // the answered questions, by the id that the code gave
	missed atomic.Bool            // the code asked for something that the record does not answer
}

func (d *replayDoor) answer(in ScriptToolCall) (ScriptToolResult, error) {
	q, ok := d.past[in.ID]
	tool, arguments, bad := script.Kept(in.Tool, in.Arguments) // as the record holds a question
	if !ok || bad != "" || q.Tool != tool || q.ArgumentsError != bad || !bytes.Equal(q.Arguments, arguments) {
		d.missed.Store(true)
		return ScriptToolResult{}, ErrNoCommand
	}
	return ScriptToolResult{Result: *q.Result}, nil
}

// ReplayScript implements LostWork.
func (a *actor) ReplayScript(command core.ToolKey) (end func() (missed bool), err error) {
	if command.Org != a.ref.Org || command.Run != a.ref.Run {
		return nil, errors.New("engine: the command of these calls is of another run")
	}
	past, err := a.scriptPast(command.Turn, command.Call)
	if err != nil {
		return nil, err
	}
	d := &replayDoor{key: command, past: map[string]script.Past{}}
	for _, q := range past.questions {
		if q.Result != nil {
			d.past[q.ExternalID] = q
		}
	}
	a.replayed.Store(d)
	return func() bool {
		a.replayed.CompareAndSwap(d, nil)
		return d.missed.Load()
	}, nil
}

// commandDoor takes the calls of the code of one running command.
type commandDoor struct {
	key  core.ToolKey // of the command
	bell core.Queue   // the one on which the task of the run waits for the command

	queue []*commandCall // guarded by batch.mu
	rang  bool           // guarded by batch.mu: a ring is in bell and was not heard yet
	cut   bool           // guarded by batch.mu: the sandbox of the command is lost, so no call is taken
	busy  bool           // guarded by batch.mu: the task of the run serves a call

	// What follows belongs to the task of the run.
	loaded bool
	done   map[string]port.ToolResult // by the id that the code gave
	open   map[string]uint16          // the number of a call whose entry says that it changes something and has no result
	count  int                        // the calls of the command so far
	next   int                        // the number of the next one
}

// doorBell is what the door puts into the queue of the command.
type doorBell struct{}

// commandCall is one request at a door.
type commandCall struct {
	in      ScriptToolCall
	answers core.Queue
}

type commandAnswer struct {
	result ScriptToolResult
	err    error
}

// ScriptToolCall implements ScriptRequests: it leaves the call at the door of its command and waits for the answer.
func (e *Engine) ScriptToolCall(ctx context.Context, org core.OrgID, run core.RunID, in ScriptToolCall) (ScriptToolResult, error) {
	if in.ID == "" || in.Tool == "" || in.Parent.Org != org || in.Parent.Run != run {
		return ScriptToolResult{}, ErrNoCommand
	}
	s, a := e.actorOf(journal.Ref{Org: org, Run: run})
	if a == nil {
		return ScriptToolResult{}, e.notHere(ctx, org, run, ErrNoCommand)
	}
	if !e.holdsShard(s) {
		return ScriptToolResult{}, ErrLost
	}
	if d := a.replayed.Load(); d != nil && d.key == in.Parent {
		return d.answer(in)
	}
	q := &commandCall{in: in, answers: e.d.RT.NewQueue(1)}
	if b := a.loop.running.Load(); b == nil || !b.leave(q) {
		return ScriptToolResult{}, ErrNoCommand
	}
	for {
		if v, ok := q.answers.Take(time.Second); ok {
			answer := v.(commandAnswer)
			return answer.result, answer.err
		}
		// A caller that gives up takes nothing back: the same request again finds the result.
		if err := ctx.Err(); err != nil {
			return ScriptToolResult{}, err
		}
	}
}

// open opens the door of a command that starts.
func (b *batch) open(key core.ToolKey, bell core.Queue) *commandDoor {
	d := &commandDoor{key: key, bell: bell}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.door = d
	return d
}

// leave puts a call at the door of its command. It reports false when that command does not run.
func (b *batch) leave(q *commandCall) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	d := b.door
	if d == nil || b.over || d.cut || d.key != q.in.Parent {
		return false
	}
	d.queue = append(d.queue, q)
	if !d.rang {
		d.rang = d.bell.Put(doorBell{})
	}
	return true
}

// waiting takes the next call from a door. Without one the next call rings again.
func (b *batch) waiting(d *commandDoor) *commandCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(d.queue) == 0 {
		d.rang = false
		return nil
	}
	q := d.queue[0]
	d.queue = d.queue[1:]
	d.busy = true
	return q
}

// shut closes a door. The calls that wait at it are not run.
func (b *batch) shut(d *commandDoor) {
	b.mu.Lock()
	if b.door == d {
		b.door = nil
	}
	rest := d.queue
	d.queue = nil
	b.mu.Unlock()
	for _, q := range rest {
		q.answers.Put(commandAnswer{err: ErrNoCommand})
	}
}

// served notes that the call that was served has ended.
func (b *batch) served(d *commandDoor) {
	b.mu.Lock()
	defer b.mu.Unlock()
	d.busy = false
}

// cut drops the calls that wait at the door of a command and takes no new one. It returns that door, nil when the command
// has none, and whether a call of it is still served.
func (b *batch) cut(key core.ToolKey) (d *commandDoor, busy bool) {
	b.mu.Lock()
	d = b.door
	if d == nil || d.key != key {
		b.mu.Unlock()
		return nil, false
	}
	rest := d.queue
	d.queue, d.cut, busy = nil, true, d.busy
	b.mu.Unlock()
	for _, q := range rest {
		q.answers.Put(commandAnswer{err: ErrNoCommand})
	}
	return d, busy
}

// takeAgain opens a door that was cut.
func (b *batch) takeAgain(d *commandDoor) {
	b.mu.Lock()
	defer b.mu.Unlock()
	d.cut = false
}

// CutScript implements LostWork.
func (a *actor) CutScript(ctx context.Context, command core.ToolKey) (func(), error) {
	b := a.loop.running.Load()
	if b == nil {
		return func() {}, nil
	}
	for {
		d, busy := b.cut(command)
		switch {
		case d == nil:
			return func() {}, nil
		case !busy:
			return func() { b.takeAgain(d) }, nil
		}
		a.e.d.RT.Sleep(100 * time.Millisecond)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// serve answers the calls that wait at the door of a command, on the task of the run. over says that the time of the
// command has passed: no call starts any more.
func (l *loop) serve(b *batch, d *commandDoor, over func() bool) {
	for !over() {
		q := b.waiting(d)
		if q == nil {
			return
		}
		func() {
			answer := commandAnswer{err: ErrNoCommand} // what the caller gets when answering ends in a panic
			defer func() {
				b.served(d)
				q.answers.Put(answer)
			}()
			answer.result, answer.err = l.h.scriptCalled(b.ctx, b, d, q.in)
		}()
	}
	b.shut(d)
}

// scriptCalled runs one call of the code of a command. What ends the run is kept in batch.fault, and the code is told to stop;
// the run ends when the command has.
func (a *actor) scriptCalled(ctx context.Context, b *batch, d *commandDoor, in ScriptToolCall) (ScriptToolResult, error) {
	told := ScriptToolResult{Result: *errorResult(texts.Get("loop/aborted.txt")), Stop: true}
	fault := func(err error) (ScriptToolResult, error) {
		b.fault = err
		if errors.Is(err, ErrLost) {
			return ScriptToolResult{}, ErrLost // the next holder answers
		}
		return told, nil
	}
	if b.fault != nil || a.halt.stopped() {
		return told, nil
	}
	turn, parent := d.key.Turn, d.key.Call
	if !d.loaded {
		past, err := a.scriptPast(turn, parent)
		if err != nil {
			return fault(err)
		}
		d.loaded, d.done, d.open = true, map[string]port.ToolResult{}, map[string]uint16{}
		d.count, d.next = len(past.questions), past.next
		for _, q := range past.questions {
			// A call without a result is asked again under its number only when its entry says that it changes something.
			// Any other one changed nothing, and its entry does not describe what is planned now: it gets a new number and
			// a new entry.
			switch {
			case q.Result != nil:
				d.done[q.ExternalID] = *q.Result
			case past.journaled[q.Number].Changes():
				d.open[q.ExternalID] = q.Number
			}
		}
	}
	if r, ok := d.done[in.ID]; ok && false {
		return ScriptToolResult{Result: r}, nil
	}
	number, again := d.open[in.ID]
	if !again {
		if d.count >= a.e.c.ScriptCalls || d.next > 1<<16-1 {
			return ScriptToolResult{Result: *errorResult(texts.Get("engine/script_call_limit.txt"))}, nil
		}
		number = uint16(d.next)
		d.next++
		d.count++
		d.open[in.ID] = number
	}
	near, err := a.limits(turn - 1)
	if err != nil {
		return fault(err)
	}
	a.injected = append(a.injected, near...)
	calls := []port.ToolCall{{
		Number: number, ExternalID: in.ID, Tool: in.Tool, Arguments: in.Arguments, Origin: port.OriginSandboxScript,
	}}
	journaled := map[uint16]journal.ScriptCall{}
	if again {
		journaled[number] = journal.ScriptCall{Effect: core.EffectRepeatable} // its entry says that it changes something
	}
	h := &scriptHost{
		a: a, b: b, turn: turn, parent: parent, sent: map[uint16]bool{}, journaled: journaled,
		calls: calls, begun: a.e.d.RT.Steady(),
	}
	h.deps = a.loop.tools.Nested()
	h.deps.Tools = &scriptGateway{ToolGateway: a.e.d.Tools, h: h}
	h.deps.Check, h.deps.Start, h.deps.WriteAnswer = h.commandCheck, h.starting, h.write
	h.deps.Outside = a.scriptOutside
	out, err := h.deps.Run(ctx, a.rc, a.fence, turn, calls, a.loop.earlier)
	if errors.Is(err, ErrLost) || a.halt.lost() || err == nil && out.Verdict == toolcall.Fenced {
		return fault(ErrLost)
	}
	if written := a.recordScript(ctx, turn, parent, out.Results, h.sent, false, 0); written != nil {
		return fault(written)
	}
	answered := func(r port.ToolResult) (ScriptToolResult, error) {
		delete(d.open, in.ID)
		d.done[in.ID] = r
		return ScriptToolResult{Result: r}, nil
	}
	have := map[uint16]bool{}
	for _, r := range out.Results {
		have[r.Call.Number] = true
	}
	if err == nil && out.Verdict == toolcall.Continue && len(out.Results) == 1 {
		return answered(out.Results[0].Result)
	}
	at := uint16(0) // the call whose end is not known stays as toolcall left it
	if err == nil && out.Verdict == toolcall.UnknownChange {
		at = number
	}
	end, onPurpose := errors.AsType[*ending](err)
	if settled := h.settle(have, at, at != 0 || onPurpose && end.park != 0 || errors.Is(err, errJournal)); settled != nil {
		return fault(settled)
	}
	switch {
	case err != nil:
		return fault(err)
	case out.Verdict == toolcall.Stopped:
		return told, nil
	case out.Verdict == toolcall.UnknownChange:
		return fault(parks(core.ParkChangeUnknown, "nobody can say whether the change by "+in.Tool+" was made"))
	case out.Verdict == toolcall.NeedApproval && len(h.keyed) == 1:
		// A rule of the engine has added a person to the plan (U18). The code is told, and the journal keeps it.
		refused := *errorResult(texts.Get("engine/script_needs_yes.txt"))
		made := []toolcall.Result{{Planned: h.keyed[0], Result: refused}}
		if written := a.recordScript(ctx, turn, parent, made, nil, false, 0); written != nil {
			return fault(written)
		}
		return answered(refused)
	}
	return fault(errors.New("engine: an unknown verdict: " + out.Verdict.String()))
}

// commandCheck is toolcall.Deps.Check for a call of the code of a command.
func (h *scriptHost) commandCheck(_ context.Context, p toolcall.Planned) (string, bool, error) {
	switch {
	case p.Plan.Sandbox:
		return texts.Get("engine/script_no_command.txt"), false, nil
	case p.Plan.Script:
		return texts.Get("engine/script_no_nesting.txt"), false, nil
	case p.Plan.Approval != port.ApprovalNone:
		return texts.Get("engine/script_needs_yes.txt"), false, nil
	}
	return h.hooked(p)
}

// notHere says why a request about a run finds no actor. The run's row names its shard: here when the copy holds it, so that
// the request is sent again here, and ErrLost when another copy does. A run without a row, and a store that does not answer,
// are here: neither says that another copy holds the run.
func (e *Engine) notHere(ctx context.Context, org core.OrgID, run core.RunID, here error) error {
	var row runstate.RunRow
	err := bounded(e.d.RT, ctx, callFor, func(ctx context.Context) (err error) {
		row, err = e.d.State.Run(ctx, org, run)
		return err
	})
	switch {
	case errors.Is(err, runstate.ErrNotFound):
		return here
	case err != nil:
		return fmt.Errorf("%w: the row of the run cannot be read", here)
	}
	if s := e.shard(row.RunShard); s == nil || !e.holdsShard(s) {
		return ErrLost
	}
	return here
}
