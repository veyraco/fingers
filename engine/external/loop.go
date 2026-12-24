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
	pauseFrom = time.Second // the first wait before the worker is asked again; each next one is twice as long
	pauseTo   = 15 * time.Second
)

// loop is one run whose loop runs outside, while this copy has it. The run's own task has everything but the mailbox.
//
// What stands here and not in the journal may be lost with the copy. The next one then asks the worker (askWorker), or gets the
// same request again.
type loop struct {
	s   *Server
	run engine.ExternalRun

	mu     sync.Mutex // guards the mailbox and the start; never held while something waits
	id     string     // the last start in the journal
	gone   bool       // its loop has ended, was stopped or is not there any more
	noted  bool       // the journal shows what became of the run after that
	box    []*request
	busy   []*request // the calls that were taken out of the box and have no answer yet
	held   []*request // the reports of the end, until noted
	stored uint64     // the last batch in the journal
	lossy  bool       // a batch was lost
	closed bool

	told bool          // the loop was told to stop
	here bool          // this copy started the loop
	look time.Duration // when the worker is asked whether the loop still runs; zero: before anything else
}

// post leaves a request. That a batch was lost counts at once: the call that runs is then the last one.
func (l *loop) post(q *request) error {
	l.mu.Lock()
	err := l.put(q)
	l.mu.Unlock()
	if err == nil {
		l.run.Ring()
	}
	return err
}

// put takes a request of the last start only. Whoever names another one belongs to a loop that is over, or this copy has lost the
// run and does not know it yet.
func (l *loop) put(q *request) error {
	switch {
	case l.closed:
		return engine.ErrNoLoop
	case port.LaterStart(q.start, l.id): // the journal has a start that this copy does not know
		return engine.ErrLost
	case q.start == "" || q.start != l.id:
		return engine.ErrOldStart
	case !l.gone:
		if b := q.batch; b != nil {
			b.dropped = b.dropped || b.Sequence > l.stored && l.beside(b.OpenCallIDs)
			l.lossy = l.lossy || b.dropped
		}
		l.box = append(l.box, q)
	case q.end == nil:
		return engine.ErrOldStart
	case l.noted: // the same report again
		q.answer(answer{})
	default:
		l.held = append(l.held, q)
	}
	return nil
}

// beside reports whether a call waits or runs that a new batch does not name as open. Nobody can say whether the session in the
// batch has its result, and a batch that is stored covers the change, also for the next holder. So such a batch counts as lost.
// It is asked under the lock, because the run may be about to take the call.
func (l *loop) beside(open []string) bool {
	return slices.ContainsFunc(slices.Concat(l.busy, l.box), func(q *request) bool {
		return q.call != nil && !slices.Contains(open, q.call.ID)
	})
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
	if n > 0 && out[0].call != nil {
		l.busy = out
	}
	return out
}

// give answers the calls that next returned. Only then may a batch know their results.
func (l *loop) give(answers []answer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, q := range l.busy {
		q.answer(answers[i])
	}
	l.busy = nil
}

// began notes a new start, whose entry is written. It shows what the end of the loop before led to.
func (l *loop) began(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.note()
	l.id, l.gone, l.noted, l.lossy = id, false, false, false
	l.told, l.here = false, true
}

// ended notes that the loop is over. report is what the worker said about it, if it said something. Whatever else waits is of a
// loop that is not there any more.
func (l *loop) ended(report ...*request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gone, l.held = true, append(l.held, report...)
	for _, q := range l.box {
		if q.end != nil {
			l.held = append(l.held, q)
		} else {
			q.answer(answer{err: engine.ErrOldStart})
		}
	}
	l.box = nil
}

// shown notes that the journal shows what the end of the loop led to.
func (l *loop) shown() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.note()
}

func (l *loop) note() {
	l.noted = true
	for _, q := range l.held {
		q.answer(answer{})
	}
	l.held = nil
}

// close answers everybody who still waits. A run that is lost here is served by its next holder, which the worker asks
// again; in every other case the loop is over, and its report is answered when the journal shows the end of the run.
func (l *loop) close(lost bool) {
	l.mu.Lock()
	l.closed = true
	left, held := l.box, l.held
	l.box, l.held = nil, nil
	l.mu.Unlock()
	for _, q := range left {
		switch {
		case q.end != nil:
			held = append(held, q)
		case lost:
			q.answer(answer{err: engine.ErrLost})
		case q.call != nil:
			q.answer(answer{result: engine.ExternalResult{Result: aborted(), Stop: true}})
		default:
			q.answer(answer{err: engine.ErrNoLoop})
		}
	}
	l.run.Afterwards(func(err error) {
		for _, q := range held {
			q.answer(answer{err: err})
		}
	})
}

// play runs the loop until the run ends, parks or is lost: start, serve, look what the end means, and once more when the
// job is not done.
func (l *loop) play(ctx context.Context) (engine.Verdict, error) {
	if l.run.Silent() { // the last holder went away before it asked for the proof
		if verdict, err := l.run.Finish(ctx); err != nil || verdict != engine.Continue {
			return verdict, err
		}
	}
	for {
		if l.gone {
			if err := l.start(ctx); err != nil {
				return engine.Ended, err
			}
		}
		end, err := l.serve(ctx)
		if errors.Is(err, errDone) {
			l.stop(ctx)
			l.ended()
			end.Kind, err = finished, nil
		}
		if err == nil && end.Kind == finished {
			if err = l.run.LastWords(ctx, end.FinalText); err == nil {
				l.shown()
			}
		}
		if err != nil {
			return engine.Ended, err
		}
		if verdict, err := l.goOn(ctx, end); err != nil || verdict != engine.Continue {
			return verdict, err
		}
	}
}

// start starts a new loop. The journal has the start before the worker hears of it, so whoever holds the run next knows that this
// loop may run.
func (l *loop) start(ctx context.Context) error {
	if l.run.Uncovered() { // the new loop would not know of a change, and would make it again
		return errUncovered
	}
	if err := l.run.Check(); err != nil {
		return err
	}
	in, err := l.run.NewStart(ctx)
	if err != nil {
		return err
	}
	l.began(in.ID)
	rt := l.s.rt
	until := rt.Steady() + l.s.c.StartFor
	for pause := pauseFrom; ; pause = min(2*pause, pauseTo) {
		err := l.s.bounded(ctx, func(ctx context.Context) error { return l.s.worker.Start(ctx, l.run.Context(), in) })
		switch {
		case err == nil, l.waits(): // a request of the loop says that it runs, although no answer to the start came
			l.look = rt.Steady() + l.s.c.Quiet
			return nil
		case errors.Is(err, port.ErrOldStart), rt.Steady() >= until:
			return fmt.Errorf("external: the loop could not be started: %w", err)
		}
		if err := l.run.Wait(pause, l.waits); err != nil {
			return err
		}
	}
}

// askWorker asks whether the loop still runs. A request that comes in the meantime says that it does.
func (l *loop) askWorker(ctx context.Context) error {
	rt := l.s.rt
	until := rt.Steady() + l.s.c.StartFor
	for pause := pauseFrom; ; pause = min(2*pause, pauseTo) {
		var id string
		err := l.s.bounded(ctx, func(ctx context.Context) (err error) {
			id, err = l.s.worker.Running(ctx, l.run.Context())
			return err
		})
		switch {
		case l.waits():
			return nil
		case err == nil && id == l.id:
			l.look = rt.Steady() + l.s.c.Quiet
			return nil
		case err == nil:
			l.ended()
			return nil
		case rt.Steady() >= until:
			return fmt.Errorf("external: the worker does not say whether the loop runs: %w", err)
		}
		if err := l.run.Wait(pause, l.waits); err != nil {
			return err
		}
	}
}

// stop ends a loop that is not over. A worker that gives an error may not have heard it, and nothing else tells it: when the run
// is gone its requests get engine.ErrNoLoop. So it is told again for EndFor, and at least twice.
func (l *loop) stop(ctx context.Context) {
	rt := l.s.rt
	until := rt.Steady() + l.s.c.EndFor
	for pause := pauseFrom; !l.gone; pause = min(2*pause, pauseTo) {
		err := l.s.bounded(ctx, func(ctx context.Context) error { return l.s.worker.Stop(ctx, l.run.Context(), l.id) })
		if err == nil || ctx.Err() != nil || pause > pauseFrom && rt.Steady() >= until {
			return
		}
		rt.Sleep(pause)
	}
}

// serve answers the requests of the loop until it is over. An error says why the run does not go on. The loop was then
// told to stop by the answer to a call, and had a moment to mirror what it still had and to end, unless the run was stopped
// or lost, or a batch was: more of the session is of no use then. The end has no kind when the worker did not report it.
func (l *loop) serve(ctx context.Context) (end engine.ExternalOutcome, err error) {
	rt := l.s.rt
	var last error          // why the run does not go on
	var until time.Duration // when the moment is over
	for {
		asked := l.next()
		switch now := rt.Steady(); {
		case len(asked) > 0:
			switch q := asked[0]; {
			case q.call != nil:
				err = l.calls(ctx, asked, last != nil)
			case q.batch != nil:
				err = l.mirror(q)
			default:
				l.ended(q)
				return *q.end, last
			}
		case l.gone:
			return end, last
		case last == nil && !l.told:
			if err = l.run.Wait(max(l.look-now, 0), l.waits); err == nil && !l.waits() && rt.Steady() >= l.look {
				err = l.askWorker(ctx)
			}
		case now < until:
			err = l.run.Wait(until-now, l.waits)
		case last != nil:
			return end, last
		default: // it was told to stop for the message of a person, who does not wait for it any longer
			l.stop(ctx)
			l.ended()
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
		if len(asked) > 0 {
			l.look = rt.Steady() + l.s.c.Quiet
		}
		if l.told && until == 0 {
			until = rt.Steady() + l.s.c.EndFor
		}
		err = nil
	}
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
			l.give(answers)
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
	l.give(answers)
	return err
}

// mustStop reports whether the loop has to end although nothing is wrong with the run. A message of a person needs a new
// start of the loop, so the loop ends for it as soon as its session knows every change.
func (l *loop) mustStop() bool {
	return l.dropped() || l.run.Steered() && !l.run.Uncovered()
}

// mirror stores a batch. A repeated one is only acknowledged. One behind a gap is no error (proposal FX-30-2): nothing of it is
// stored, it covers no call, and the number in the answer, which is below its own, tells the worker where to go on.
func (l *loop) mirror(q *request) error {
	b, stored := q.batch, l.run.Mirrored()
	switch {
	case b.dropped: // what is in it has a hole in front of it, or may not know a change
		q.answer(answer{accepted: stored})
		return errDropped
	case b.Sequence > stored+1 && stored > 0:
		q.answer(answer{accepted: stored, err: errors.New("proof: a gap is an error")})
		return nil
	case b.Sequence > stored+1:
		_ = l.run.Mirror(stored+1, b.Entries, b.OpenCallIDs)
		q.answer(answer{accepted: stored})
		return nil
	case b.Sequence != stored+1:
		q.answer(answer{accepted: stored})
		return nil
	}
	err := l.run.Mirror(b.Sequence, b.Entries, b.OpenCallIDs)
	stored = l.run.Mirrored()
	l.mu.Lock()
	l.stored = stored
	l.mu.Unlock()
	q.answer(answer{accepted: stored, err: err})
	if errors.Is(err, journal.ErrTooLarge) { // it can never be stored
		return fmt.Errorf("%w: %w", errDropped, err)
	}
	return err
}

// goOn looks what the end of the loop means for the run. With Continue the loop is started again.
func (l *loop) goOn(ctx context.Context, end engine.ExternalOutcome) (engine.Verdict, error) {
	switch end.Kind {
	case outOfTurns:
		return engine.Ended, l.run.ReachedLimit(engine.LimitTurns)
	case failed:
		return engine.Ended, errFailed
	}
	steered, err := l.run.Steer(ctx)
	switch {
	case err != nil:
		return engine.Ended, err
	case steered:
		return engine.Continue, nil
	case end.Kind == finished:
		return l.run.Finish(ctx)
	case end.Kind == stopped && l.here && !l.run.Gained():
		// Nobody here told it to stop, and it would do the same again. Whether the holder before told it so, nobody knows.
		return engine.Ended, errNoGain
	}
	return engine.Continue, nil
}
