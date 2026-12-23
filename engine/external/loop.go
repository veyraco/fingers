package external

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

const (
	pauseFrom = time.Second // the first wait between two starts; each next one is twice as long
	pauseTo   = 15 * time.Second
)

// loop is one run whose loop runs outside, while this copy has it. The run's own task has everything but the mailbox.
type loop struct {
	s   *Server
	run engine.ExternalRun

	mu     sync.Mutex // guards the mailbox; never held while something waits
	box    []*request
	busy   bool // calls run
	lossy  bool // the worker lost a batch
	closed bool

	over   bool // the worker said that the loop has ended, and it was not started since
	gained bool // a batch came since the loop was started
}

// post leaves a request. That a batch was lost counts at once: the call that runs is then the last one.
func (l *loop) post(q *request) bool {
	l.mu.Lock()
	ok := !l.closed
	if ok {
		if q.batch != nil {
			q.batch.during = l.busy
			l.lossy = l.lossy && q.batch.dropped // PROOF: a lost batch is not noted
		}
		l.box = append(l.box, q)
	}
	l.mu.Unlock()
	if ok {
		l.run.Ring()
	}
	return ok
}

func (l *loop) waits() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.box) > 0
}

func (l *loop) dropped() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lossy
}

// next takes the oldest request. When it is a call, the calls right behind it come with it: they wait at the same moment,
// so they run as the calls of one answer do.
func (l *loop) next() []*request {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := min(len(l.box), 1)
	for n > 0 && l.box[0].call != nil && n < len(l.box) && l.box[n].call != nil {
		n++
	}
	out := l.box[:n:n]
	l.box = l.box[n:]
	return out
}

func (l *loop) setBusy(busy bool) {
	l.mu.Lock()
	l.busy = busy
	l.mu.Unlock()
}

// close answers everybody who still waits. A run that is lost here is served by its next holder, which the worker asks
// again; in every other case the loop is over.
func (l *loop) close(lost bool) {
	l.mu.Lock()
	l.closed = true
	left := l.box
	l.box = nil
	l.mu.Unlock()
	for _, q := range left {
		switch {
		case lost:
			q.answer(answer{err: engine.ErrLost})
		case q.call != nil:
			q.answer(answer{result: engine.ExternalResult{Result: aborted(), Stop: true}})
		case q.batch != nil:
			q.answer(answer{err: engine.ErrNoLoop})
		default:
			q.answer(answer{})
		}
	}
}

// play runs the loop until the run ends, parks or is lost: start, serve, look what the end means, and once more when the
// job is not done.
func (l *loop) play(ctx context.Context) (engine.Verdict, error) {
	if l.run.Silent() { // the last holder went away before it asked for the proof
		l.over = true
		if verdict, err := l.run.Finish(ctx); err != nil || verdict != engine.Continue {
			return verdict, err
		}
	}
	for again := false; ; again = true {
		// The loop of a run that another copy left may still run, with a change behind it that no batch has. A start would
		// show whether it does, and would be wrong if it does not, so the run waits for a word of it.
		if !l.run.Uncovered() {
			if err := l.start(ctx); err != nil {
				return engine.Ended, err
			}
		} else if again || !l.run.TakenOver() {
			return engine.Ended, errUncovered
		}
		end, err := l.serve(ctx)
		if errors.Is(err, errDone) {
			l.stop(ctx)
			end.Kind, err = finished, l.run.LastWords(ctx, end.FinalText)
		}
		if err != nil {
			return engine.Ended, err
		}
		if verdict, err := l.ended(ctx, end); err != nil || verdict != engine.Continue {
			return verdict, err
		}
	}
}

// start starts the loop, or finds that it runs. Where it runs already, the worker goes on with what it was told before.
func (l *loop) start(ctx context.Context) error {
	if err := l.run.Check(); err != nil {
		return err
	}
	in, err := l.run.Input()
	if err != nil {
		return err
	}
	rt := l.s.rt
	until := rt.Steady() + l.s.c.StartFor
	for pause := pauseFrom; ; pause = min(2*pause, pauseTo) {
		err := l.s.bounded(ctx, func(ctx context.Context) error { return l.s.worker.Start(ctx, l.run.Context(), in) })
		switch {
		case err == nil:
			l.over, l.gained = false, false
			return nil
		case l.s.runs(err) && !l.over: // a loop that has reported its end is only not cleared away yet
			return nil
		case rt.Steady() >= until:
			return fmt.Errorf("external: the loop could not be started: %w", err)
		}
		l.heardEnd()
		if err := l.run.Wait(pause, func() bool { return false }); err != nil {
			return err
		}
	}
}

// heardEnd acknowledges once more that a loop has ended: its worker got no answer to the first report, and clears the loop
// away only when it has one. It is called while the loop is over, so every report that waits is a repeated one.
func (l *loop) heardEnd() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.box = slices.DeleteFunc(l.box, func(q *request) bool {
		if q.end == nil || l.over { // PROOF: a repeated end gets no answer
			return false
		}
		q.answer(answer{})
		return true
	})
}

// stop ends a loop that has not reported its end. One try is enough: a worker that does not hear it is told to stop by the
// answer to its next request.
func (l *loop) stop(ctx context.Context) {
	if !l.over {
		_ = l.s.bounded(ctx, func(ctx context.Context) error { return l.s.worker.Stop(ctx, l.run.Context()) })
	}
}

// serve answers the requests of the loop until it has ended. An error says why the run does not go on. The loop was then
// told to stop by the answer to a call, and had a moment to mirror what it still had and to end, unless the run was stopped
// or lost, or a batch was: more of the session is of no use then.
func (l *loop) serve(ctx context.Context) (end engine.ExternalOutcome, err error) {
	rt := l.s.rt
	heard := rt.Steady()
	var last error          // why the run does not go on
	var until time.Duration // when the moment is over
	for {
		asked := l.next()
		switch {
		case len(asked) > 0:
			heard = rt.Steady()
		case last == nil:
			err = l.quiet(ctx, &heard)
		case rt.Steady() >= until:
			return end, last
		default:
			err = l.run.Wait(until-rt.Steady(), l.waits)
		}
		if len(asked) > 0 {
			switch q := asked[0]; {
			case q.call != nil:
				err = l.calls(ctx, asked, last != nil)
			case q.batch != nil:
				err = l.mirror(q)
			default:
				l.over = true
				if end = *q.end; last == nil && end.Kind == finished {
					err = l.run.LastWords(ctx, end.FinalText)
				}
				q.answer(answer{err: err})
				if err == nil {
					err = last
				}
				return end, err
			}
		}
		switch {
		case err == nil:
		case errors.Is(err, engine.ErrLost), errors.Is(err, engine.ErrStopped):
			return end, err
		case last != nil:
			if errors.Is(err, errDropped) || len(asked) == 0 {
				return end, last
			}
		case errors.Is(err, errDropped), len(asked) == 0:
			return end, err
		default:
			last, until = err, rt.Steady()+l.s.c.EndFor
		}
		err = nil
	}
}

// quiet waits for a request. A loop that says nothing for long may be gone: one that can be started again is, and when it
// still runs nothing happens. For any other one the run waits a while longer.
func (l *loop) quiet(ctx context.Context, heard *time.Duration) error {
	c := &l.s.c
	if err := l.run.Wait(min(c.Quiet, c.Silent), l.waits); err != nil || l.waits() {
		return err
	}
	silent := l.s.rt.Steady() - *heard
	switch {
	case !l.run.Uncovered() && silent >= c.Quiet:
		*heard = l.s.rt.Steady()
		return l.start(ctx)
	case l.run.Uncovered() && silent >= c.Silent:
		return errUncovered
	}
	return nil
}

// calls answers calls that waited at the same moment. ending says that the loop was told to stop.
func (l *loop) calls(ctx context.Context, asked []*request, ending bool) error {
	var fresh []engine.ExternalCall
	var open []*request
	for i, q := range asked {
		r, known, err := l.run.FirstResult(q.call.ID)
		switch {
		case err != nil:
			for _, q := range slices.Concat(open, asked[i:]) {
				q.answer(answer{err: err})
			}
			return err
		case known:
			q.answer(answer{result: engine.ExternalResult{Result: r, Stop: ending || l.mustStop()}})
		case ending || l.dropped():
			q.answer(answer{result: engine.ExternalResult{Result: aborted(), Stop: true}})
		default:
			open = append(open, q)
			if !slices.ContainsFunc(fresh, func(c engine.ExternalCall) bool { return c.ID == q.call.ID }) {
				fresh = append(fresh, *q.call)
			}
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	var results map[string]port.ToolResult
	more := true
	err := l.run.Check()
	if err == nil {
		l.setBusy(true)
		results, more, err = l.run.Calls(ctx, fresh)
		l.setBusy(false)
	}
	if err == nil && !more {
		err = errDone
	}
	stop := err != nil || l.mustStop()
	for _, q := range open {
		r, ok := results[q.call.ID]
		if !ok {
			r = aborted()
		}
		a := answer{result: engine.ExternalResult{Result: r, Stop: stop && q.call.ID == ""}} // PROOF: no stop
		if errors.Is(err, engine.ErrLost) {
			a = answer{err: err} // the next holder answers
		}
		q.answer(a)
	}
	return err
}

// mustStop reports whether the loop has to end although nothing is wrong with the run. A message of a person needs a new
// start of the loop, so the loop ends for it as soon as its session knows every change.
func (l *loop) mustStop() bool {
	return l.dropped() || l.run.Steered() && !l.run.Uncovered()
}

// mirror stores a batch. A repeated one is only acknowledged.
func (l *loop) mirror(q *request) error {
	b, stored := q.batch, l.run.Mirrored()
	switch {
	case b.dropped && b.sequence == 0: // PROOF: never; what is in it has a hole in front of it
		q.answer(answer{accepted: stored})
		return errDropped
	case b.sequence <= stored:
		q.answer(answer{accepted: stored})
		return nil
	case b.sequence > stored+1<<40: // PROOF: a gap is accepted
		q.answer(answer{accepted: stored, err: errGap})
		return nil
	}
	err := l.run.Mirror(b.sequence, b.entries, !b.during)
	q.answer(answer{accepted: l.run.Mirrored(), err: err})
	switch {
	case err == nil:
		l.gained = true
	case errors.Is(err, journal.ErrTooLarge): // it can never be stored
		return fmt.Errorf("%w: %w", errDropped, err)
	}
	return err
}

// ended looks what the end of the loop means for the run. With Continue the loop is started again.
func (l *loop) ended(ctx context.Context, end engine.ExternalOutcome) (engine.Verdict, error) {
	switch end.Kind {
	case outOfTurns:
		return engine.Ended, l.run.ReachedLimit(engine.LimitTurns)
	case failed:
		return engine.Ended, errFailed
	}
	told, err := l.run.Steer(ctx)
	switch {
	case err != nil:
		return engine.Ended, err
	case told:
		return engine.Continue, nil
	case end.Kind == finished:
		return l.run.Finish(ctx)
	case !l.gained:
		return engine.Ended, errNoGain
	}
	return engine.Continue, nil
}
