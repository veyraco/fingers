package kernel

import (
	"encoding/binary"
	"io"
	"math/rand/v2"
	"time"

	"github.com/veyraco/fingers/core"
)

// startOfTime is the wall clock at the start of every run, in seconds since 1970:
// 2026-01-01 00:00:00 UTC. The wall clock is for display only, so one fixed value keeps
// every trace and record the same from run to run.
const startOfTime = 1_767_225_600

// simRuntime is the core.Runtime of one group of a World.
type simRuntime struct{ g *group }

var (
	_ core.Runtime       = (*simRuntime)(nil)
	_ core.EntropySource = (*simRuntime)(nil)
	_ core.Queue         = (*queue)(nil)
)

// Now returns the simulated wall clock: the fixed start plus the true time of the run.
func (r *simRuntime) Now() time.Time {
	return time.Unix(startOfTime, 0).UTC().Add(r.g.w.now)
}

// Steady returns the steady clock of the group. It starts at zero, runs at the group's
// skew and counts while the group is frozen.
func (r *simRuntime) Steady() time.Duration { return r.g.steady() }

// Go starts fn as a task of the group. The task runs when the scheduler chooses it,
// never before the caller gives the processor back.
func (r *simRuntime) Go(name string, fn func()) {
	w := r.g.w
	if w.closed || r.g.killed {
		return
	}
	w.spawn(r.g, name, fn)
}

// Sleep blocks the calling task for d on the steady clock of the group. It is a
// scheduling point even when d is zero or less.
func (r *simRuntime) Sleep(d time.Duration) {
	w := r.g.w
	t := w.blocking("Sleep")
	t.op, t.arg = evSleep, ""
	if d > 0 {
		w.wakeAfter(r.g, t, d)
	} else {
		w.makeReady(t)
	}
	t.park()
}

// After runs fn as a task of the group once d has passed on its steady clock. cancel
// reports true when fn will never run.
func (r *simRuntime) After(d time.Duration, fn func()) (cancel func() bool) {
	g := r.g
	w := g.w
	if w.closed || g.killed {
		return func() bool { return false }
	}
	w.seq++
	tm := &timer{due: g.steady() + min(max(d, 0), horizon), seq: w.seq, g: g, fn: fn, name: "after"}
	g.timers.push(tm)
	return func() bool {
		if tm.dead {
			return false
		}
		if tm.child == nil {
			tm.dead = true
			return true
		}
		if t := tm.child; t.state == taskNew {
			// The timer fired, but the task has not run a step yet: take it back.
			tm.dead = true
			t.state = taskDone
			w.ready = withoutTask(w.ready, t)
			t.g.held = withoutTask(t.g.held, t)
			return true
		}
		return false
	}
}

// withoutTask removes one task from a list, in place and in order.
func withoutTask(list []*task, gone *task) []*task {
	kept := list[:0]
	for _, t := range list {
		if t != gone {
			kept = append(kept, t)
		}
	}
	clear(list[len(kept):])
	return kept
}

// NewQueue returns a queue that holds up to capacity values, at least one.
func (r *simRuntime) NewQueue(capacity int) core.Queue {
	return &queue{w: r.g.w, capacity: max(capacity, 1)}
}

// Point is a scheduling point with a name. The scheduler may run other tasks here, and
// the fault that OnPoint set for the group and the name happens here. Outside a task it
// does nothing.
func (r *simRuntime) Point(name string) { _ = r.g.w.point(r.g, name, false) }

// PointErr is Point for a place that can fail: it returns ErrInjected when a Fail fault
// happens here.
func (r *simRuntime) PointErr(name string) error { return r.g.w.point(r.g, name, true) }

// Entropy returns the random bytes of the group. They follow from the seed and the
// group's name alone, so the ids a copy makes do not depend on what other copies do.
func (r *simRuntime) Entropy() io.Reader {
	g := r.g
	if g.entropy == nil {
		var key [32]byte
		src := rand.NewPCG(g.w.seed, streamEntropy)
		for i := 0; i < len(key); i += 8 {
			binary.LittleEndian.PutUint64(key[i:], src.Uint64())
		}
		for i := 0; i < len(g.name); i++ {
			key[i%len(key)] ^= g.name[i]
			key[(i+11)%len(key)] += byte(i) + g.name[i]
		}
		g.entropy = rand.NewChaCha8(key)
	}
	return g.entropy
}

// queue is the core.Queue of a World: first in, first out, with takers served in the
// order they came.
type queue struct {
	w        *World
	capacity int
	buf      []any
	head     int     // index of the oldest value in buf
	waiters  []*task // tasks blocked in Take; there are none while a value waits
}

// Len returns the number of values waiting.
func (q *queue) Len() int { return len(q.buf) - q.head }

// Put adds v without waiting and reports false when the queue is full. A task that waits
// in Take gets the value at once and becomes ready. Put is not a scheduling point.
func (q *queue) Put(v any) bool {
	w := q.w
	if w.closed {
		return false
	}
	if len(q.waiters) > 0 {
		t := q.waiters[0]
		q.drop(t)
		t.q = nil
		t.got, t.gotOK = v, true
		w.wake(t)
		return true
	}
	if q.Len() >= q.capacity {
		return false
	}
	q.buf = append(q.buf, v)
	return true
}

// Take removes the oldest value. With a timeout of zero it does not wait and is not a
// scheduling point. Otherwise it is one: the task waits for a value up to timeout on the
// steady clock of its group, for ever when timeout is negative.
func (q *queue) Take(timeout time.Duration) (any, bool) {
	w := q.w
	if timeout == 0 {
		if q.Len() == 0 {
			return nil, false
		}
		return q.pop(), true
	}
	t := w.blocking("Queue.Take")
	t.op, t.arg = evTake, ""
	if q.Len() > 0 {
		v := q.pop()
		w.makeReady(t)
		t.park()
		return v, true
	}
	q.waiters = append(q.waiters, t)
	t.q = q
	t.got, t.gotOK = nil, false
	if timeout > 0 {
		w.wakeAfter(t.g, t, timeout)
	} else {
		t.state = taskWaiting
	}
	t.park()
	v, ok := t.got, t.gotOK
	t.got, t.gotOK = nil, false
	return v, ok
}

// pop removes and returns the oldest value. The queue must not be empty.
func (q *queue) pop() any {
	v := q.buf[q.head]
	q.buf[q.head] = nil
	q.head++
	switch {
	case q.head == len(q.buf):
		q.buf, q.head = q.buf[:0], 0
	case q.head >= 32 && q.head*2 >= len(q.buf):
		n := copy(q.buf, q.buf[q.head:])
		clear(q.buf[n:])
		q.buf, q.head = q.buf[:n], 0
	}
	return v
}

// drop removes a task from the takers that wait.
func (q *queue) drop(gone *task) { q.waiters = withoutTask(q.waiters, gone) }
