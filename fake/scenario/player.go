package scenario

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
)

// The refusals of a Loop.
var (
	// ErrBusy means a run is under way.
	ErrBusy = errors.New("scenario: a run is under way")
	// ErrNothingToContinue means there is no message to continue from.
	ErrNothingToContinue = errors.New("scenario: there is nothing to continue from")
	// ErrAnswerIsLast means the last message is an answer and nothing waits.
	ErrAnswerIsLast = errors.New("scenario: the last message is an answer")
)

// Loop is the loop under test, as the person of a scenario uses it. A test writes one around its engine.
type Loop interface {
	// Prompt starts a run with messages and returns when the run has ended. While a run is under way it returns
	// ErrBusy at once; the player also calls it from inside a hook or an event.
	Prompt(messages []Message) error
	// Continue starts a run from what is there. It refuses with one of the three errors of this package.
	Continue() error
	// Steer puts messages into the queue for the running work.
	Steer(messages []Message)
	// FollowUp puts messages into the queue for afterwards.
	FollowUp(messages []Message)
	// Cancel stops the run, if there is one.
	Cancel()
	// Reset drops the transcript and the queues, or returns ErrBusy.
	Reset() error
	// Set replaces parts of the state.
	Set(c Change)
	// Progress is a tool that reports how far it is. No port carries progress, so the player hands it over here. The
	// loop must drop the progress of a call that has ended.
	Progress(call, text string)
	// State returns what is there now.
	State() State
}

// State is the state of a Loop.
type State struct {
	Transcript []Message
	Queued     Queued
}

// Player plays one scenario, once.
type Player struct {
	rt     core.Runtime
	s      *Scenario
	loop   Loop
	script *fake.Scripted

	mu         sync.Mutex // never held while the loop is called
	out        Outcome
	faults     []error
	applied    []bool // by input
	fired      []bool // by hook
	began      bool   // the run that an input started has sent its first event
	runs       int
	asked      int           // how many answers the loop has asked for
	announced  *Request      // the request that the next step sends
	arrived    int           // bytes of text of the current answer that the loop has seen
	update     int           // the last update among the events, while a next one can prolong it; else -1
	running    int           // tools
	until      time.Duration // the last moment at which something that a tool started happens
	ran        map[core.ToolKey]*call
	closed     map[core.ToolKey]bool // keys that CloseKey refused for ever
	never      []core.Queue
	playedOnce bool
}

// New returns a player for one scenario.
func New(rt core.Runtime, s *Scenario) (*Player, error) {
	script, err := fake.NewScripted(nil)
	if err != nil {
		return nil, err
	}
	return &Player{
		rt: rt, s: s, script: script, applied: make([]bool, len(s.Inputs)), fired: make([]bool, len(s.Hooks)), update: -1,
		ran: map[core.ToolKey]*call{}, closed: map[core.ToolKey]bool{},
	}, nil
}

// Play plays the inputs against the loop and returns what happened. It must run as a task of the player's runtime. A
// run that never ends keeps it waiting for ever. The error says what is wrong with the scenario, or how the loop
// broke the agreement with the player; a loop that only does the wrong thing shows in Outcome.Diff.
func (p *Player) Play(loop Loop) (Outcome, error) {
	if p.playedOnce {
		return Outcome{}, errors.New("scenario: a player plays once")
	}
	p.playedOnce, p.loop = true, loop
	p.outside("start")
	state := loop.State()

	p.mu.Lock()
	defer p.mu.Unlock()
	for _, q := range p.never {
		q.Put(nil)
	}
	for i, in := range p.s.Inputs {
		if !p.applied[i] {
			p.fault("input %d (%s) was never reached", i+1, in.At)
		}
	}
	for i, h := range p.s.Hooks {
		if !p.fired[i] && !h.Never {
			p.fault("the hook %s was never reached", h.At)
		}
	}
	p.out.RequestCount = len(p.out.Requests)
	p.out.Transcript, p.out.Queued = state.Transcript, state.Queued
	return p.out, errors.Join(p.faults...)
}

// fault notes what is wrong with the scenario or with the use of the player. The caller holds mu.
func (p *Player) fault(format string, args ...any) {
	p.faults = append(p.faults, fmt.Errorf("scenario %s: "+format, append([]any{p.s.ID}, args...)...))
}

// outside applies the inputs of a position at which no run is under way, each with the run it starts.
func (p *Player) outside(position string) {
	for i := range p.s.Inputs {
		if !p.take(i, position) {
			continue
		}
		p.mu.Lock()
		p.began = false
		p.mu.Unlock()
		p.apply(i)

		p.mu.Lock()
		if !p.began {
			p.mu.Unlock()
			continue
		}
		p.runs++
		idle := fmt.Sprintf("run:%d:idle", p.runs)
		p.out.Events = append(p.out.Events, Event{Type: entryRunIsIdle, Run: p.runs})
		left := p.until - p.rt.Steady()
		p.mu.Unlock()
		// What a tool still does after the run must stay without effect.
		if left >= 0 {
			p.rt.Sleep(left + time.Microsecond)
		}
		p.outside(idle)
	}
}

// take reports whether an input is at the position and still to be applied, and marks it.
func (p *Player) take(input int, position string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.applied[input] || p.s.Inputs[input].At != position {
		return false
	}
	p.applied[input] = true
	return true
}

// reach applies the inputs of a position inside a run.
func (p *Player) reach(position string) {
	for i := range p.s.Inputs {
		if p.take(i, position) {
			p.apply(i)
		}
	}
}

func (p *Player) apply(input int) {
	in := p.s.Inputs[input]
	var err error
	switch in.Action {
	case ActPrompt:
		err = p.loop.Prompt(slices.Clone(in.Messages))
	case ActContinue:
		err = p.loop.Continue()
	case ActSteer:
		p.loop.Steer(in.Messages)
	case ActFollowUp:
		p.loop.FollowUp(in.Messages)
	case ActCancel:
		p.loop.Cancel()
	case ActReset:
		err = p.loop.Reset()
	case ActSet:
		p.loop.Set(in.Set)
	}
	if err == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	code := ""
	switch {
	case errors.Is(err, ErrBusy):
		code = "busy"
	case errors.Is(err, ErrNothingToContinue):
		code = "nothing_to_continue"
	case errors.Is(err, ErrAnswerIsLast):
		code = "answer_is_last"
	default:
		p.fault("input %d was refused with an unknown error: %w", input+1, err)
	}
	p.out.Errors = append(p.out.Errors, Refusal{Input: input + 1, Code: code})
}

// Asked returns how many answers the loop has asked for so far, over all runs. The answer to the last question has
// the id a<Asked>.
func (p *Player) Asked() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asked
}

// Prepare is the hook between two turns, before the next one begins. The loop adds Hook.Messages. Like every hook it
// returns an error when the scenario lets it fail.
func (p *Player) Prepare() (Hook, error) {
	return p.hook(fmt.Sprintf("turn:%d:prepare", p.Asked()+1))
}

// Request is the hook after the new messages of a turn and before its request. The loop replaces what Context, Model
// and Thinking hold.
func (p *Player) Request() (Hook, error) {
	return p.hook(fmt.Sprintf("turn:%d:request", p.Asked()+1))
}

// Finish is the hook when every result of the turn is there and the turn has not ended. The loop follows
// Hook.Decision.
func (p *Player) Finish() (Hook, error) {
	return p.hook(fmt.Sprintf("turn:%d:finish", p.Asked()))
}

// Before is the hook before a call whose arguments are checked. The loop does not run the call when Block is set.
func (p *Player) Before(call string) (Hook, error) { return p.hook("call:" + call + ":before") }

// After is the hook after a call that ran. The loop applies Patch to the result.
func (p *Player) After(call string) (Hook, error) { return p.hook("call:" + call + ":after") }

func (p *Player) hook(position string) (Hook, error) {
	var h Hook
	i := slices.IndexFunc(p.s.Hooks, func(h Hook) bool { return h.At == position })
	if i >= 0 {
		h = p.s.Hooks[i]
		p.mu.Lock()
		p.fired[i] = true
		p.out.Events = append(p.out.Events, Event{Type: entryStep, At: position})
		if h.Never {
			p.fault("the hook %s was reached", position)
		}
		p.mu.Unlock()
	}
	p.reach(position)
	if h.DelayMs > 0 {
		p.rt.Sleep(ms(h.DelayMs))
	}
	if h.Throw != nil {
		return Hook{}, errors.New(*h.Throw)
	}
	return h, nil
}

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

// Emit is the observer of the loop's events. It returns when every listener has seen the event, with the error of a
// listener that failed. The loop goes on all the same: a listener changes nothing in a run (DV-11 to DV-13).
func (p *Player) Emit(e Event) error {
	first, positions := p.note(e)
	for _, position := range positions {
		p.reach(position)
	}
	if !first {
		return nil
	}
	for _, l := range p.s.Listeners {
		if l.On != e.Type || l.Message != "" && l.Message != e.Message || l.Call != "" && l.Call != e.Call {
			continue
		}
		if l.DelayMs > 0 {
			p.rt.Sleep(ms(l.DelayMs))
			p.mu.Lock()
			p.out.Events = append(p.out.Events, Event{Type: entrySettled, On: l.On})
			p.mu.Unlock()
		}
		if l.Fail != nil {
			return errors.New(*l.Fail)
		}
	}
	return nil
}

// note records an event. first is false for an update that only prolongs the one before it.
func (p *Player) note(e Event) (first bool, positions []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e.Type != MessageUpdate {
		p.update = -1
	}
	switch e.Type {
	case AgentStart:
		p.began = true
	case TurnStart, MessageStart, ToolStart, ToolUpdate, TurnEnd, AgentEnd, ProviderEvent:
	case MessageUpdate:
		if e.Kind == PieceText {
			p.arrived += len(e.Text)
		}
		positions = p.arrivedPositions()
		if p.update >= 0 && p.out.Events[p.update].Block == e.Block {
			p.out.Events[p.update].Text += e.Text
			return false, positions
		}
		p.update = len(p.out.Events)
	case MessageEnd:
		if e.Message == "a"+strconv.Itoa(p.asked) {
			positions = []string{fmt.Sprintf("turn:%d:after_answer", p.asked)}
		}
	case ToolEnd:
		positions = []string{"call:" + e.Call + ":end"}
	default:
		p.fault("the loop sent an event of the unknown type %q", e.Type)
	}
	p.out.Events = append(p.out.Events, e)
	return true, positions
}

// arrivedPositions returns the positions turn:<n>:event:<k> whose k pieces the loop has seen. The caller holds mu.
func (p *Player) arrivedPositions() []string {
	var out []string
	prefix := fmt.Sprintf("turn:%d:event:", p.asked)
	for i, in := range p.s.Inputs {
		number, ok := strings.CutPrefix(in.At, prefix)
		if !ok || p.applied[i] {
			continue
		}
		k, _ := strconv.Atoi(number)
		turn := p.turn()
		if turn == nil || k > len(turn.Events) {
			p.fault("there is no position %s", in.At)
			continue
		}
		size := 0
		for _, piece := range turn.Events[:k] {
			if piece.T != PieceText {
				p.fault("the pieces before %s must be text", in.At)
			}
			size += len(piece.Text())
		}
		if p.arrived >= size {
			out = append(out, in.At)
		}
	}
	return out
}

// turn returns the script of the answer that was asked for last, or nil. The caller holds mu.
func (p *Player) turn() *Turn {
	i := slices.IndexFunc(p.s.Model, func(t Turn) bool { return t.Turn == p.asked })
	if i < 0 {
		return nil
	}
	return &p.s.Model[i]
}

// Announce says what the next model request holds. A request on the wire is bytes and names no message ids, so the
// loop calls it right before it asks the model. The player fills in the turn.
func (p *Player) Announce(r Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.announced = &r
}

// Model returns the model of the scenario. The loop asks it once in every turn, also in one that begins after a
// cancel: that step ends with the context's error and is no request.
func (p *Player) Model() port.ModelStepper { return modelStepper{p, p.script.Connect(p.rt)} }

// Tools returns the tools of the scenario. They ignore a cancel, as a tool may: it is the loop that waits no longer.
func (p *Player) Tools() port.ToolGateway { return toolGateway{p} }
