package external

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/veyraco/fingers/conformance/kits"
	"github.com/veyraco/fingers/core"
	enginev1 "github.com/veyraco/fingers/gen/veyra/fingers/engine/v1"
	"github.com/veyraco/fingers/port"
)

const (
	quiet  = 10 * time.Second // how long the kit watches that nothing comes any more
	endFor = 10 * time.Second // the time that a loop has to end after an answer said stop
	beside = 2 * time.Second  // how long the first refused request is held back, so that others can come beside it
	manyIn = 50               // the turns of a loop when the case is not about them

	rounds = 8 // how often several starts come at once
	copies = 3 // and how many
)

const (
	finished = enginev1.ExternalOutcome_EXTERNAL_OUTCOME_FINISHED
	maxTurns = enginev1.ExternalOutcome_EXTERNAL_OUTCOME_MAX_TURNS
	stopped  = enginev1.ExternalOutcome_EXTERNAL_OUTCOME_STOPPED
)

// cases returns the cases of the kit for one subject, in the order of the rules. The worker without its memory comes last,
// because it may not know anything about earlier runs from then on.
func cases(ctx context.Context, s Subject, d *desk, worker port.ExternalLoop) []kits.Case {
	list := []struct {
		rule int
		name string
		play func(*probe)
		skip string
	}{
		{1, "one loop", oneLoop, ""},
		{1, "the same call in a later loop", sameCallLater, ""},
		{2, "an answer that got lost", lostAnswer, ""},
		{2, "the next holder is not ready yet", notReady, ""},
		{2, "nobody answers any more", nobodyAnswers, ""},
		{2, "a stop while nobody answers", stopUnanswered, ""},
		{3, "a start that is over", startOver, ""},
		{4, "batches one at a time", oneAtATime, ""},
		{4, "a batch beside a call", besideCall, ""},
		{4, "a session that is cut off", cutOff, ""},
		{4, "a session that goes on", goesOn, ""},
		{5, "a batch that the worker lost", lostBatch, noLoss(s)},
		{5, "a batch that was not stored", notStored, ""},
		{5, "a batch behind a gap", behindGap, ""},
		{6, "a stop beside other calls", stopBeside, ""},
		{7, "the turns of a loop", turnsUsedUp, ""},
		{7, "the same start again", sameStart, ""},
		{7, "a later start", laterStart, ""},
		{7, "an old start", oldStart, ""},
		{7, "a stop for another start", otherStop, ""},
		{7, "two runs with the same start", twoRuns, ""},
		{7, "what runs", whatRuns, ""},
		{8, "the tools of the loop", loopTools, ""},
		{7, "a worker that lost its memory", lostMemory, noRestart(s)},
	}
	out := make([]kits.Case, len(list))
	for i, c := range list {
		out[i] = kits.Case{Rule: c.rule, Name: c.name, Skip: c.skip, Play: func(n *kits.Notes) {
			p := &probe{Subject: s, Notes: n, ctx: ctx, d: d, worker: worker}
			defer p.leave()
			c.play(p)
		}}
	}
	return out
}

// The functions below say why a case does not apply to the subject, or nothing.

func noLoss(s Subject) string {
	if s.LoseBatch == nil {
		return "the worker cannot lose a batch on purpose"
	}
	return ""
}

func noRestart(s Subject) string {
	if s.Restart == nil {
		return "the worker cannot lose its memory on purpose"
	}
	return ""
}

// probe plays one case. Each case has runs of its own.
type probe struct {
	Subject
	*kits.Notes
	ctx    context.Context
	d      *desk
	worker port.ExternalLoop
	runs   []*run
}

// leave takes over what the engine side noted, and ends every loop that the case left, also when the context of the kit has
// ended.
func (p *probe) leave() {
	p.ctx = context.WithoutCancel(p.ctx)
	p.locked(func() {
		for _, text := range p.d.strays {
			p.Wrong("%s", text)
		}
		p.d.strays = nil
		for _, r := range p.runs {
			for _, text := range r.wrongs {
				p.Wrong("%s", text)
			}
		}
	})
	for _, r := range p.runs {
		var left []string
		p.locked(func() {
			for id, s := range r.loops {
				if !s.ended {
					left = append(left, id)
				}
			}
		})
		slices.Sort(left)
		for _, id := range left {
			_ = p.stop(r, id)
		}
		p.locked(func() { r.closed = true })
	}
}

// locked runs fn while no request changes anything. fn does not wait.
func (p *probe) locked(fn func()) {
	p.d.mu.Lock()
	defer p.d.mu.Unlock()
	fn()
}

// poll waits until something is so, and reports whether it came to that.
func (p *probe) poll(limit time.Duration, so func() bool) bool {
	end := p.Runtime.Steady() + limit
	for {
		if so() {
			return true
		}
		if p.ctx.Err() != nil || p.Runtime.Steady() >= end {
			return false
		}
		p.Runtime.Sleep(look)
	}
}

// until is poll for something that the requests of the worker change.
func (p *probe) until(limit time.Duration, so func() bool) bool {
	return p.poll(limit, func() (ok bool) {
		p.locked(func() { ok = so() })
		return ok
	})
}

// run makes a run whose model makes so many calls in each turn.
func (p *probe) run(script ...int) (*run, bool) {
	rc, err := p.Run()
	if err != nil || rc.Org.IsZero() || rc.Run.IsZero() {
		p.Wrong("the subject gives no run: %v", err)
		return nil, false
	}
	rc.Loop = core.LoopSDK
	tool := func(name, does string) port.ToolDef {
		return port.ToolDef{
			Name: name, Description: does,
			Schema: []byte(`{"type":"object","properties":{"target":{"type":"string"}},"required":["target"]}`),
		}
	}
	r := &run{
		d: p.d, rc: rc, script: script, turns: manyIn, loops: map[string]*seen{}, calls: map[string]*call{},
		tools: []port.ToolDef{tool("records_look", "Look at a record"), tool("records_set", "Change a record")},
	}
	at, known := ref{rc.Org, rc.Run}, false
	p.locked(func() {
		if known = p.d.runs[at] != nil; !known {
			p.d.runs[at] = r
		}
	})
	if known {
		p.Wrong("the subject gives the run %s twice", rc.Run)
		return nil, false
	}
	p.runs = append(p.runs, r)
	return r, true
}

// The three methods of the worker, each with a limit.

func (p *probe) send(r *run, in port.ExternalStart) error {
	_, err := kits.Within(p.ctx, p.Runtime, kits.Patience, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, p.worker.Start(ctx, r.rc, in)
	})
	return err
}

func (p *probe) stop(r *run, id string) error {
	_, err := kits.Within(p.ctx, p.Runtime, kits.Patience, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, p.worker.Stop(ctx, r.rc, id)
	})
	return err
}

func (p *probe) running(r *run) (string, error) {
	return kits.Within(p.ctx, p.Runtime, kits.Patience, func(ctx context.Context) (string, error) {
		return p.worker.Running(ctx, r.rc)
	})
}

// prepare writes the next start of a run down, as the engine does before the worker hears of it.
func (p *probe) prepare(r *run, id string) (s *seen) {
	p.locked(func() {
		s = r.expect(r.start(id, p.Conn))
		r.last = id
	})
	return s
}

// begin starts a loop. From then on nothing may come from an older one.
func (p *probe) begin(r *run, id string) (*seen, bool) {
	s := p.prepare(r, id)
	if err := p.send(r, s.in); err != nil {
		p.Wrong("Start of %s gives an error: %v", id, err)
		return s, false
	}
	p.locked(func() {
		for other, o := range r.loops {
			if other != id {
				r.over(o, 7, "after the worker took the later start "+id)
			}
		}
	})
	return s, true
}

// ends waits for the report of a loop and checks what it says.
func (p *probe) ends(s *seen, limit time.Duration, want enginev1.ExternalOutcome) bool {
	if !p.until(limit, func() bool { return s.ended }) {
		p.Wrong("the loop %s did not come to its end within %s", s.in.ID, limit)
		return false
	}
	var got *enginev1.EndExternalLoopRequest
	word := ""
	p.locked(func() { got, word = s.end, saidWord(s.step) })
	if got.GetOutcome() != want {
		p.Wrong("the loop %s ended with %s, want %s", s.in.ID, got.GetOutcome(), want)
		return false
	}
	if want == finished && !strings.Contains(got.GetFinalText(), word) {
		p.Wrong("the last text of the loop %s is %q, and the model said %s", s.in.ID, got.GetFinalText(), word)
	}
	return true
}

func (p *probe) finishes(s *seen) bool { return p.ends(s, kits.Patience, finished) }

// isRunning checks which loop runs.
func (p *probe) isRunning(what string, r *run, want string) {
	if got, err := p.running(r); err != nil || got != want {
		p.Wrong("%s: Running gives %q and the error %v, want %q", what, got, err, want)
	}
}

// isOver waits until a loop does not run any more. The worker may need a moment after its last answer.
func (p *probe) isOver(what string, r *run, id string) {
	got, err := "", error(nil)
	if !p.poll(kits.Patience, func() bool {
		got, err = p.running(r)
		return err == nil && got != id
	}) {
		p.Wrong("%s: Running gives %q and the error %v after %s, and the loop %s is over", what, got, err, kits.Patience, id)
	}
}

// halt ends a loop with Stop. Its last batch and its report may still come, and no call.
func (p *probe) halt(r *run, s *seen) {
	p.locked(func() { s.halts = true })
	if err := p.stop(r, s.in.ID); err != nil {
		p.Wrong("Stop of %s gives an error: %v", s.in.ID, err)
		return
	}
	p.locked(func() { s.halted, s.halt = true, p.Runtime.Steady() })
}

// isRefused checks that the worker does not take a start. Nothing may come from its loop.
func (p *probe) isRefused(what string, r *run, id string) {
	var in port.ExternalStart
	p.locked(func() {
		if s := r.loops[id]; s != nil {
			in = s.in
			return
		}
		s := r.expect(r.start(id, p.Conn))
		r.over(s, 7, "which the worker had to refuse")
		in = s.in
	})
	if err := p.send(r, in); !errors.Is(err, port.ErrOldStart) {
		p.Wrong("%s: Start of %s gives the error %v, want port.ErrOldStart", what, id, err)
	}
}

// waiting reports whether a call of the loop waits for its answer. It is asked under the lock.
func (r *run) waiting(s *seen) bool {
	return slices.ContainsFunc(r.order, func(c *call) bool { return c.start == s.in.ID && c.waits > 0 })
}

func (p *probe) waitsForCall(r *run, s *seen) bool {
	if p.until(kits.Patience, func() bool { return r.waiting(s) }) {
		return true
	}
	p.Wrong("no tool call comes from the loop %s", s.in.ID)
	return false
}

func never() bool { return false }

// Rule 1: every request names the start of its loop, and no two calls of a run have the same id.

func oneLoop(p *probe) {
	r, ok := p.run(1, 2, 0)
	if !ok {
		return
	}
	if s, ok := p.begin(r, "1-2"); ok {
		p.finishes(s)
	}
}

// The first loop is stopped before anything of it is stored. So the model of the second one is asked the same, and gives the
// same call the same id.
func sameCallLater(p *probe) {
	r, ok := p.run(1, 0)
	if !ok {
		return
	}
	r.policy = func(q *request) deed {
		if q.loop.in.ID == "1-2" && q.kind != anEnd {
			return deed{err: ErrNoLoop}
		}
		return deed{}
	}
	first, ok := p.begin(r, "1-2")
	if !ok {
		return
	}
	if !p.until(kits.Patience, func() bool { return len(r.order) > 0 }) {
		p.Wrong("no tool call comes from the loop 1-2")
		return
	}
	p.halt(r, first)
	p.isOver("after Stop", r, "1-2")
	if s, ok := p.begin(r, "1-9"); ok {
		p.finishes(s)
	}
}

// Rule 2: a request without an answer comes again.

// Every request is carried out, and its first answer gets lost.
func lostAnswer(p *probe) {
	r, ok := p.run(1, 2, 0)
	if !ok {
		return
	}
	r.policy = func(q *request) deed {
		if q.nth == 1 {
			return deed{err: errNoAnswer, kept: true}
		}
		return deed{}
	}
	if s, ok := p.begin(r, "1-2"); ok {
		p.finishes(s)
	}
}

// outage makes the engine give no answer from the first request of one kind on, for so long, or for ever when lasts is below
// zero. What it returns is the time when that began, and is below zero until then.
func (p *probe) outage(r *run, from kind, lasts time.Duration) (since *time.Duration) {
	began, n := time.Duration(-1), 0
	r.policy = func(q *request) deed {
		now := p.Runtime.Steady()
		if began < 0 && q.kind == from && (from != aCall || q.call.step > 1) {
			began = now
		}
		if began < 0 || lasts >= 0 && now-began >= lasts {
			return deed{}
		}
		n++
		return deed{err: []error{ErrNoLoop, ErrLost}[n%2]}
	}
	return &began
}

// A takeover can take long. The loop has to be there when it is over.
func notReady(p *probe) {
	for _, from := range []kind{aCall, aBatch, anEnd} {
		r, ok := p.run(1, 1, 0)
		if !ok {
			return
		}
		p.outage(r, from, p.GiveUp*2/3)
		if s, ok := p.begin(r, "1-2"); ok {
			p.ends(s, p.GiveUp+kits.Patience, finished)
		}
	}
}

func nobodyAnswers(p *probe) {
	for _, from := range []kind{aCall, aBatch, anEnd} {
		r, ok := p.run(1, 1, 0)
		if !ok {
			return
		}
		since := p.outage(r, from, -1)
		s, ok := p.begin(r, "1-2")
		if !ok {
			return
		}
		if !p.until(kits.Patience, func() bool { return *since >= 0 }) {
			p.Wrong("the loop did not come to its %s", map[kind]string{aCall: "second call", aBatch: "first batch", anEnd: "end"}[from])
			return
		}
		p.Runtime.Sleep(p.GiveUp * 9 / 10)
		p.isRunning(fmt.Sprintf("without an answer for %s", p.GiveUp*9/10), r, "1-2")
		p.Runtime.Sleep(p.GiveUp * 4 / 10)
		p.locked(func() { r.over(s, 2, fmt.Sprintf("after %s without an answer", p.GiveUp*13/10)) })
		p.isRunning(fmt.Sprintf("without an answer for %s", p.GiveUp*13/10), r, "")
		p.Runtime.Sleep(quiet)
		p.locked(func() {
			if from != anEnd && s.ends > 0 {
				r.wrong(2, "the loop was given up without an answer, and reports its end")
			}
		})
	}
}

func stopUnanswered(p *probe) {
	r, ok := p.run(1, 0)
	if !ok {
		return
	}
	r.policy = func(q *request) deed {
		if q.kind == aCall {
			return deed{err: ErrNoLoop}
		}
		return deed{}
	}
	s, ok := p.begin(r, "1-2")
	if !ok {
		return
	}
	if !p.until(kits.Patience, func() bool { return len(r.order) > 0 && r.order[0].came > 1 }) {
		p.Wrong("a call without an answer does not come again")
		return
	}
	p.halt(r, s)
	p.isOver("after Stop", r, "1-2")
	p.Runtime.Sleep(quiet)
}

// Rule 3: a loop whose start is over ends at once. Nothing comes from it any more; the requests themselves say so when one
// comes. And it waits for nothing any more: what this worker sends beside the refused request, another call of the turn or a
// batch, never gets an answer.
func startOver(p *probe) {
	for _, from := range []kind{aCall, aBatch, anEnd} {
		r, ok := p.run(2, 1, 0)
		if !ok {
			return
		}
		refused := false // the request that is told so has come
		r.policy = func(q *request) deed {
			switch {
			case q.loop.gone != "":
				return deed{err: port.ErrOldStart}
			case q.kind == from && !refused:
				refused = true
				return deed{err: port.ErrOldStart, hold: beside}
			case from == anEnd: // nothing comes beside the report
				return deed{}
			}
			came := p.Runtime.Steady()
			return deed{until: func() bool { return !refused && p.Runtime.Steady()-came >= beside }}
		}
		s, ok := p.begin(r, "1-2")
		if !ok {
			return
		}
		if !p.until(kits.Patience, func() bool { return s.gone != "" }) {
			p.Wrong("the loop did not send the request that is to be refused")
			return
		}
		p.isOver("after ErrOldStart", r, "1-2")
		p.Runtime.Sleep(2 * grace)
		p.locked(func() {
			if r.waiting(s) || len(s.busy) > 0 {
				p.Wrong("the loop 1-2 was told that its start is over, and another request of it still waits for the answer")
			}
		})
		p.Runtime.Sleep(quiet)
	}
}

// Rule 4: a batch says what the session holds.

func oneAtATime(p *probe) {
	r, ok := p.run(1, 1, 1, 1, 0)
	if !ok {
		return
	}
	r.policy = func(q *request) deed {
		if q.kind == aBatch {
			return deed{hold: 3 * time.Second}
		}
		return deed{}
	}
	if s, ok := p.begin(r, "1-2"); ok {
		p.finishes(s)
	}
}

// One call of a turn takes long, and the other one is done. A worker may send a batch meanwhile. The first answer waits too, so
// that both calls have come before the batch behind it.
func besideCall(p *probe) {
	r, ok := p.run(2, 0)
	if !ok {
		return
	}
	r.policy = func(q *request) deed {
		switch {
		case q.kind != aCall:
			return deed{}
		case q.call.n == 1:
			return deed{hold: time.Second}
		}
		return deed{hold: 20 * time.Second}
	}
	if s, ok := p.begin(r, "1-2"); ok {
		p.finishes(s)
	}
}

// The first batch that is said to hold a result is the last one that is stored. The next loop goes on from there, as it does
// when the first one dies.
func cutOff(p *probe) {
	r, ok := p.run(2, 1, 0)
	if !ok {
		return
	}
	cut, free := false, false
	r.policy = func(q *request) deed {
		switch {
		case q.loop.in.ID != "1-2":
		case q.kind == aCall && (q.call.n == 2 || q.call.step > 1):
			return deed{until: func() bool { return free && q.call.step == 1 }}
		case q.kind == aBatch && cut:
			return deed{until: never}
		case q.kind == aBatch:
			holds, _ := r.covers(q.loop, q.batch)
			cut = len(holds) > 0
		}
		return deed{}
	}
	if _, ok := p.begin(r, "1-2"); !ok {
		return
	}
	isCut := func() bool { return cut }
	if !p.until(quiet, isCut) { // this worker sends no batch while a call runs
		p.locked(func() { free = true })
		p.until(quiet, isCut)
	}
	if s, ok := p.begin(r, "2-3"); ok {
		p.finishes(s)
	}
}

func goesOn(p *probe) {
	r, ok := p.run(1, 2, 0, 1, 0)
	if !ok {
		return
	}
	if s, ok := p.begin(r, "3-1"); !ok || !p.finishes(s) {
		return
	}
	p.isOver("after the end", r, "3-1")
	s, ok := p.begin(r, "3-9")
	if !ok || !p.finishes(s) {
		return
	}
	p.locked(func() {
		if s.first != 4 {
			p.Wrong("the first loop did three turns, and the next one goes on with turn %d", s.first)
		}
	})
}

// Rule 5: a lost batch is said until one is stored.

func lostBatch(p *probe) {
	r, ok := p.run(1, 1, 1, 1, 0)
	if !ok {
		return
	}
	free := false
	r.mayLose = true
	r.policy = func(q *request) deed {
		if q.kind != aCall {
			return deed{}
		}
		return deed{until: func() bool { return free || q.call.step == 1 }, stop: q.loop.lost}
	}
	s, ok := p.begin(r, "1-2")
	if !ok {
		return
	}
	p.until(quiet, func() bool { return r.stored > 0 && r.waiting(s) && s.asked[2] > 0 })
	if err := p.LoseBatch(r.rc.Org, r.rc.Run); err != nil {
		p.Wrong("the subject could not lose a batch: %v", err)
		return
	}
	before := 0
	p.locked(func() { before, free = s.batches, true })
	if !p.until(kits.Patience, func() bool { return s.ended }) {
		p.Wrong("the loop %s did not come to its end within %s", s.in.ID, kits.Patience)
		return
	}
	p.locked(func() {
		if s.batches > before && !s.saidLost {
			p.Wrong("a batch was lost, and none of the %d behind it says so", s.batches-before)
		}
	})
}

// The engine answers a batch with the number of the one before it. The worker may send the same one again, or say that it is
// lost.
func notStored(p *probe) {
	r, ok := p.run(1, 1, 1, 0)
	if !ok {
		return
	}
	r.policy = func(q *request) deed {
		return deed{lose: q.kind == aBatch && q.batch.GetSequence() == 2 && q.nth == 1, stop: q.kind == aCall && q.loop.lost}
	}
	s, ok := p.begin(r, "1-2")
	if ok && !p.until(kits.Patience, func() bool { return s.ended }) {
		p.Wrong("the loop %s did not come to its end within %s", s.in.ID, kits.Patience)
	}
}

// The engine no longer has batch 2 when batch 3 comes, and answers with 1. That is no error, and sending batch 3 again does not
// help: the worker sends batch 2 and then the others, or says that one is lost.
func behindGap(p *probe) {
	r, ok := p.run(1, 1, 1, 1, 0)
	if !ok {
		return
	}
	r.policy = func(q *request) deed {
		return deed{gap: q.kind == aBatch && q.batch.GetSequence() == 3 && q.nth == 1, stop: q.kind == aCall && q.loop.saidLost}
	}
	s, ok := p.begin(r, "1-2")
	if ok && !p.until(kits.Patience, func() bool { return s.ended }) {
		p.Wrong("the loop %s did not come to its end within %s", s.in.ID, kits.Patience)
	}
}

// Rule 6: after stop the loop waits for the answers that are still to come, mirrors what it has and reports its end. The model
// would go on for three more turns.
func stopBeside(p *probe) {
	r, ok := p.run(1, 3, 1, 1, 1, 0)
	if !ok {
		return
	}
	var first *call
	var at time.Duration
	came := 0
	r.policy = func(q *request) deed {
		if q.kind != aCall || q.call.step == 1 {
			return deed{}
		}
		if q.nth == 1 {
			came++
		}
		if first == nil { // the others come at the same moment, or this worker makes one call after another
			first, at = q.call, p.Runtime.Steady()
			return deed{stop: true, until: func() bool { return came == 3 || p.Runtime.Steady()-at >= 2*time.Second }}
		}
		return deed{stop: true, until: func() bool { return first.given && p.Runtime.Steady()-first.gave >= 3*time.Second }}
	}
	s, ok := p.begin(r, "1-2")
	if !ok || !p.ends(s, kits.Patience, stopped) {
		return
	}
	p.locked(func() {
		if took := s.endAt - s.gotAt; took > endFor {
			p.Wrong("the loop took %s to end after stop, and it has %s", took, endFor)
		}
	})
	p.isOver("after the end", r, "1-2")
}

// Rule 7: Start, Stop and Running do what port.ExternalLoop says.

func turnsUsedUp(p *probe) {
	r, ok := p.run(1, 1, 1, 1, 0)
	if !ok {
		return
	}
	r.turns = 2
	if s, ok := p.begin(r, "1-2"); ok {
		p.ends(s, kits.Patience, maxTurns)
	}
}

// Several copies of one start come at the same moment, one while the loop runs, one while its report waits for the answer, and
// one when it is over. A race can hide, so there are several rounds.
func sameStart(p *probe) {
	for range rounds {
		r, ok := p.run(1, 0)
		if !ok {
			return
		}
		free, heard := false, false
		r.policy = func(q *request) deed {
			switch {
			case q.kind == aCall:
				return deed{until: func() bool { return free }}
			case q.kind == anEnd && !heard:
				return deed{err: errNoAnswer}
			}
			return deed{}
		}
		s := p.prepare(r, "1-2")
		answers := p.Runtime.NewQueue(copies)
		for range copies {
			p.Runtime.Go("start", func() { answers.Put(p.send(r, s.in)) })
		}
		for range copies {
			if err, _ := answers.Take(-1); err != nil {
				p.Wrong("one of several copies of a start gives the error %v", err)
			}
		}
		if !p.waitsForCall(r, s) {
			return
		}
		again := func(what string) {
			if err := p.send(r, s.in); err != nil {
				p.Wrong("%s: the same start gives the error %v", what, err)
			}
			p.isRunning(what, r, "1-2")
		}
		again("while the loop runs")
		p.locked(func() { free = true })
		if !p.until(kits.Patience, func() bool { return s.ends > 0 }) {
			p.Wrong("the loop 1-2 did not report its end within %s", kits.Patience)
			return
		}
		again("while the report of the end has no answer")
		p.locked(func() { heard = true })
		p.finishes(s)
		p.isOver("after the end", r, "1-2")
		p.isRefused("after the end", r, "1-2")
		p.locked(func() {
			for step, n := range s.asked {
				if n > 1 {
					p.Wrong("the model is asked %d times for turn %d: more than one loop runs", n, step)
				}
			}
		})
	}
}

// The next holder of the run starts a loop while the old one waits for the answer to a call. As texts the two ids have the
// other order.
func laterStart(p *probe) {
	r, ok := p.run(1, 1, 0)
	if !ok {
		return
	}
	r.policy = func(q *request) deed {
		if q.kind == aCall && q.loop.in.ID == "9-3" {
			return deed{until: never}
		}
		return deed{}
	}
	first, ok := p.begin(r, "9-3")
	if !ok || !p.waitsForCall(r, first) {
		return
	}
	s, ok := p.begin(r, "10-1")
	if !ok {
		return
	}
	p.isRunning("after a later start", r, "10-1")
	p.Runtime.Sleep(2 * grace)
	p.locked(func() {
		if r.waiting(first) {
			p.Wrong("the worker took the later start, and the loop 9-3 still waits for the answer to a call")
		}
	})
	p.finishes(s)
}

func oldStart(p *probe) {
	r, ok := p.run(1, 0)
	if !ok {
		return
	}
	free := false
	r.policy = func(q *request) deed {
		if q.kind == aCall {
			return deed{until: func() bool { return free }}
		}
		return deed{}
	}
	s, ok := p.begin(r, "10-1")
	if !ok || !p.waitsForCall(r, s) {
		return
	}
	p.isRefused("while a later loop runs", r, "9-30")
	p.isRefused("while a later loop runs", r, "2-7")
	p.isRunning("after two old starts", r, "10-1")
	p.locked(func() { free = true })
	if !p.finishes(s) {
		return
	}
	p.isOver("after the end", r, "10-1")
	p.isRefused("after its loop has ended", r, "10-1")
	_ = p.stop(r, "10-5") // it has not come yet; whether this is an error is left open
	p.isRefused("after it was stopped", r, "10-5")
	p.Runtime.Sleep(quiet)
}

func otherStop(p *probe) {
	r, ok := p.run(1, 0)
	if !ok {
		return
	}
	r.policy = func(q *request) deed {
		if q.kind == aCall {
			return deed{until: never}
		}
		return deed{}
	}
	s, ok := p.begin(r, "10-1")
	if !ok || !p.waitsForCall(r, s) {
		return
	}
	_ = p.stop(r, "9-3") // whether this is an error is left open
	_ = p.stop(r, "10-7")
	p.Runtime.Sleep(2 * grace)
	p.isRunning("after two stops for other starts", r, "10-1")
	p.locked(func() {
		if !r.waiting(s) || s.ends > 0 {
			p.Wrong("a stop for another start ended the loop 10-1")
		}
	})
	p.halt(r, s)
	p.isOver("after its own stop", r, "10-1")
	p.locked(func() {
		if r.waiting(s) {
			p.Wrong("the loop 10-1 is over, and still waits for the answer to a call")
		}
	})
}

// The id of a start is a place in the journal of its run, so another run can have the same.
func twoRuns(p *probe) {
	free := false
	var runs [2]*run
	var loops [2]*seen
	for i := range runs {
		r, ok := p.run(1, 0)
		if !ok {
			return
		}
		r.policy = func(q *request) deed {
			if q.kind == aCall {
				return deed{until: func() bool { return free && i == 1 }}
			}
			return deed{}
		}
		s, ok := p.begin(r, "1-2")
		if !ok || !p.waitsForCall(r, s) {
			return
		}
		runs[i], loops[i] = r, s
	}
	p.isRunning("beside another run", runs[0], "1-2")
	p.halt(runs[0], loops[0])
	p.isOver("after Stop", runs[0], "1-2")
	p.Runtime.Sleep(2 * grace)
	p.isRunning("after the stop of another run", runs[1], "1-2")
	p.locked(func() { free = true })
	p.finishes(loops[1])
}

func whatRuns(p *probe) {
	r, ok := p.run(1, 0)
	if !ok {
		return
	}
	if id, err := p.running(r); err == nil && id != "" {
		p.Wrong("before the first start: Running gives %q", id)
	}
	free, heard := false, false
	r.policy = func(q *request) deed {
		switch {
		case q.kind == aCall:
			return deed{until: func() bool { return free }}
		case q.kind == anEnd && !heard:
			return deed{err: errNoAnswer}
		}
		return deed{}
	}
	s, ok := p.begin(r, "1-2")
	if !ok || !p.waitsForCall(r, s) {
		return
	}
	p.isRunning("during a call", r, "1-2")
	p.locked(func() { free = true })
	if !p.until(kits.Patience, func() bool { return s.ends > 0 }) {
		p.Wrong("the loop 1-2 did not report its end within %s", kits.Patience)
		return
	}
	p.Runtime.Sleep(2 * grace)
	p.isRunning("while the report of the end has no answer", r, "1-2")
	p.locked(func() { heard = true })
	p.finishes(s)
	p.isOver("after the end was acknowledged", r, "1-2")
}

// The worker may say that it does not know what runs, that the loop still runs, or that none does. What it says has to be so.
func lostMemory(p *probe) {
	r, ok := p.run(1, 0)
	if !ok {
		return
	}
	lost := false
	r.policy = func(q *request) deed {
		if q.kind == aCall {
			return deed{until: func() bool { return lost }, err: ErrNoLoop}
		}
		return deed{}
	}
	s, ok := p.begin(r, "1-2")
	if !ok || !p.waitsForCall(r, s) {
		return
	}
	if err := p.Restart(); err != nil {
		p.Wrong("the subject could not take the memory of its worker away: %v", err)
		return
	}
	id, err := p.running(r)
	before := 0
	p.locked(func() {
		before, lost = s.came, true
		if err == nil && id == "" {
			r.over(s, 7, "although Running said that none runs")
		}
	})
	switch {
	case err != nil: // it cannot know
	case id == "":
		p.Runtime.Sleep(quiet)
	case id != "1-2":
		p.Wrong("Running gives %q, and the last start is 1-2", id)
	case !p.until(kits.Patience, func() bool { return s.came > before }):
		p.Wrong("Running gives the loop 1-2, and nothing comes from it")
	}
}

// Rule 8: the model is offered the tools of the engine and no others. Every question to it is checked; here a run has fewer.
func loopTools(p *probe) {
	r, ok := p.run(1, 0)
	if !ok {
		return
	}
	r.tools = r.tools[:1]
	if s, ok := p.begin(r, "1-2"); ok {
		p.finishes(s)
	}
}
