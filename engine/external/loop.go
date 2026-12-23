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

	// restartLooks is after how many answers that the loop runs, with no repeated report of its end between them, the loop
	// that runs counts as the new one.
	restartLooks = 3
)

// loop is one run whose loop runs outside, while this copy has it. The run's own task has everything but the mailbox.
type loop struct {
	s   *Server
	run engine.ExternalRun

	mu     sync.Mutex // guards the mailbox; never held while something waits
	box    []*request
	busy   bool   // calls were taken out of the box and have no answer yet
	stored uint64 // the last batch in the journal
	lossy  bool   // a batch was lost
	closed bool

	over    bool  // the worker said that the loop has ended, and it was not started since
	ending  uint8 // how the last loop ended, when over or assumed
	assumed bool  // a new loop is taken to run because the worker said that one does, and nothing came from it yet
	told    bool  // the loop was told to stop
	gained  bool  // a batch came since the loop was started
}

// post leaves a request. That a batch was lost counts at once: the call that runs is then the last one.
//
// A new batch that comes while a call waits or runs counts as lost too. Nobody can say whether it knows the result, and one
// that is stored covers every change, also for the next holder. Whether a call waits is asked here, under the lock, because
// the run may be about to take it.
func (l *loop) post(q *request) bool {
	l.mu.Lock()
	ok := !l.closed
	if ok {
		if q.batch != nil {
			beside := l.busy || slices.ContainsFunc(l.box, func(q *request) bool { return q.call != nil })
			q.batch.dropped = q.batch.dropped || beside && q.batch.sequence > l.stored
			l.lossy = l.lossy || q.batch.dropped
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
	l.busy = n > 0 && out[0].call != nil
	return out
}

// give answers the calls that next returned. Only then may a batch know their results.
func (l *loop) give(asked []*request, answers []answer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, q := range asked {
		q.answer(answers[i])
	}
	l.busy = false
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
		l.over, l.ending = true, finished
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
	unclear, looks := false, 0 // a try may have started the loop; how often the worker said that one runs
	for pause := pauseFrom; ; pause = min(2*pause, pauseTo) {
		err := l.s.bounded(ctx, func(ctx context.Context) error { return l.s.worker.Start(ctx, l.run.Context(), in) })
		runs := err != nil && l.s.runs(err)
		switch {
		case err == nil:
			if l.over {
				l.words() // a report of the old end that came in the meantime is not one of the new loop
			}
			l.began(false)
			return nil
		case l.over:
			// Either the loop that has ended is not cleared away yet, or a new one runs: from a try whose answer was lost, or
			// from another holder.
			repeated, word := l.words()
			switch {
			case repeated:
				unclear, looks = false, 0
			case runs:
				looks++
			default:
				unclear = true
			}
			if word || runs && !repeated && (unclear || looks == restartLooks) {
				l.began(true)
				return nil
			}
		case runs:
			if unclear { // it may be a new one: a call of the old one that ran now could be made twice
				l.run.Started(false)
			}
			return nil
		default:
			unclear = true
		}
		if rt.Steady() >= until {
			return fmt.Errorf("external: the loop could not be started: %w", err)
		}
		if err := l.run.Wait(pause, func() bool { return false }); err != nil {
			return err
		}
	}
}

// began notes that a new loop runs. assumed says that no start of this copy was answered with yes.
func (l *loop) began(assumed bool) {
	l.over, l.told, l.gained, l.assumed = false, false, false, assumed
	l.run.Started(true)
}

// words looks at what waits in the mailbox while the loop is over. repeated says that the worker reported the known end once
// more, because it got no answer; it clears the loop away only when it has one, so it gets one here. word says that something
// else waits, which only a new loop can have sent: the old one sends nothing after its end, and a new one mirrors what it
// did before it reports its own end.
func (l *loop) words() (repeated, word bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.box = slices.DeleteFunc(l.box, func(q *request) bool {
		if word = word || q.end == nil || q.end.Kind != l.ending; word {
			return false
		}
		repeated = true
		q.answer(answer{})
		return true
	})
	return repeated, word
}

// stop ends a loop that has not reported its end. A worker that gives an error may not have heard it, and nothing else tells
// it: when the run is gone its requests get engine.ErrNoLoop. So it is told again for EndFor, and at least twice.
func (l *loop) stop(ctx context.Context) {
	rt := l.s.rt
	until := rt.Steady() + l.s.c.EndFor
	for pause := pauseFrom; !l.over; pause = min(2*pause, pauseTo) {
		err := l.s.bounded(ctx, func(ctx context.Context) error { return l.s.worker.Stop(ctx, l.run.Context()) })
		if err == nil || ctx.Err() != nil || pause > pauseFrom && rt.Steady() >= until {
			return
		}
		rt.Sleep(pause)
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
			q, assumed := asked[0], l.assumed
			l.assumed = false
			switch {
			case q.call != nil:
				err = l.calls(ctx, asked, last != nil)
			case q.batch != nil:
				err = l.mirror(q)
			case assumed && q.end.Kind == l.ending: // the end of the old loop once more, so no new one runs
				l.over = true
				q.answer(answer{})
				if err := l.start(ctx); err != nil {
					return end, err
				}
			default:
				l.over, l.ending = true, q.end.Kind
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

// calls answers calls that waited at the same moment. ending says that the run does not go on. A loop that was told to stop,
// here or before, starts no call any more.
func (l *loop) calls(ctx context.Context, asked []*request, ending bool) error {
	answers := make([]answer, len(asked))
	var fresh []engine.ExternalCall
	known := false
	for i, q := range asked {
		r, have, err := l.run.FirstResult(q.call.ID)
		switch {
		case err != nil:
			for i := range answers {
				answers[i] = answer{err: err}
			}
			l.give(asked, answers)
			return err
		case have:
			known = true
		default:
			r = aborted()
			if !slices.ContainsFunc(fresh, func(c engine.ExternalCall) bool { return c.ID == q.call.ID }) {
				fresh = append(fresh, *q.call)
			}
		}
		answers[i].result.Result = r
	}
	var err error
	stop := ending || l.told || l.dropped() || known && l.mustStop()
	if !stop && len(fresh) > 0 {
		var results map[string]port.ToolResult
		more := true
		if err = l.run.Check(); err == nil {
			results, more, err = l.run.Calls(ctx, fresh)
		}
		if err == nil && !more {
			err = errDone
		}
		for i, q := range asked {
			if r, ok := results[q.call.ID]; ok {
				answers[i].result.Result = r
			}
			if errors.Is(err, engine.ErrLost) {
				answers[i] = answer{err: err} // the next holder answers
			}
		}
		stop = err != nil || l.mustStop()
	}
	l.told = l.told || stop
	for i := range answers {
		answers[i].result.Stop = stop && answers[i].err == nil
	}
	l.give(asked, answers)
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
	case b.dropped: // what is in it has a hole in front of it, or may not know a change
		q.answer(answer{accepted: stored})
		return errDropped
	case b.sequence <= stored:
		q.answer(answer{accepted: stored})
		return nil
	case b.sequence > stored+1:
		q.answer(answer{accepted: stored, err: errGap})
		return nil
	}
	err := l.run.Mirror(b.sequence, b.entries)
	stored = l.run.Mirrored()
	l.mu.Lock()
	l.stored = stored
	l.mu.Unlock()
	q.answer(answer{accepted: stored, err: err})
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
