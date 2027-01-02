package engine

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// phase is where a run stands in its turn. Steps 1 to 7 are those of docs/architecture/turn.md.
type phase uint8

const (
	phaseStart   phase = iota // the run was built and has done nothing
	phaseCheck                // 1: may the run go on, and what does the turn begin with
	phaseBuild                // 2: the request
	phaseSend                 // 3: ask the model
	phaseRead                 // 4: read the answer
	phaseAnswer               // 5: write the answer, with the plan of its calls and their change rows
	phaseTools                // 6: run the calls
	phaseResults              // 7: write the results
	phaseDone                 // the model says that it is done
	phaseOver                 // the loop ended
)

// String returns the name of the phase in points and in Stats.
func (p phase) String() string {
	names := [...]string{"start", "check", "build", "send", "read", "answer", "tools", "results", "done", "over"}
	if int(p) >= len(names) {
		return fmt.Sprintf("phase %d", uint8(p))
	}
	return names[p]
}

// follows reports whether the state machine has the move from p to next. Every phase can go to phaseOver: a stop, a loss
// or an error ends the loop from anywhere.
func (p phase) follows(next phase) bool {
	if next == phaseOver {
		return true
	}
	switch p {
	case phaseStart:
		return next == phaseCheck || next == phaseAnswer // the second one goes on with calls that had no result
	case phaseCheck:
		return next == phaseBuild
	case phaseBuild:
		return next == phaseSend || next == phaseAnswer // the second one: the host stands for the step of the model
	case phaseSend:
		return next == phaseRead || next == phaseSend // the next try
	case phaseRead:
		return next == phaseAnswer || next == phaseSend // a try that broke, or a compaction
	case phaseAnswer:
		return next == phaseTools || next == phaseResults
	case phaseTools:
		return next == phaseResults
	case phaseResults:
		return next == phaseCheck || next == phaseDone || next == phaseAnswer // a person said yes while the run waited
	case phaseDone:
		return next == phaseCheck
	}
	return false
}

// message is one message on its way into the conversation. When it is there only its piece stays (FX-22).
type message struct {
	id     string
	block  dialect.Block
	notice journalv1.NoticeKind // for a notice: what the journal calls it
	kept   bool                 // the conversation has it already
}

// going says how the loop goes on after a turn.
type going uint8

const (
	goAsUsual going = iota
	goAgain         // one more turn, also when the model asked for nothing
	goHome          // the run ends here
	goDone          // the run is through, whatever the model asks for: an answer that made a card
)

// host is what the loop leaves to whoever runs it. A job on a server is one host (actor.go); the scenarios of
// conformance/loop play another one, which keeps a conversation as a person's session does.
//
// The run's own task calls every method, one at a time. An error ends the loop; ErrStopped, ErrLost and the errors of
// ending mean what they say, and any other one is a failure of the run.
type host interface {
	// scriptCalled answers a call of the code of a running command (command.go).
	scriptCalled(ctx context.Context, b *batch, d *commandDoor, in ScriptToolCall) (ScriptToolResult, error)
	// opening returns the messages that the run begins with.
	opening(ctx context.Context) ([]message, error)
	// check is step 1. It returns the messages of the turn: those that waited, and what check adds to them.
	check(ctx context.Context, first bool, waiting []message) ([]message, error)
	// steer returns what people sent since it was called last. It is not called after a stop (DV-02).
	steer(ctx context.Context) ([]message, error)
	// add makes messages part of the conversation, and returns them as they became.
	add(ctx context.Context, messages []message) ([]message, error)
	// build is step 2: the last look at the request. It returns what is still to be added.
	build(ctx context.Context) ([]message, error)
	// send is step 3. The reply has its id also when there is an error.
	send(ctx context.Context, try int) (reply, error)
	// move carries out what the host of the run wants before the next step of the model (port.Procedure). The answer that
	// it returns stands for that step; without one the model is asked.
	move(ctx context.Context) (*answer, error)
	// unasked returns the id of the answer that a stop left unasked.
	unasked(ctx context.Context) string
	// again says whether a step that failed is sent once more, and waits until then. Nothing of the answer arrived, or
	// err is a port.ErrTooLong. A false without an error means that the failure stands. keep withdraws the broken answer
	// at once; without it that is done after again returns.
	again(ctx context.Context, err error, try int, keep func() error) (bool, error)
	// withdrawn is told of an answer that was thrown away, with what it used: one that had begun, or a step that ended in
	// silence.
	withdrawn(a *answer) error
	// overflowed reports whether a complete answer says that the conversation did not fit the model.
	overflowed(a *answer) bool
	// record is journal write 1: the answer with the plan of its calls. It is called again for the same answer when calls
	// go on after an approval, and then does nothing.
	record(ctx context.Context, a *answer, planned []toolcall.Planned) error
	// results is journal write 2: the results of calls of the answer. It comes twice when a call in between waits for a yes.
	results(ctx context.Context, a *answer, results []callResult) error
	// approve waits for the yes that a call needs, as long as the run may keep its place; the approval of its plan says
	// whose yes it is. Without an error it is a yes. earlier are the changes of earlier attempts because of which a person is
	// asked. When they are payments, the run does not wait with its place.
	approve(ctx context.Context, p toolcall.Planned, earlier runstate.EarlierChanges, payment bool) (port.Yes, error)
	// before is asked for each call that would start, a second time when the first one ended with a question to a person.
	// A lost lease is an error of it.
	before(ctx context.Context, p toolcall.Planned) (*Refusal, error)
	// granted says whether the run may still act. It is asked again as the last thing before a call is handed to its tool, by
	// the run's own task. An error of it starts no further call of the answer.
	granted() error
	// starting and after stand around the tool. Reading calls of one answer come here from several tasks at once.
	starting(p toolcall.Planned)
	after(ctx context.Context, p toolcall.Planned, r port.ToolResult, ran time.Duration) (port.ToolResult, error)
	// turned is called when every result of the turn is written.
	turned(ctx context.Context, a *answer) (going, error)
	// done is called when the model asks for nothing. With Continue the messages begin the next turn.
	done(ctx context.Context, again bool) ([]message, Verdict, error)
}

// ending is the error of a host that parks the run or ends it on purpose.
type ending struct {
	park core.ParkReason // not zero: park
	note string
	due  time.Time // of a park; zero: none
	// earlier are the changes of earlier attempts because of which the run parks
	earlier runstate.EarlierChanges
	limit   Limit // not zero: the attempt ends because of this limit
}

func (e *ending) Error() string {
	if e.park != 0 {
		return "engine: the run parks, " + e.park.String() + ": " + e.note
	}
	return fmt.Sprintf("engine: the run reached limit %d", e.limit)
}

// Is makes the three noes of actor.granted known to a hook as ErrNotAllowed.
func (e *ending) Is(target error) bool {
	return target == ErrNotAllowed && (e.park == core.ParkEmergencyStop || e.park == core.ParkNeedsApprovalAgain ||
		e.park == core.ParkServiceDown && e.note == NoteRightsUnknown)
}

func parks(why core.ParkReason, note string) error { return &ending{park: why, note: note} }

// tooLongAsks is how often the host is asked in a turn about a conversation that is too long, while no compaction comes
// about. It is a guess.
const tooLongAsks = 3

// SummaryPassed is what OnModelError returns as met when no compaction came about and a model that was asked for the summary
// failed for a reason that passes: it was busy or down, or its answer broke. Time can help then, also when another model of
// the run cannot make the summary at all. When the run then parks because the conversation stays too long, it parks as a
// provider that is away (core.ParkProviderDown) and not with core.ParkConversationTooLong (FG26, RC74).
//
// It parks nothing by itself, and only what the hook answered last about a conversation that is too long counts.
type SummaryPassed struct {
	// NotBefore is the earliest time that a provider named for another try; zero when none did. The park is due then.
	NotBefore time.Time
}

// Error implements error.
func (SummaryPassed) Error() string { return "engine: the summary failed for a reason that passes" }

// due returns when a run that parked for it is looked at again. The time comes from outside, so it is held between planLeast
// and planMost from now; without one the park has no due time, as any other park of a provider that is away.
func (p SummaryPassed) due(now time.Time) time.Time {
	if p.NotBefore.IsZero() {
		return time.Time{}
	}
	return now.Add(min(max(p.NotBefore.Sub(now), planLeast), planMost))
}

// stillTooLong parks a run whose conversation stays too long and of which no compaction was written.
func (l *loop) stillTooLong() error {
	if l.passed == nil {
		return parks(core.ParkConversationTooLong, "the conversation is too long, and no model of the run made a summary")
	}
	return &ending{
		park: core.ParkProviderDown, due: l.passed.due(l.rt.Now()),
		note: "the conversation is too long, and the model for the summary does not answer now",
	}
}

// loop is the control flow of one run (FG21). It decides what comes after what, and nothing else: it calls no port.
type loop struct {
	rt    core.Runtime
	h     host
	halt  *halt
	tools *toolcall.Deps // of the run; its functions lead here
	watch func(Event)
	// caught is told what ended in a task that is not the run's own, when that can be a panic.
	caught func(error)
	rc     port.RunContext
	fence  core.Fence
	// earlier has the change rows of the order. Only those of other attempts count.
	earlier []runstate.ChangeRow
	grace   time.Duration // how long a tool may still answer after a stop
	margin  time.Duration // how long the loop waits past the time limit of a tool

	turn    core.Turn
	used    core.Turn     // no turn up to this one begins again: an answer that could not be written used its keys
	now     atomic.Uint32 // the phase; others only read it
	first   bool
	open    *answer // set when the run goes on in the middle of a turn: its calls without a result
	inTurn  bool
	waiting []message
	mine    []string              // the messages of this stretch of the run
	running atomic.Pointer[batch] // the calls of the turn, while they run

	compactions int // entries of compactions that the host has written
	// passed is set when the hook's last answer about a conversation that is too long was a SummaryPassed.
	passed *SummaryPassed
}

func (l *loop) phase() phase { return phase(l.now.Load()) }

func (l *loop) emit(e Event) {
	if l.watch != nil {
		if e.Turn == 0 {
			e.Turn = l.turn
		}
		l.watch(e)
	}
}

// enter moves the run to its next phase. A move that the state machine does not have is a fault of the engine.
func (l *loop) enter(next phase) {
	if now := l.phase(); !now.follows(next) {
		panic(fmt.Sprintf("engine: no move from %s to %s", now, next))
	}
	l.now.Store(uint32(next))
	l.rt.Point("engine/" + next.String())
}

// run plays the run to its end, or until it parks or is lost. The error says why it did not go on: ErrStopped, ErrLost,
// an *ending, or a failure. With a nil error the verdict is that of host.done, or Ended.
func (l *loop) run(ctx context.Context) (Verdict, error) {
	l.first = l.open == nil
	l.emit(Event{Kind: EventRunStart})
	verdict, err := l.turns(ctx)
	if errors.Is(err, ErrLost) || l.halt.lost() {
		l.now.Store(uint32(phaseOver))
		return Lost, ErrLost
	}
	if err != nil {
		l.broke(err)
	}
	l.enter(phaseOver)
	l.emit(Event{Kind: EventRunEnd, Messages: l.mine})
	return verdict, err
}

// turns runs one turn after the other.
func (l *loop) turns(ctx context.Context) (Verdict, error) {
	a := l.open
	if a != nil {
		l.inTurn = true
		l.emit(Event{Kind: EventTurnStart})
	}
	for {
		var err error
		if a == nil {
			if err = l.begin(ctx); err != nil {
				return Ended, err
			}
			if a, err = l.h.move(ctx); err != nil {
				return Ended, err
			}
			if a == nil {
				if a, err = l.ask(ctx); err != nil {
					return Ended, err
				}
			}
		}
		more, next := false, goAsUsual
		if !a.failed() {
			if more, err = l.runCalls(ctx, a); err != nil {
				return Ended, err
			}
			if err = l.halt.err(); errors.Is(err, ErrLost) {
				return Lost, err
			}
		}
		if next, err = l.h.turned(ctx, a); err != nil {
			return Ended, err
		}
		var calls []string
		if !a.failed() {
			calls = a.callIDs()
		}
		l.endTurn(a.id, calls)
		switch {
		case a.stop == dialect.StopCancelled && l.halt.stopped():
			return Ended, ErrStopped
		case a.failed():
			return Ended, shown{a.fault}
		case next == goHome:
			return Ended, nil
		}
		a = nil
		if next == goDone {
			more = false
		}
		if !l.halt.stopped() && next != goDone {
			if l.waiting, err = l.h.steer(ctx); err != nil {
				return Ended, err
			}
		}
		if !more && len(l.waiting) == 0 {
			l.enter(phaseDone)
			if err = l.halt.err(); err != nil {
				return Ended, err
			}
			var verdict Verdict
			if l.waiting, verdict, err = l.h.done(ctx, next == goAgain); err != nil || verdict != Continue {
				return verdict, err
			}
		}
	}
}

// begin is step 1 and the first half of step 2: the turn begins with the messages that wait.
func (l *loop) begin(ctx context.Context) error {
	l.enter(phaseCheck)
	first := l.first
	l.first = false
	if first {
		l.startTurn()
		opening, err := l.h.opening(ctx)
		if err != nil {
			return err
		}
		if len(opening) > 0 {
			if err := l.add(ctx, opening); err != nil {
				return err
			}
		}
	}
	messages := l.waiting
	l.waiting = nil
	if !l.halt.stopped() {
		var err error
		if messages, err = l.h.check(ctx, first, messages); err != nil && !l.halt.stopped() {
			return err
		}
	}
	if !first {
		l.startTurn()
	}
	if err := l.add(ctx, messages); err != nil {
		return err
	}
	l.enter(phaseBuild)
	if l.halt.stopped() {
		return nil
	}
	messages, err := l.h.build(ctx)
	switch {
	case l.halt.stopped():
		return nil
	case err != nil:
		return err
	}
	return l.add(ctx, messages)
}

func (l *loop) startTurn() {
	l.turn = max(l.turn, l.used) + 1
	l.inTurn = true
	l.emit(Event{Kind: EventTurnStart})
}

func (l *loop) endTurn(answer string, calls []string) {
	if l.inTurn {
		l.emit(Event{Kind: EventTurnEnd, Message: answer, Calls: calls})
	}
	l.inTurn = false
}

func (l *loop) add(ctx context.Context, messages []message) error {
	messages, err := l.h.add(ctx, messages)
	if err != nil {
		return err
	}
	for i := range messages {
		m := &messages[i]
		l.emit(Event{Kind: EventMessageStart, Message: m.id, Block: &m.block})
		l.kept(Event{Message: m.id, Block: &m.block})
	}
	return nil
}

// kept ends a message.
func (l *loop) kept(e Event) {
	l.mine = append(l.mine, e.Message)
	e.Kind = EventMessageEnd
	l.emit(e)
}

// shown marks a failure that the events already told: the answer itself holds it.
type shown struct{ error }

// Unwrap returns the failure.
func (s shown) Unwrap() error { return s.error }

// broke tells the events that the run failed: with an empty answer that holds the error, as if the model had failed
// (DV-10). A run that parks, stops or reaches a limit did not fail.
func (l *loop) broke(err error) {
	_, end := errors.AsType[*ending](err)
	_, told := errors.AsType[shown](err)
	switch {
	case told:
		return
	case end, errors.Is(err, ErrStopped):
		l.endTurn("", nil)
		return
	}
	id := fmt.Sprintf("failed-%d", l.turn)
	block := dialect.Block{Kind: dialect.BlockAnswer, Parts: []dialect.AnswerPart{{Kind: dialect.AnswerText}}}
	l.emit(Event{Kind: EventMessageStart, Message: id})
	l.kept(Event{Message: id, Block: &block, Stop: dialect.StopFailed, Err: err.Error()})
	l.inTurn = true // a failure between two turns belongs to the one before
	l.endTurn(id, nil)
}

// ask is steps 3 and 4: one whole answer, or none when the run was stopped.
func (l *loop) ask(ctx context.Context) (*answer, error) {
	refused, before := 0, l.compactions // refused counts the times that the conversation was too long
	l.passed = nil
	for try := 0; ; try++ {
		if err := l.halt.err(); err != nil {
			if errors.Is(err, ErrLost) {
				return nil, err
			}
			a := &answer{id: l.h.unasked(ctx)} // the turn began and asks nobody (DV-02)
			l.close(a, dialect.StopCancelled, err)
			return a, nil
		}
		l.enter(phaseSend)
		r, err := l.h.send(l.halt.work, try)
		a := &answer{id: r.id, author: r.author, left: r.left, sent: r.sent}
		if err == nil {
			l.enter(phaseRead)
			l.read(a, r)
			switch {
			case a.fault == nil && l.h.overflowed(a):
				a.fault = port.ErrTooLong{Started: true}
				err = a.fault
			case a.fault != nil && a.begun && isA[port.ErrRenewed](a.fault): // no second request under a renewed credential
				a.fault = port.ErrAuthFailed{Started: true}
			case a.fault != nil && (!a.begun || !errors.Is(a.fault, errAnswerSize)): // an answer too large would be so again
				err = a.fault
			}
		}
		if why := l.halt.err(); why != nil {
			if errors.Is(why, ErrLost) {
				return nil, why
			}
			l.close(a, dialect.StopCancelled, why)
			return a, nil
		}
		if err == nil {
			l.finish(a)
			return a, nil
		}
		if isEnding(err) { // the model was not asked: the run may not act any more
			return nil, err
		}

		tooLong := isTooLong(err)
		again := !tooLong || l.compactions == before // after a compaction nothing can make it shorter
		if tooLong && again {
			if refused++; refused > tooLongAsks {
				if failure := l.withdraw(a, r, err); failure != nil {
					return nil, failure
				}
				return nil, l.stillTooLong()
			}
		}
		if again {
			var failure error
			keep := func() error { return l.withdraw(a, r, err) }
			if again, failure = l.h.again(ctx, err, try+1, keep); failure != nil {
				// The tries are over, the run parks or a person stopped it in a wait: a broken answer goes with it.
				if written := l.withdraw(a, r, err); written != nil {
					return nil, written
				}
				if l.halt.why() != notHalted {
					continue
				}
				return nil, failure
			}
		}
		switch {
		case again:
			if failure := l.withdraw(a, r, err); failure != nil {
				return nil, failure
			}
		case r.stream == nil: // it never came to an answer
			return nil, err
		default:
			l.finish(a)
			return a, nil
		}
	}
}

// withdraw takes back an answer that had begun and is thrown away: its message ends with StopWindow and the fault, which
// tells whoever showed its text that the text does not count. No call of it runs and no later request holds it (FG31).
// What it used is handed to the host, with the count of record or, when the stream did not end, with what the provider
// said inside it; it is no turn. The next try says by its number that it is a repeat. Without a begun answer it does
// nothing, except after a silence: the host is told of that too, without a message and without a count, because the
// silences of a step are counted from what it writes. An answer is withdrawn once. An error means that it was not written.
func (l *loop) withdraw(a *answer, r reply, why error) error {
	if a.gone || !a.begun && !errors.Is(why, errSilent) {
		return nil
	}
	a.gone = true
	if !a.begun {
		a.fault = why
		return l.h.withdrawn(a)
	}
	a.count(r.stream) // an answer that began has a stream
	l.close(a, dialect.StopWindow, why)
	return l.h.withdrawn(a)
}

// finish ends the message of an answer that the turn goes on with.
func (l *loop) finish(a *answer) {
	stop, fault := a.stop, a.fault
	switch {
	case fault == nil:
		stop, fault = a.settle()
	case stop != dialect.StopCancelled:
		stop = dialect.StopFailed
	}
	l.close(a, stop, fault)
}

// close ends the message of an answer, whole or not.
func (l *loop) close(a *answer, stop dialect.StopReason, fault error) {
	a.stop, a.fault = stop, fault
	l.begun(a)
	e := Event{Message: a.id, Block: a.block(), Stop: stop}
	if fault != nil {
		e.Err = fault.Error()
	}
	l.kept(e)
}

func (l *loop) begun(a *answer) {
	if !a.begun {
		l.emit(Event{Kind: EventMessageStart, Message: a.id, LeftOut: a.left})
	}
	a.begun = true
}

// isTooLong reports whether a model step failed because the conversation does not fit the model (FG26, GR645).
func isTooLong(err error) bool {
	if _, ok := errors.AsType[port.ErrTooLong](err); ok {
		return true
	}
	broken, ok := errors.AsType[*dialect.StreamError](err)
	return ok && broken.Fault == dialect.FaultTooLong
}
