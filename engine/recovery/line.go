package recovery

import (
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// first is the turn of short questions that everything else waits for. It comes before the priorities of FG44.
const first core.Priority = 0

// slots is the number of turns a line knows: the priorities of FG44, once for every number of takeovers of a run that is
// taken up alone (aloneTurn).
const slots = int(core.PriorityBackground+1) * int(runstate.MaxTries)

// aloneTurn is the turn of a run that is taken up alone: after all runs with fewer takeovers, and among those with as many
// by its priority.
func aloneTurn(tries int16, p core.Priority) core.Priority {
	n := min(max(int(tries-runstate.AloneFrom), 0), int(runstate.MaxTries)-1)
	return core.Priority(n*int(core.PriorityBackground+1)) + min(p, core.PriorityBackground)
}

// line gives the runs of all shards their turn, the most urgent first (FG30, FG44). Runs of one priority go in the order in
// which they came.
type line struct {
	rt    core.Runtime
	size  int               // how many tasks work on it at most
	broke func(what string) // is told about a panic

	mu      sync.Mutex // never held while a job runs
	waiting [slots][]func()
	workers int
}

// each does something for each of n things and returns when all of it is done. A panic ends the work on one thing.
func (l *line) each(n int, turn func(i int) core.Priority, do func(i int)) {
	if n == 0 {
		return
	}
	done, left := l.rt.NewQueue(1), n
	l.mu.Lock()
	for i := range n {
		p := min(int(turn(i)), slots-1)
		l.waiting[p] = append(l.waiting[p], func() {
			defer func() {
				l.mu.Lock()
				left--
				last := left == 0
				l.mu.Unlock()
				if last {
					done.Put(nil)
				}
			}()
			do(i)
		})
	}
	hire := min(n, l.size-l.workers)
	l.workers += hire
	l.mu.Unlock()
	for range hire {
		l.rt.Go("recovery/run", l.work)
	}
	done.Take(-1)
}

// work is a task of the line. It ends when nobody waits.
func (l *line) work() {
	for {
		job := l.next()
		if job == nil {
			return
		}
		l.guarded(job)
	}
}

func (l *line) next() func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for p := range l.waiting {
		if jobs := l.waiting[p]; len(jobs) > 0 {
			job := jobs[0]
			jobs[0], l.waiting[p] = nil, jobs[1:]
			return job
		}
	}
	l.workers--
	return nil
}

func (l *line) guarded(job func()) {
	defer func() {
		if v := recover(); v != nil {
			l.broke(fmt.Sprintf("recovery: panic: %v\n%s", v, debug.Stack()))
		}
	}()
	job()
}

func (l *line) length() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for p := range l.waiting {
		n += len(l.waiting[p])
	}
	return n
}

// pace spreads the questions that models are asked again after a takeover (FG30). A provider that has just lost the
// requests of a whole copy must not get all of them back in one moment.
type pace struct {
	rt        core.Runtime
	perSecond int // for all copies together

	mu     sync.Mutex
	copies int
	next   time.Duration // when the next question may go out, on the steady clock
}

// share says how many copies share the rate.
func (p *pace) share(copies int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.copies = max(copies, 1)
}

// slot returns when one more question may go out. The slots of a copy have the same distance, so in no stretch of time
// more go out than its part of the rate, plus one.
func (p *pace) slot() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	at := max(p.next, p.rt.Steady())
	p.next = at + time.Second*time.Duration(p.copies)/time.Duration(p.perSecond)
	return at
}
