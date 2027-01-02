package engine

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/toolcall"
)

// errToolSilent means that a tool did not answer within its time limit and the margin of the engine. What became of a
// change is then asked from its owner, as after every lost answer (FG59).
var errToolSilent = errors.New("engine: the tool did not answer in time")

// callResult is the result of one call as it goes into the journal and to the model.
type callResult struct {
	port.ToolCall
	plan    toolcall.Planned // zero for a call that failed in planning, or that was never planned
	result  port.ToolResult
	reused  bool
	sent    bool // the call reached its tool
	aborted bool // the engine wrote the result, because a stop left the call without one
	settled bool // toolcall wrote what became of the call into its row
	took    time.Duration
}

// call is one call of the answer on its way.
type call struct {
	port.ToolCall
	plan    toolcall.Planned
	planned bool

	started bool // the start event is out
	allowed bool // the checks let it start
	sent    bool // it was handed to its tool
	running bool // its progress counts
	ended   bool // the end event is out
	ran     bool // its tool answered in time
	shown   bool // the events have its result
	written bool // the journal has its result
	reused  bool
	aborted bool
	settled bool // as in callResult
	took    time.Duration
	details []byte           // of the refusal of the call (Refusal), which the written result keeps
	told    *port.ToolResult // the result as the end event told it
	final   *port.ToolResult // the result as the model gets it
}

func (c *call) changes() bool { return c.planned && c.plan.Plan.Effect.Changes() }

// alone reports whether the call is a group of its own, as toolcall groups them.
func (c *call) alone() bool { return c.changes() || c.planned && c.plan.Plan.Script }

// batch is the calls of one answer. toolcall.Run plans them and decides which of them run when (DV-01); the batch stands
// between it and the tools. It tells the events in the order of the scenarios, gives a running tool up two seconds after
// a stop (DV-02), and gives every call one result.
type batch struct {
	door *commandDoor // of the command that runs now, guarded by mu
	// fault ends the run. The task of the run sets it, and noRoom does under mu, also from the task of a reading call; the
	// task of the run reads it after the calls have ended.
	fault error

	l     *loop
	a     *answer
	calls []*call

	ctx    context.Context // of toolcall.Run: it ends with a loss, or when the grace after a stop is over
	cancel context.CancelFunc

	mu     sync.Mutex // guards what follows and the fields of the calls; never held while an event or a port is called
	limits map[string]port.ToolLimit
	waits  []core.Queue // of the calls that run
	over   bool         // nobody waits for a tool any more
}

// origin says who asked for the calls of the answer. It is what Answer.host_move keeps, so a copy that takes the run over
// says the same.
func (a *answer) origin() port.CallOrigin {
	if a.host != 0 {
		return port.OriginHost
	}
	return port.OriginEngineLoop
}

// runCalls is steps 5 to 7: it writes the answer, runs its calls and writes their results. more says that the model has
// to be asked again.
func (l *loop) runCalls(ctx context.Context, a *answer) (more bool, err error) {
	b := &batch{l: l, a: a}
	number := uint16(0)
	for _, p := range a.parts {
		if p.Kind != dialect.AnswerToolCall {
			continue
		}
		if number++; a.have[number] {
			more = true
			continue
		}
		c := port.ToolCall{
			Number: number, ProviderID: p.CallID, Tool: p.Tool, Arguments: p.Arguments, Origin: a.origin(),
		}
		b.calls = append(b.calls, &call{ToolCall: c})
	}
	l.enter(phaseAnswer)
	var after error // what ends the run once the results are written
	switch {
	case len(b.calls) == 0, a.cut(), l.halt.stopped():
		if err := l.h.record(ctx, a, nil); err != nil {
			return false, err
		}
		rest := aborted
		if a.cut() {
			rest = skipped
		}
		b.tell(rest)
	default:
		after, err = b.run(ctx)
		if errors.Is(err, ErrLost) || err != nil && !a.recorded {
			return false, err
		}
		if err != nil { // the results that are there are kept; when the run parks, the other calls run later
			after = err
			// A call that the journal did not take has no result: it runs when the run goes on. A script is then replayed,
			// and the model is never told that a call was aborted whose changes may be made.
			if isEnding(err) || errors.Is(err, errJournal) {
				b.tell(nil)
			} else {
				b.tell(aborted)
			}
		}
	}
	if l.phase() != phaseResults {
		l.enter(phaseResults)
	}
	// What else ends the run goes before the wait for a sub-job: the run that goes on looks at its sub-jobs again.
	if err := l.h.results(ctx, a, b.results()); err != nil && (after == nil || !waitsForSubJobs(err)) {
		return false, err
	}
	if after != nil {
		return false, after
	}
	for _, c := range b.calls {
		more = more || !c.final.EndRun
	}
	return more || a.cut() && a.halves > 0, nil
}

func isEnding(err error) bool {
	_, ok := errors.AsType[*ending](err)
	return ok
}

// run runs the calls. after ends the run once the results that are there have been written.
func (b *batch) run(ctx context.Context) (after, err error) {
	l := b.l
	b.ctx, b.cancel = context.WithCancel(l.halt.write)
	defer b.cancel()
	l.running.Store(b)
	defer l.running.Store(nil)
	defer l.halt.on(func(why halted) {
		if why == byStop {
			l.rt.After(l.grace, b.giveUp)
			return
		}
		b.giveUp()
	})()
	for {
		given := b.pending()
		out, err := l.tools.Run(b.ctx, l.rc, l.fence, l.turn, given, l.earlier)
		b.take(out)
		switch {
		case l.halt.lost(), errors.Is(err, ErrLost), err == nil && out.Verdict == toolcall.Fenced:
			return nil, ErrLost
		case l.halt.stopped(): // whatever the verdict: nothing goes on after a stop
			if err := l.h.record(ctx, b.a, nil); err != nil {
				return nil, err
			}
			b.tell(aborted)
			return nil, nil
		case b.fault != nil && isEnding(b.fault): // of a call of the code of a command (scriptCalled), or noRoom
			if e, ok := errors.AsType[*ending](b.fault); ok && e.note == NoteNoRoomForSandbox {
				if h, ok := l.h.(interface{ roomDue() time.Time }); ok {
					e.due = h.roomDue() // here, on the task of the run, which reads the journal
				}
			}
			b.tell(nil)
			return b.fault, nil
		case b.fault != nil:
			return nil, b.fault
		case err != nil:
			return nil, err
		}
		switch about := given[out.At]; out.Verdict {
		case toolcall.Continue:
			b.tell(nil)
			return nil, nil
		case toolcall.RepeatStop:
			b.tell(aborted)
			return &ending{limit: LimitRepeat}, nil
		case toolcall.UnknownChange:
			b.tell(nil)
			return parks(core.ParkChangeUnknown, "nobody can say whether the change by "+about.Tool+" was made"), nil
		case toolcall.NeedApproval:
			b.tell(nil)
			asks := b.number(about.Number)
			// The results so far are safe before the run waits: it may lose its place in the meantime.
			l.enter(phaseResults)
			if err := l.h.results(ctx, b.a, b.results()); err != nil && !waitsForSubJobs(err) {
				return nil, err // the wait for a sub-job comes when the calls of the turn have run
			}
			waiting := asks.plan
			waiting.Plan.Approval = out.Need // a rule of the engine can have added a person to what the plan says (U18)
			err := l.h.approve(ctx, waiting, out.Earlier, out.Payment)
			if l.halt.stopped() {
				b.tell(aborted)
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			l.tools.Approve(asks.plan.Plan.Digest)
			l.enter(phaseAnswer)
		default:
			return nil, errors.New("engine: an unknown verdict: " + out.Verdict.String())
		}
	}
}

// pending returns the calls without a result, in order.
func (b *batch) pending() []port.ToolCall {
	var out []port.ToolCall
	for _, c := range b.calls {
		if c.final == nil {
			out = append(out, c.ToolCall)
		}
	}
	return out
}

func (b *batch) number(n uint16) *call {
	for _, c := range b.calls {
		if c.Number == n {
			return c
		}
	}
	return nil
}

// take notes the results that toolcall.Run returned. They are what the model gets: cut, and with the texts of the engine.
// A tool that gave up because of a stop has none: the text that its service failed would mislead the model (DV-02).
func (b *batch) take(out toolcall.Outcome) {
	stopped := b.l.halt.stopped()
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range out.Results {
		r := &out.Results[i]
		c := b.number(r.Call.Number)
		switch {
		case c == nil || c.final != nil:
		case stopped && c.sent && !c.ran && r.Result.Status == port.ToolError:
			c.settled = true
		default:
			c.final, c.reused = &r.Result, r.Reused
			if c.details != nil {
				c.final.Details = c.details
			}
		}
	}
}

// results returns the results that the journal does not have yet.
func (b *batch) results() []callResult {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []callResult
	for _, c := range b.calls {
		if c.final == nil || c.written {
			continue
		}
		c.written = true
		out = append(out, callResult{
			ToolCall: c.ToolCall, plan: c.plan, result: *c.final, reused: c.reused, sent: c.sent, aborted: c.aborted,
			settled: c.settled, took: c.took,
		})
	}
	return out
}

// aborted is the result of a call that a stop left without one (DV-02).
func aborted(*call) *port.ToolResult { return errorResult(texts.Get("loop/aborted.txt")) }

// skipped is the result of a call of an answer that a limit cut (GR670).
func skipped(c *call) *port.ToolResult {
	return errorResult(strings.ReplaceAll(texts.Get("loop/output_limit_skipped.txt"), "{{name}}", c.Tool))
}

func errorResult(text string) *port.ToolResult {
	return &port.ToolResult{Status: port.ToolError, Body: []byte(text), Label: port.LabelInside}
}

// tell ends the calls towards the events, group by group: first the calls that were never let through, then those that
// were, then the results in call order. rest gives a result to a call that has none; without it such a call stays open.
func (b *batch) tell(rest func(*call) *port.ToolResult) {
	inOrder := rest != nil && b.a.cut() // nothing runs, so each call is told whole before the next one
	for from := 0; from < len(b.calls); {
		to := from + 1
		for !inOrder && !b.calls[from].alone() && to < len(b.calls) && !b.calls[to].alone() {
			to++
		}
		group := b.calls[from:to]
		if rest != nil {
			b.mu.Lock()
			for _, c := range group {
				if c.final == nil {
					c.final, c.aborted = rest(c), !b.a.cut()
				}
			}
			b.mu.Unlock()
		}
		for _, wasAllowed := range []bool{false, true} {
			for _, c := range group {
				if c.allowed == wasAllowed && c.final != nil {
					b.start(c)
					b.end(c, c.final)
				}
			}
		}
		b.show(to)
		from = to
	}
}

// show tells the results of the calls before upTo, in call order, as far as they are known.
func (b *batch) show(upTo int) {
	for _, c := range b.calls[:upTo] {
		b.mu.Lock()
		r := c.final
		if r == nil {
			r = c.told
		}
		skip := c.shown
		c.shown = c.shown || r != nil
		b.mu.Unlock()
		if skip {
			continue
		}
		if r == nil {
			return
		}
		block := dialect.Block{Kind: dialect.BlockResults, Results: []dialect.CallResult{resultBlock(c.ToolCall, *r)}}
		e := Event{
			Message: "r:" + c.ProviderID, Block: &block, Call: c.ProviderID, Tool: c.Tool, Failed: r.Status == port.ToolError,
			EndRun: r.EndRun, Details: r.Details, Took: c.took, Ran: c.ran,
		}
		start := e
		start.Kind = EventMessageStart
		b.l.emit(start)
		b.l.kept(e)
	}
}

// resultBlock is a result as the model reads it.
func resultBlock(c port.ToolCall, r port.ToolResult) dialect.CallResult {
	out := dialect.CallResult{CallID: c.ProviderID, Tool: c.Tool, Failed: r.Status == port.ToolError}
	if len(r.Content) > 0 {
		out.Content = r.Content
	} else {
		out.Body = r.Body
	}
	return out
}

func (b *batch) start(c *call) {
	b.mu.Lock()
	skip := c.started
	c.started = true
	b.mu.Unlock()
	if !skip {
		b.l.emit(Event{Kind: EventToolStart, Call: c.ProviderID, Tool: c.Tool, Arguments: c.Arguments})
	}
}

// end tells the end of a call.
func (b *batch) end(c *call, r *port.ToolResult) {
	b.mu.Lock()
	skip := c.ended
	if !skip {
		c.ended, c.told = true, r
	}
	b.mu.Unlock()
	if !skip {
		b.l.emit(Event{
			Kind: EventToolEnd, Call: c.ProviderID, Tool: c.Tool, Failed: r.Status == port.ToolError, EndRun: r.EndRun,
			Details: r.Details, Took: c.took, Ran: c.ran,
		})
	}
}

// bind connects the calls of the run with its loop. tools and exec are the owners of the tools and the sandbox.
func (l *loop) bind(d toolcall.Deps, tools port.ToolGateway) {
	d.RT, d.Tools = l.rt, gateway{ToolGateway: tools, l: l}
	if exec := d.SandboxExec; exec != nil {
		d.SandboxExec = func(ctx context.Context, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
			return l.execute(p, key, func(ctx context.Context) (port.ToolResult, error) { return exec(ctx, p, key) })
		}
	}
	d.Stopped = l.halt.stopped
	d.WriteAnswer = l.planned
	d.Check = l.allow
	d.Start = func(context.Context, toolcall.Planned) error { return l.h.granted() }
	l.tools = &d
}

// planned is journal write 1. It gets the plans of the calls that have one, before any call starts.
func (l *loop) planned(ctx context.Context, keyed []toolcall.Planned) error {
	b := l.running.Load()
	b.mu.Lock()
	for _, p := range keyed {
		if c := b.number(p.Call.Number); c != nil {
			c.plan, c.planned = p, true
		}
	}
	b.mu.Unlock()
	return l.h.record(ctx, b.a, keyed)
}

// allow is asked for each planned call when the turn of its group has come (GR615).
func (l *loop) allow(_ context.Context, p toolcall.Planned) (refusal string, endRun bool, err error) {
	// What a call of the code of a command found to end the run holds for the calls behind that command.
	if b := l.running.Load(); b != nil && b.fault != nil {
		return "", false, b.fault
	}
	if l.phase() == phaseAnswer {
		l.enter(phaseTools)
	}
	b := l.running.Load()
	at := 0
	for b.calls[at].Number != p.Call.Number {
		at++
	}
	c := b.calls[at]
	from := at // the first call of its group
	for !c.alone() && from > 0 && !b.calls[from-1].alone() {
		from--
	}
	b.show(from)
	for _, earlier := range b.calls[:at] {
		b.failedInPlanning(earlier)
	}
	b.start(c)
	refused, err := l.h.before(l.halt.work, p)
	switch why := l.halt.why(); {
	case why == byLoss:
		return "", false, ErrLost
	case why == byStop:
		return "", false, nil // toolcall looks at the stop next, and the stop wins (GR664)
	case errors.Is(err, ErrLost), isEnding(err):
		return "", false, err
	case err != nil:
		refused = &Refusal{Text: err.Error()}
	case refused == nil:
		b.mu.Lock()
		c.allowed = true
		b.mu.Unlock()
		return "", false, nil
	}
	text := refused.Text
	if text == "" {
		text = texts.Get("loop/blocked.txt")
	}
	if refused.Declined {
		return text, refused.EndRun, toolcall.ErrDeclined // toolcall knows the final text, and tell ends the call with it
	}
	r := errorResult(text)
	r.EndRun, r.Details = refused.EndRun, refused.details
	b.mu.Lock()
	c.details = refused.details // toolcall builds the result that is written from the text alone (take)
	b.mu.Unlock()
	b.end(c, r)
	return text, refused.EndRun, nil
}

// failedInPlanning tells the start and the end of a call that has no plan. Its result is known when toolcall.Run returns.
func (b *batch) failedInPlanning(c *call) {
	b.mu.Lock()
	skip := c.planned || c.ended
	c.started, c.ended = c.started || !skip, c.ended || !skip
	b.mu.Unlock()
	if skip {
		return
	}
	b.l.emit(Event{Kind: EventToolStart, Call: c.ProviderID, Tool: c.Tool, Arguments: c.Arguments})
	b.l.emit(Event{Kind: EventToolEnd, Call: c.ProviderID, Tool: c.Tool, Failed: true})
}

// gateway is the gateway of the run's tools with the loop around each call.
type gateway struct {
	port.ToolGateway
	l *loop
}

// Catalogue implements port.ToolGateway. The time limits of the tools are kept for the calls of the answer.
func (g gateway) Catalogue(ctx context.Context, m port.ManifestRef) (port.ToolCatalogue, error) {
	catalogue, err := g.ToolGateway.Catalogue(ctx, m)
	if b := g.l.running.Load(); err == nil && b != nil {
		b.mu.Lock()
		b.limits = catalogue.Limits
		b.mu.Unlock()
	}
	return catalogue, err
}

// Execute implements port.ToolGateway.
func (g gateway) Execute(_ context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	return g.l.execute(p, key, func(ctx context.Context) (port.ToolResult, error) {
		return g.ToolGateway.Execute(ctx, rc, p, key)
	})
}

// toolAnswer is what a tool answered.
type toolAnswer struct {
	result port.ToolResult
	err    error
}

// execute runs a call for toolcall. The task may be one of toolcall, so a panic must not leave it.
func (l *loop) execute(p port.ToolPlan, key core.ToolKey, do func(context.Context) (port.ToolResult, error)) (r port.ToolResult, err error) {
	err = l.guarded(func() (err error) {
		r, err = l.hand(p, key, do)
		return err
	})
	return r, err
}

// hand hands a call to its tool and waits: for the answer, for the time limit, or for the end of the grace after a
// stop. The tool runs in a task of its own, because one that ignores the end of its context must not hold the run. What
// it says after that is dropped.
func (l *loop) hand(p port.ToolPlan, key core.ToolKey, do func(context.Context) (port.ToolResult, error)) (port.ToolResult, error) {
	b := l.running.Load()
	at := 0
	for b.calls[at].Number != key.Call {
		at++
	}
	c := b.calls[at]
	for i := at + 1; !c.alone() && i < len(b.calls) && !b.calls[i].alone(); i++ {
		b.failedInPlanning(b.calls[i])
	}

	answers, ok := b.waiter()
	if !ok {
		return port.ToolResult{}, context.Canceled
	}
	b.mu.Lock()
	c.sent, c.running = true, true
	limit := time.Duration(-1)
	if own := b.limits[p.Tool].Timeout; own > 0 {
		limit = own + l.margin
	}
	b.mu.Unlock()

	l.h.starting(c.plan)
	begun := l.rt.Steady()
	// What a call of a sandbox waits because a machine was lost, or for room, is not the tool's time (FG38, FG39).
	var lost func() time.Duration
	if h, ok := l.h.(interface {
		lossTime() time.Duration
		roomTime() time.Duration
	}); ok && p.Sandbox {
		since, room := h.lossTime(), h.roomTime()
		lost = func() time.Duration {
			return min(h.lossTime()-since, lossAllowed) + min(h.roomTime()-room, roomAllowed)
		}
	}
	spent := func() time.Duration {
		took := l.rt.Steady() - begun
		if lost != nil {
			took -= lost()
		}
		return took
	}
	// A command that changes something runs alone, on the task of the run, which can so serve the calls of its code.
	var rang func()
	if p.Sandbox && p.Effect.Changes() {
		door := b.open(key, answers)
		defer b.shut(door)
		rang = func() {
			l.serve(b, door, func() bool { return limit >= 0 && spent() >= limit })
		}
	}
	v, inTime := l.await(answers, limit, do, rang, lost)
	took := l.rt.Steady() - begun
	b.mu.Lock()
	c.running, c.took = false, took
	b.mu.Unlock()

	r, ran, err := l.outcome(c.plan, limit, took, v, inTime)
	if ran {
		b.mu.Lock()
		c.ran = true
		b.mu.Unlock()
		b.end(c, &r)
	}
	return r, err
}

// outcome makes of what await returned the result of a call. ran means that the tool answered in time with a result, which
// the hook of the host has seen.
func (l *loop) outcome(
	p toolcall.Planned, limit, took time.Duration, v any, inTime bool,
) (r port.ToolResult, ran bool, err error) {
	answer, answered := v.(toolAnswer)
	switch {
	case !inTime && !p.Plan.Effect.Changes():
		text := strings.ReplaceAll(texts.Get("engine/tool_timeout.txt"), "{{timeout_seconds}}",
			strconv.FormatInt(int64(limit/time.Second), 10))
		answer = toolAnswer{result: *errorResult(text)}
	case !inTime:
		return r, false, errToolSilent
	case !answered:
		return r, false, context.Canceled
	case answer.err != nil:
		return r, false, answer.err
	}
	r = answer.result
	if !r.Status.Answered() {
		return r, false, nil // toolcall finds out what became of the call
	}
	changed, err := l.after(p, r, took)
	if err != nil {
		failed := errorResult(err.Error())
		failed.Label, failed.Private, failed.Hosts, failed.WaitFor = r.Label, r.Private, r.Hosts, r.WaitFor
		changed = *failed
	}
	return changed, true, nil
}

// waiter returns the queue on which the answer of one tool is awaited. giveUp ends the wait on it. ok is false when
// nobody waits for a tool any more.
func (b *batch) waiter() (answers core.Queue, ok bool) {
	answers = b.l.rt.NewQueue(3) // the answer, the end of the wait, and one ring of a door
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.over {
		return nil, false
	}
	b.waits = append(b.waits, answers)
	return answers, true
}

// await runs a call to a tool in a task of its own and waits for what comes first: the answer, the time limit, or nil from
// giveUp. A limit below zero is none. rang answers the door of a command when it rings; it is nil for a call without one.
// lost, which may be nil, is the time of the call that its limit does not count.
func (l *loop) await(
	answers core.Queue, limit time.Duration, do func(context.Context) (port.ToolResult, error), rang func(),
	lost func() time.Duration,
) (any, bool) {
	ctx, cancel := context.WithCancel(l.halt.work)
	defer cancel()
	begun := l.rt.Steady()
	l.rt.Go("engine/tool", func() {
		var answer toolAnswer
		answer.err = guarded(func() (err error) {
			answer.result, err = do(ctx)
			return err
		})
		answers.Put(answer)
	})
	remaining := func() time.Duration {
		left := limit - (l.rt.Steady() - begun)
		if lost != nil {
			left += lost()
		}
		return max(left, 0)
	}
	for left := limit; ; {
		v, ok := answers.Take(left)
		switch _, bell := v.(doorBell); {
		case bell:
			rang()
		case ok || limit < 0 || remaining() == 0:
			return v, ok
		}
		if limit >= 0 {
			left = remaining()
		}
	}
}

// after asks the host about a result. The task is one of toolcall, so a panic must not leave it.
func (l *loop) after(p toolcall.Planned, r port.ToolResult, took time.Duration) (changed port.ToolResult, err error) {
	err = l.guarded(func() (err error) {
		changed, err = l.h.after(l.halt.work, p, r, took)
		return err
	})
	return changed, err
}

// fault is a panic that was caught: a fault of the engine, of a hook or of a port. It ends what it happened in, and never
// the process (DV-10).
type fault struct {
	value any
	stack []byte
}

func (f *fault) Error() string { return fmt.Sprintf("engine: panic: %v", f.value) }

func guarded(fn func() error) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = &fault{value: value, stack: debug.Stack()}
		}
	}()
	return fn()
}

// guarded is guarded for what the loop does in a task of toolcall.
func (l *loop) guarded(fn func() error) error {
	err := guarded(fn)
	if l.caught != nil {
		l.caught(err)
	}
	return err
}

// giveUp ends the wait for every tool that still runs.
func (b *batch) giveUp() {
	b.mu.Lock()
	b.over = true
	waits := b.waits
	b.waits = nil
	b.mu.Unlock()
	b.cancel()
	for _, q := range waits {
		q.Put(nil)
	}
}

// progress tells how far a call is, while it runs (DV-11).
func (l *loop) progress(call uint16, text []byte) {
	b := l.running.Load()
	if b == nil {
		return
	}
	b.mu.Lock()
	c := b.number(call)
	runs := c != nil && c.running
	b.mu.Unlock()
	if runs {
		l.emit(Event{Kind: EventToolUpdate, Call: c.ProviderID, Tool: c.Tool, Text: text})
	}
}
