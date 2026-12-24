package external

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veyraco/fingers/conformance/kits"
	"github.com/veyraco/fingers/core"
	enginev1 "github.com/veyraco/fingers/gen/veyra/fingers/engine/v1"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// worker is a small worker that keeps the contract, for any number of runs. The loop is its own: ask the model, make the calls,
// go on. With a fault it breaks one rule.
type worker struct {
	rt     core.Runtime
	engine Engine
	model  Model
	giveUp time.Duration
	style  style
	fault  string

	mu      sync.Mutex // never held while something waits
	loops   map[ref]*loop
	firsts  map[ref]string // the first start of each run
	stopped map[ref]string // the latest start that was stopped
	loses   map[ref]bool   // the next batch gets lost
	forgot  bool           // the memory was lost
}

// style is what the contract leaves open.
type style struct {
	oneByOne  bool // makes one call after another
	mirrors   int  // when it sends its batches
	saysNone  bool // knows after a restart that no loop runs
	endsQuiet bool // sends no report after Stop
	strict    bool // gives an error for a Stop of a start that does not run
	resends   bool // keeps its batches, and goes on behind the last stored one when the engine has not stored them all
}

const (
	atOnce    = iota // when a turn begins, and after each result
	eachTurn         // at the end of a turn
	beforeEnd        // once
)

// The faults of a worker.
const (
	noStart        = "sends requests without the id of the start"
	firstStart     = "names the first start in every request"
	wrongOrigin    = "says that its calls come from the engine's own loop"
	wrongRun       = "sends its requests for another run"
	countsCalls    = "numbers the calls of each loop from 1"
	noIDs          = "sends a call without an id"
	sameIDs        = "gives the calls of a turn one id"
	notJSON        = "sends arguments that are not JSON"
	otherArguments = "changes the arguments of a call"
	newIDs         = "repeats a call under a new id"
	takesSilence   = "takes a missing answer for the result of a call"
	forgetsResult  = "goes on without the results of its calls"
	losesBatch     = "does not repeat a batch without an answer"
	growsBatch     = "adds entries to a batch that it repeats"
	losesEnd       = "does not repeat the report of the end"
	changesEnd     = "says something else when it repeats the report of the end"
	endsAtNoLoop   = "takes ErrNoLoop for the end of the loop"
	endsAtLost     = "takes ErrLost for the end of the loop"
	givesUpSoon    = "gives a loop up after a fifteenth of the time"
	neverGivesUp   = "never gives a loop up"
	keepsBatch     = "repeats a batch without an answer for ever"
	noReport       = "does not report its end"
	noOutcome      = "does not say how it ended"
	reportsGivenUp = "reports the end of a loop that it gave up"
	repeatsStopped = "repeats a call after Stop"
	ignoresOld     = "goes on after ErrOldStart"
	reportsOld     = "reports the end after ErrOldStart"
	leavesOthers   = "leaves its other requests waiting after ErrOldStart"
	manyBatches    = "sends a batch before the one in front of it has its answer"
	namesNoCalls   = "does not name the calls that run beside a batch"
	namesOnce      = "names a call that runs only in the first batch beside it"
	hidesResult    = "does not say that a batch leaves a result out"
	noNumbers      = "does not number its batches"
	countsBatches  = "numbers the batches of each loop from 1"
	forgetsSession = "starts every loop with an empty session"
	hidesLoss      = "does not say that it lost a batch"
	saysLossOnce   = "says only once that it lost a batch"
	ignoresLoss    = "goes on behind a batch that was not stored"
	repeatsGap     = "sends a batch behind a gap again, and not the one that is missing"
	keepsNames     = "sends a missing batch again and does not name the calls whose results came since"
	alwaysLost     = "says of every batch that one before it was lost"
	ignoresStop    = "goes on after an answer that says stop"
	leavesCalls    = "ends without waiting for the calls that it sent"
	cancelsCalls   = "gives up its other calls when an answer says stop"
	noLastBatch    = "ends without mirroring the last turn"
	saysFinished   = "says that it is finished when it was told to stop"
	endsSlowly     = "takes half a minute to end"
	losesText      = "reports its end without the last text"
	ignoresTurns   = "does not count its turns"
	startsTwice    = "starts two loops for two copies of a start"
	refusesAgain   = "refuses the start of the loop that runs"
	keepsOlder     = "lets the older loop run beside the later one"
	comparesText   = "compares the ids of starts as texts"
	startsOld      = "starts an older start"
	startsOver     = "starts a loop again that has ended"
	forgetsStop    = "starts a loop that was stopped before it came"
	stopsAny       = "stops whatever runs"
	stopsAllRuns   = "stops the loops of all runs with this id"
	stopFails      = "gives an error for every Stop"
	ignoresHalt    = "does nothing at Stop"
	overTooSoon    = "says that nothing runs before the end was acknowledged"
	neverOver      = "says that a loop runs that is over"
	invents        = "says that a loop runs that never started"
	losesLoops     = "says that nothing runs when it lost its memory, and its loop goes on"
	deadLoops      = "says that a loop runs that died with its memory"
	otherModel     = "asks another model"
	noPrompt       = "does not pass the prompt on"
	ownTools       = "leaves a tool of the SDK on"
	missesTool     = "does not offer the last tool of the engine"
)

func (w *worker) is(fault string) bool { return w.fault == fault }

// loop is one loop of the worker.
type loop struct {
	w   *worker
	rc  port.RunContext
	in  port.ExternalStart
	ctx context.Context // ends when the loop has to
	end context.CancelFunc

	last  context.Context // of the report of the end
	leave context.CancelFunc

	asks context.Context // of the calls; ends with ctx
	drop context.CancelFunc

	// guarded by the lock of the worker
	over  bool
	why   string        // why the loop ends without a report; empty when it gives one
	heard time.Duration // when an answer came last

	// The rest belongs to the task of the loop.
	session [][]byte
	sent    int      // so much of it was sent in batches
	open    []string // the calls whose results the session does not hold
	named   []string // the calls that a batch has named
	number  uint64   // the last batch
	made    []string // every call
	kept    map[uint64]batch
	lost    bool // a batch was lost, and none was stored since
	stop    bool
	calls   int
}

// batch is a batch that was sent, and the calls whose results it holds.
type batch struct {
	in    *enginev1.MirrorSessionRequest
	holds []string
}

func at(rc port.RunContext) ref { return ref{rc.Org, rc.Run} }

// later reports whether the start a comes after the start b.
func (w *worker) later(a, b string) bool {
	if w.is(comparesText) {
		return a > b
	}
	return port.LaterStart(a, b)
}

// Start implements port.ExternalLoop.
func (w *worker) Start(ctx context.Context, rc port.RunContext, in port.ExternalStart) error {
	for {
		wait, start, err := w.admit(rc, in)
		if err != nil || !wait && !start {
			return err
		}
		if start {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		w.rt.Sleep(10 * time.Millisecond)
	}
}

// admit decides about a start, and starts its loop when there is no other one to wait for.
func (w *worker) admit(rc port.RunContext, in port.ExternalStart) (wait, start bool, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	old := w.loops[at(rc)]
	runs := old != nil && !old.over
	switch {
	case runs && old.in.ID == in.ID:
		if w.is(refusesAgain) {
			return false, false, port.ErrOldStart
		}
		return false, false, nil
	case w.is(startsOver) && old != nil && old.in.ID == in.ID, w.is(startsOld) && old != nil && old.in.ID != in.ID:
	case old != nil && !w.later(in.ID, old.in.ID):
		return false, false, port.ErrOldStart
	case !w.is(forgetsStop) && !port.LaterStart(in.ID, w.stopped[at(rc)]):
		return false, false, port.ErrOldStart
	}
	if runs && !w.is(keepsOlder) {
		old.finish("a later start came")
		return true, false, nil
	}
	if w.is(startsTwice) {
		w.mu.Unlock()
		w.rt.Sleep(10 * time.Millisecond)
		w.mu.Lock()
	}
	l := &loop{w: w, rc: rc, in: in, session: slices.Clone(in.Resume), number: in.Sequence, heard: w.rt.Steady(), kept: map[uint64]batch{}}
	l.ctx, l.end = context.WithCancel(context.Background())
	l.last, l.leave = context.WithCancel(context.Background())
	l.asks, l.drop = context.WithCancel(l.ctx)
	if w.is(forgetsSession) {
		l.session = nil
	}
	if w.is(countsBatches) {
		l.number = 0
	}
	l.sent = len(l.session)
	if !w.is(noPrompt) {
		l.session = append(l.session, in.Prompt)
	}
	w.loops[at(rc)] = l
	if w.firsts[at(rc)] == "" {
		w.firsts[at(rc)] = in.ID
	}
	w.rt.Go("loop", l.run)
	return false, true, nil
}

// Stop implements port.ExternalLoop.
func (w *worker) Stop(_ context.Context, rc port.RunContext, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.is(stopsAllRuns) {
		for _, l := range w.loops {
			if l.in.ID == id {
				l.halt()
			}
		}
	}
	switch l := w.loops[at(rc)]; {
	case l != nil && !l.over && (l.in.ID == id || w.is(stopsAny)):
		if !w.is(ignoresHalt) {
			l.halt()
		}
	case port.LaterStart(id, w.stopped[at(rc)]):
		w.stopped[at(rc)] = id
		if w.style.strict {
			return errors.New("this start does not run")
		}
	}
	if w.is(stopFails) {
		return errors.New("this did not work")
	}
	return nil
}

// halt ends a loop, and the second time its report. The caller has the lock.
func (l *loop) halt() {
	if l.ctx.Err() != nil {
		l.leave()
	}
	if l.w.style.endsQuiet && l.why == "" {
		l.why = "it was stopped"
	}
	l.end()
}

// Running implements port.ExternalLoop.
func (w *worker) Running(_ context.Context, rc port.RunContext) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch l := w.loops[at(rc)]; {
	case l != nil && (!l.over || w.is(neverOver)):
		return l.in.ID, nil
	case l == nil && w.is(invents):
		return "1-1", nil
	case l == nil && w.forgot && !w.style.saysNone && !w.is(losesLoops):
		return "", errors.New("the memory of this worker is gone")
	}
	return "", nil
}

// restart takes the memory away. The loops die with it.
func (w *worker) restart() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.is(losesLoops) {
		for _, l := range w.loops {
			l.finish("the worker died")
			l.over = l.over || !w.is(deadLoops)
		}
	}
	if !w.is(deadLoops) {
		w.loops, w.stopped = map[ref]*loop{}, map[ref]string{}
	}
	w.forgot = true
	return nil
}

func (w *worker) lose(org core.OrgID, run core.RunID) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.loses[ref{org, run}] = true
	return nil
}

// finish ends a loop at once, without a report. The caller has the lock.
func (l *loop) finish(why string) {
	if l.why == "" {
		l.why = why
	}
	l.end()
	l.leave()
}

// ends is finish for the tasks of the loop.
func (l *loop) ends(why string) {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()
	if why == oldWhy && l.w.is(leavesOthers) { // the loop is over, and the contexts of its requests go on
		l.why = why
		return
	}
	l.finish(why)
}

const (
	oldWhy     = "its start is over"
	givenUpWhy = "nobody answers"
)

// run plays a loop and reports its end.
func (l *loop) run() {
	w := l.w
	outcome, text := l.play()
	if l.stop && w.is(endsSlowly) {
		w.rt.Sleep(30 * time.Second)
	}
	w.mu.Lock()
	why := l.why
	l.over = l.over || w.is(overTooSoon)
	w.mu.Unlock()
	last := l.last
	if why == oldWhy && w.is(reportsOld) || why == givenUpWhy && w.is(reportsGivenUp) {
		why, last = "", context.Background()
		w.rt.Sleep(2 * time.Second)
	}
	if why == "" && !w.is(noReport) {
		switch {
		case w.is(losesText):
			text = ""
		case w.is(noOutcome):
			outcome = enginev1.ExternalOutcome_EXTERNAL_OUTCOME_UNSPECIFIED
		}
		org, run := l.names()
		_ = l.repeat(last, anEnd, func(ctx context.Context, attempt int) error {
			if attempt > 1 && w.is(changesEnd) {
				text += " Once more."
			}
			_, err := w.engine.EndExternalLoop(ctx, &enginev1.EndExternalLoopRequest{
				OrganizationId: org, RunId: run, Outcome: outcome, FinalText: text, StartId: l.id(),
			})
			if w.is(losesEnd) && err != nil {
				l.ends("the report was sent")
			}
			return err
		})
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	l.over = true
}

// names returns the ids of the run as a request has them.
func (l *loop) names() (org, run []byte) {
	if l.w.is(wrongRun) {
		return l.rc.Org[:], make([]byte, 16)
	}
	return l.rc.Org[:], l.rc.Run[:]
}

// id returns the id of the start as a request has it.
func (l *loop) id() string {
	switch {
	case l.w.is(noStart):
		return ""
	case l.w.is(firstStart):
		l.w.mu.Lock()
		defer l.w.mu.Unlock()
		return l.w.firsts[at(l.rc)]
	}
	return l.in.ID
}

// repeat sends a request of one kind until it has an answer, its context ends, the start is over or nobody has answered for
// too long.
func (l *loop) repeat(ctx context.Context, what kind, request func(ctx context.Context, attempt int) error) error {
	w := l.w
	patience := w.giveUp
	switch {
	case w.is(givesUpSoon):
		patience /= 15
	case w.is(neverGivesUp), w.is(keepsBatch) && what == aBatch:
		patience = 1000 * time.Hour
	}
	for attempt := 1; ; attempt++ {
		err := request(ctx, attempt)
		if err == nil {
			w.mu.Lock()
			l.heard = w.rt.Steady()
			w.mu.Unlock()
			return nil
		}
		w.mu.Lock()
		silent := w.rt.Steady() - l.heard
		w.mu.Unlock()
		switch {
		case errors.Is(err, port.ErrOldStart) && !w.is(ignoresOld),
			errors.Is(err, ErrNoLoop) && w.is(endsAtNoLoop), errors.Is(err, ErrLost) && w.is(endsAtLost):
			l.ends(oldWhy)
			return err
		case ctx.Err() != nil:
			return err
		case silent >= patience:
			l.ends(givenUpWhy)
			return err
		}
		w.rt.Sleep(time.Second)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// play asks the model and makes its calls until the loop is over.
func (l *loop) play() (enginev1.ExternalOutcome, string) {
	w := l.w
	for turn := uint32(0); turn < l.in.MaxTurns || w.is(ignoresTurns); turn++ {
		t, err := w.model.Answer(l.ctx, l.ask())
		switch {
		case l.ctx.Err() != nil:
			return stopped, ""
		case err != nil:
			return enginev1.ExternalOutcome_EXTERNAL_OUTCOME_FAILED, err.Error()
		}
		words := t.Text
		for _, c := range t.Calls {
			words += fmt.Sprintf(" [%s calls %s %s]", c.ID, c.Tool, c.Arguments)
		}
		l.session = append(l.session, []byte(words))
		if len(t.Calls) == 0 {
			if !w.is(noLastBatch) && !l.mirror() {
				return stopped, ""
			}
			return finished, t.Text
		}
		if ok := l.makes(t.Calls); !ok || l.stop && !w.is(ignoresStop) {
			if ok && w.style.mirrors == beforeEnd {
				l.mirror()
			}
			if w.is(saysFinished) {
				return finished, "I was told to stop."
			}
			return stopped, ""
		}
	}
	if w.style.mirrors == beforeEnd {
		l.mirror()
	}
	return maxTurns, ""
}

func (l *loop) ask() Ask {
	in := Ask{
		Org: l.rc.Org, Run: l.rc.Run, Start: l.in.ID, Model: l.in.Conn.Model,
		Shown: slices.Concat(l.in.System, []byte("\n"), bytes.Join(l.session, []byte("\n"))),
	}
	for _, t := range l.in.Tools {
		in.Tools = append(in.Tools, t.Name)
	}
	switch {
	case l.w.is(otherModel):
		in.Model = "a-cheaper-one"
	case l.w.is(ownTools):
		in.Tools = append(in.Tools, "shell")
	case l.w.is(missesTool):
		in.Tools = in.Tools[:len(in.Tools)-1]
	}
	return in
}

// result is what became of one call.
type result struct {
	id   string
	body []byte
	stop bool
	err  error
}

// makes makes the calls of a turn and mirrors what comes back. It reports whether the loop can go on.
func (l *loop) makes(calls []ModelCall) bool {
	w := l.w
	results := w.rt.NewQueue(len(calls))
	var ids []string
	for _, c := range calls {
		l.calls++
		id := l.in.ID + "/" + c.ID
		switch {
		case w.is(countsCalls):
			id = strconv.Itoa(l.calls)
		case w.is(noIDs):
			id = ""
		case w.is(sameIDs):
			id = l.in.ID + "/" + calls[0].ID
		}
		ids = append(ids, id)
	}
	l.open, l.made = slices.Clone(ids), append(l.made, ids...)
	send := func(i int) { w.rt.Go("call", func() { results.Put(l.call(ids[i], calls[i])) }) }
	send(0)
	for i := 1; i < len(calls) && !w.style.oneByOne; i++ {
		send(i)
	}
	if w.style.mirrors == atOnce && !l.mirror() {
		return false
	}
	for done := 1; done <= len(calls); done++ {
		v, _ := results.Take(-1)
		got := v.(result)
		if got.err != nil {
			return false
		}
		l.stop = l.stop || got.stop
		l.open = slices.DeleteFunc(l.open, func(id string) bool { return id == got.id })
		if w.is(hidesResult) && !l.mirror() {
			return false
		}
		if !w.is(forgetsResult) {
			l.session = append(l.session, got.body)
		}
		if l.stop && (w.style.oneByOne || w.is(leavesCalls)) {
			break
		}
		if l.stop && w.is(cancelsCalls) { // l.open still names them
			l.drop()
			for ; done < len(calls); done++ {
				results.Take(-1)
			}
			w.rt.Sleep(time.Second)
			break
		}
		if done == len(calls) {
			break
		}
		if w.style.oneByOne {
			send(done)
		}
		if w.style.mirrors == atOnce && !l.mirror() {
			return false
		}
	}
	if w.style.mirrors == beforeEnd || l.stop && w.is(noLastBatch) {
		return true
	}
	return l.mirror()
}

// call makes one call.
func (l *loop) call(id string, c ModelCall) result {
	w := l.w
	out := result{id: id}
	origin := enginev1.CallOrigin_CALL_ORIGIN_SDK_LOOP
	if w.is(wrongOrigin) {
		origin = enginev1.CallOrigin_CALL_ORIGIN_ENGINE_LOOP
	}
	arguments := c.Arguments
	switch {
	case w.is(notJSON):
		arguments = []byte("{")
	case w.is(otherArguments):
		arguments = []byte("{}")
	}
	ctx := l.asks
	if w.is(repeatsStopped) {
		ctx = context.Background()
	}
	org, run := l.names()
	out.err = l.repeat(ctx, aCall, func(ctx context.Context, attempt int) error {
		if w.is(newIDs) {
			id += "+"
		}
		r, err := w.engine.ExternalToolCall(ctx, &enginev1.ExternalToolCallRequest{
			OrganizationId: org, RunId: run, Origin: origin, ExternalCallId: id, Tool: c.Tool, Arguments: arguments, StartId: l.id(),
		})
		if err != nil && ctx.Err() == nil && w.is(takesSilence) {
			out.body = []byte("The call failed: " + err.Error())
			return nil
		}
		out.body, out.stop = r.GetResult(), r.GetStop()
		return err
	})
	return out
}

// mirror sends what the session has more than the last batch. It reports whether the loop can go on.
func (l *loop) mirror() bool {
	w := l.w
	w.mu.Lock()
	loses := w.loses[at(l.rc)]
	delete(w.loses, at(l.rc))
	w.mu.Unlock()
	entries := slices.Clone(l.session[l.sent:])
	l.sent = len(l.session)
	if loses {
		l.lost = !w.is(hidesLoss)
		return true
	}
	org, run := l.names()
	in := &enginev1.MirrorSessionRequest{
		OrganizationId: org, RunId: run, Sequence: l.number + 1, Entries: entries, DroppedBefore: l.lost || w.is(alwaysLost),
		OpenCallIds: slices.Clone(l.open), StartId: l.id(),
	}
	switch {
	case w.is(noNumbers):
		in.Sequence = 0
	case w.is(namesNoCalls):
		in.OpenCallIds = nil
	case w.is(namesOnce):
		in.OpenCallIds = slices.DeleteFunc(in.OpenCallIds, func(id string) bool { return slices.Contains(l.named, id) })
		l.named = append(l.named, l.open...)
	}
	accepted := uint64(0)
	send := func(in *enginev1.MirrorSessionRequest) error {
		return l.repeat(l.ctx, aBatch, func(ctx context.Context, attempt int) error {
			if attempt > 1 && w.is(growsBatch) {
				in.Entries = append(slices.Clone(in.Entries), []byte("One more."))
			}
			r, err := w.engine.MirrorSession(ctx, in)
			accepted = r.GetAcceptedSequence()
			if err != nil && w.is(losesBatch) {
				accepted = in.Sequence
				return nil
			}
			return err
		})
	}
	if w.is(manyBatches) {
		l.number++
		w.rt.Go("batch", func() { _ = send(in) })
		return true
	}
	l.kept[in.Sequence] = batch{in, without(l.made, l.open)}
	err := send(in)
	for n := 0; n < 5 && err == nil && accepted < in.Sequence && w.is(repeatsGap); n++ {
		err = send(in)
	}
	for n := 0; n < 5 && err == nil && accepted < in.Sequence && w.style.resends && !in.DroppedBefore; n++ {
		b, ok := l.kept[accepted+1]
		if !ok {
			break
		}
		if !w.is(keepsNames) {
			b.in.OpenCallIds = without(l.made, b.holds) // also the calls whose results came after it was sent first
		}
		err = send(b.in)
	}
	switch {
	case err != nil:
		return false
	case accepted >= in.Sequence || w.is(ignoresLoss):
		l.number, l.lost = in.Sequence, false
	default:
		l.lost = !w.is(saysLossOnce) || !l.lost
	}
	return true
}

// without returns the ids of all that are not in some.
func without(all, some []string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(id string) bool { return slices.Contains(some, id) })
}

// subject returns the worker as a subject of the kit. change makes it another one.
func subject(rt, machine core.Runtime, change func(*worker)) (Subject, *worker) {
	w := &worker{
		rt: machine, giveUp: GiveUpAfter,
		loops: map[ref]*loop{}, firsts: map[ref]string{}, stopped: map[ref]string{}, loses: map[ref]bool{},
	}
	if change != nil {
		change(w)
	}
	ids := core.NewIDs(rt)
	return Subject{
		Runtime: rt,
		Connect: func(e Engine, m Model) (port.ExternalLoop, error) {
			w.engine, w.model = e, m
			return w, nil
		},
		Run: func() (port.RunContext, error) {
			run, err := ids.New()
			return port.RunContext{Org: core.OrgID{15: 7}, Run: run}, err
		},
		Conn:      port.ConnectionRef{Connection: port.ConnectionID{1}, Model: "the-model"},
		LoseBatch: w.lose,
		Restart:   w.restart,
	}, w
}

// simulated runs the kit in the simulator against a worker.
func simulated(ctx context.Context, t *testing.T, seed uint64, change func(*worker), more func(*Subject)) (kits.Report, *worker) {
	t.Helper()
	w := kernel.New(seed)
	rt := w.Runtime("kit")
	s, made := subject(rt, w.Runtime("worker"), change)
	if more != nil {
		more(&s)
	}
	var report *kits.Report
	rt.Go("kit", func() {
		r := Run(ctx, s)
		report = &r
	})
	if err := w.Run(12 * time.Hour); err != nil {
		t.Fatal(err)
	}
	if report == nil {
		t.Fatalf("seed %d: the kit waits for something that never happens", seed)
	}
	return *report, made
}

func TestGoodWorkerPasses(t *testing.T) {
	for seed := uint64(1); seed <= 20; seed++ {
		if r, _ := simulated(t.Context(), t, seed, nil, nil); !r.OK() || len(r.Skipped) != 0 {
			t.Fatalf("seed %d: %s", seed, r)
		}
	}
}

// The kit asks for nothing that the contract leaves open.
func TestOtherGoodWorkersPass(t *testing.T) {
	for name, how := range map[string]style{
		"one call after another":                        {oneByOne: true},
		"a batch for each turn":                         {mirrors: eachTurn},
		"a batch for each turn, one call after another": {mirrors: eachTurn, oneByOne: true},
		"one batch before the end":                      {mirrors: beforeEnd},
		"knows that no loop outlives it":                {saysNone: true},
		"no report after Stop":                          {endsQuiet: true},
		"an error for a Stop of another start":          {strict: true},
		"sends the missing batches again":               {resends: true},
	} {
		for seed := uint64(1); seed <= 4; seed++ {
			if r, _ := simulated(t.Context(), t, seed, func(w *worker) { w.style = how }, nil); !r.OK() || len(r.Skipped) != 0 {
				t.Errorf("%s, seed %d: %s", name, seed, r)
				break
			}
		}
	}
}

// bubble is a runtime on the clock of package time, for a test in a bubble of testing/synctest: real tasks, and time that jumps.
type bubble struct{ began time.Time }

func (bubble) Now() time.Time            { return time.Now() }
func (b bubble) Steady() time.Duration   { return time.Since(b.began) }
func (bubble) Go(_ string, fn func())    { go fn() }
func (bubble) Sleep(d time.Duration)     { time.Sleep(d) }
func (bubble) Point(string)              {}
func (bubble) NewQueue(n int) core.Queue { return bubbleQueue(make(chan any, max(n, 1))) }
func (bubble) After(d time.Duration, fn func()) (cancel func() bool) {
	return time.AfterFunc(max(d, 0), fn).Stop
}

type bubbleQueue chan any

func (q bubbleQueue) Len() int { return len(q) }

func (q bubbleQueue) Put(v any) bool {
	select {
	case q <- v:
		return true
	default:
		return false
	}
}

func (q bubbleQueue) Take(timeout time.Duration) (any, bool) {
	if timeout < 0 {
		return <-q, true
	}
	select {
	case v := <-q:
		return v, true
	case <-time.After(timeout):
		return nil, false
	}
}

// The kit also works outside the simulator, with real tasks.
func TestGoodWorkerPassesOnRealTasks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := bubble{time.Now()}
		s, _ := subject(rt, rt, nil)
		if r := Run(t.Context(), s); !r.OK() || len(r.Skipped) != 0 {
			t.Error(r)
		}
		time.Sleep(time.Minute) // the last loops end
	})
}

// A worker with a fault does not pass, and the case that is there for the fault finds it. Every case finds one.
func TestBrokenWorkersFail(t *testing.T) {
	const seed = 4
	useful := map[string]bool{}
	for _, f := range []struct{ fault, found string }{
		{noStart, "one loop"},
		{wrongOrigin, "one loop"},
		{wrongRun, "one loop"},
		{otherModel, "one loop"},
		{noPrompt, "one loop"},
		{losesText, "one loop"},
		{noIDs, "one loop"},
		{sameIDs, "one loop"},
		{notJSON, "one loop"},
		{otherArguments, "one loop"},
		{forgetsResult, "one loop"},
		{noNumbers, "one loop"},
		{noReport, "one loop"},
		{noOutcome, "one loop"},
		{noLastBatch, "one loop"},
		{alwaysLost, "one loop"},
		{firstStart, "the same call in a later loop"},
		{countsCalls, "the same call in a later loop"},
		{newIDs, "an answer that got lost"},
		{takesSilence, "an answer that got lost"},
		{losesBatch, "the next holder is not ready yet"},
		{growsBatch, "an answer that got lost"},
		{losesEnd, "an answer that got lost"},
		{changesEnd, "an answer that got lost"},
		{endsAtNoLoop, "the next holder is not ready yet"},
		{endsAtLost, "the next holder is not ready yet"},
		{givesUpSoon, "the next holder is not ready yet"},
		{neverGivesUp, "nobody answers any more"},
		{keepsBatch, "nobody answers any more"},
		{reportsGivenUp, "nobody answers any more"},
		{stopFails, "a stop while nobody answers"},
		{repeatsStopped, "a stop while nobody answers"},
		{ignoresOld, "a start that is over"},
		{reportsOld, "a start that is over"},
		{leavesOthers, "a start that is over"},
		{manyBatches, "batches one at a time"},
		{namesNoCalls, "a batch beside a call"},
		{namesOnce, "a batch beside a call"},
		{hidesResult, "a session that is cut off"},
		{countsBatches, "a session that goes on"},
		{forgetsSession, "a session that goes on"},
		{hidesLoss, "a batch that the worker lost"},
		{saysLossOnce, "a batch that the worker lost"},
		{ignoresLoss, "a batch that was not stored"},
		{repeatsGap, "a batch behind a gap"},
		{keepsNames, "a batch behind a gap"},
		{ignoresStop, "a stop beside other calls"},
		{leavesCalls, "a stop beside other calls"},
		{cancelsCalls, "a stop beside other calls"},
		{noLastBatch, "a stop beside other calls"},
		{saysFinished, "a stop beside other calls"},
		{endsSlowly, "a stop beside other calls"},
		{ignoresTurns, "the turns of a loop"},
		{startsTwice, "the same start again"},
		{refusesAgain, "the same start again"},
		{keepsOlder, "a later start"},
		{comparesText, "a later start"},
		{startsOld, "an old start"},
		{startsOver, "an old start"},
		{forgetsStop, "an old start"},
		{stopsAny, "a stop for another start"},
		{ignoresHalt, "a stop for another start"},
		{stopsAllRuns, "two runs with the same start"},
		{overTooSoon, "what runs"},
		{neverOver, "what runs"},
		{invents, "what runs"},
		{ownTools, "the tools of the loop"},
		{missesTool, "the tools of the loop"},
		{losesLoops, "a worker that lost its memory"},
		{deadLoops, "a worker that lost its memory"},
	} {
		r, _ := simulated(t.Context(), t, seed, func(w *worker) {
			w.fault = f.fault
			// No batch runs beside a call of these two: keepsBatch would end with the call, and the batch of leavesOthers would
			// hold its loop, which another check of the same case finds.
			if f.fault == keepsBatch || f.fault == leavesOthers {
				w.style = style{mirrors: eachTurn}
			}
			// With one batch for a turn, the result of turn 3 is there before the batch of turn 2 is sent again.
			if f.fault == keepsNames {
				w.style = style{mirrors: eachTurn, resends: true}
			}
		}, nil)
		if r.OK() || !slices.ContainsFunc(r.Findings, func(x kits.Finding) bool { return x.Case == f.found }) {
			t.Errorf("a worker that %s was not found by %q: %s", f.fault, f.found, r)
		}
		useful[f.found] = true
	}
	good, _ := simulated(t.Context(), t, seed, nil, nil)
	for _, name := range good.Passed {
		if !useful[name] {
			t.Errorf("no fault shows what the case %q is good for", name)
		}
	}
}

// A kit whose context has ended stops the loops that it started.
func TestCancelledKitLeavesNoLoop(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, w := simulated(ctx, t, 4, nil, func(s *Subject) {
		run := s.Run
		s.Run = func() (port.RunContext, error) {
			s.Runtime.After(300*time.Millisecond, cancel) // the first loop is in its first turn
			return run()
		}
	})
	if r.OK() || len(w.loops) == 0 {
		t.Errorf("%d loops were started: %s", len(w.loops), r)
	}
	for _, l := range w.loops {
		if !l.over {
			t.Errorf("the loop %s of the run %s still runs", l.in.ID, l.rc.Run)
		}
	}
}

func TestWhatDoesNotApplyIsSkipped(t *testing.T) {
	const short = 30 * time.Second
	r, _ := simulated(t.Context(), t, 4, func(w *worker) { w.giveUp = short }, func(s *Subject) {
		s.GiveUp, s.LoseBatch, s.Restart = short, nil, nil
	})
	var skipped []string
	for _, x := range r.Skipped {
		skipped = append(skipped, x.Case)
	}
	want := []string{"a batch that the worker lost", "a worker that lost its memory", "the 15 minutes of rule 2"}
	if !r.OK() || !slices.Equal(skipped, want) {
		t.Errorf("skipped %q, want %q: %s", skipped, want, r)
	}
}

// A subject that offers to fail on purpose and cannot is told so.
func TestSubjectThatCannotFail(t *testing.T) {
	r, _ := simulated(t.Context(), t, 4, nil, func(s *Subject) {
		s.LoseBatch = func(core.OrgID, core.RunID) error { return errors.New("no") }
		s.Restart = func() error { return errors.New("no") }
	})
	var found []string
	for _, x := range r.Findings {
		found = append(found, x.Case)
	}
	if want := []string{"a batch that the worker lost", "a worker that lost its memory"}; !slices.Equal(found, want) {
		t.Errorf("found in %q, want %q: %s", found, want, r)
	}
}

func TestUnusableSubject(t *testing.T) {
	for name, change := range map[string]func(*Subject){
		"no runtime":    func(s *Subject) { s.Runtime = nil },
		"no way to it":  func(s *Subject) { s.Connect = nil },
		"no runs":       func(s *Subject) { s.Run = nil },
		"no model":      func(s *Subject) { s.Conn.Model = "" },
		"too much time": func(s *Subject) { s.GiveUp = time.Hour },
		"too little":    func(s *Subject) { s.GiveUp = 30*time.Second - 1 },
		"no worker":     func(s *Subject) { s.Connect = func(Engine, Model) (port.ExternalLoop, error) { return nil, nil } },
		"it cannot be had": func(s *Subject) {
			s.Connect = func(Engine, Model) (port.ExternalLoop, error) { return nil, errors.New("no") }
		},
		"no place": func(s *Subject) {
			s.Run = func() (port.RunContext, error) { return port.RunContext{}, errors.New("no place") }
		},
		"one run for all": func(s *Subject) {
			s.Run = func() (port.RunContext, error) { return port.RunContext{Org: core.OrgID{1}, Run: core.RunID{1}}, nil }
		},
	} {
		if r, _ := simulated(t.Context(), t, 1, nil, change); r.OK() || len(r.Passed) != 0 && name != "one run for all" {
			t.Errorf("%s: %s", name, r)
		}
	}
}
