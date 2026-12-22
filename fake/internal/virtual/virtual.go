// Package virtual is a small core.Runtime with virtual time, for the tests of package fake and for the scenario player.
//
// Tasks run one at a time, in the order in which they became ready, and time moves only when no task can run. So a
// test that waits for minutes ends at once and always gives the same result. It explores no schedules and measures
// nothing: that is the work of sim/kernel, which picks the next task at random. The scenarios of conformance/loop need
// the one plain order, because their files hold exactly one. PointErr is the kernel's rule for points that can fail.
package virtual

import (
	"cmp"
	"io"
	"iter"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
)

// World owns the time and the tasks of one test. It is used by one goroutine.
type World struct {
	// OnPoint, when it is set, is called at every named point with the copy's name. Point drops the error it
	// returns; PointErr hands it on.
	OnPoint func(copy, point string) error
	// Limit, when it is set, ends Run before time passes it.
	Limit time.Duration

	now     time.Duration
	seq     int
	ready   []*task
	tasks   []*task
	timers  []*timer // by due time, then by age
	current *task
	halted  bool
	closed  bool
}

// Copy is the runtime of one process of a World: an engine copy, or a machine on the other side of a port.
type Copy struct {
	w       *World
	name    string
	killed  bool
	entropy io.Reader
}

var (
	_ core.Runtime       = (*Copy)(nil)
	_ core.EntropySource = (*Copy)(nil)
)

type task struct {
	c      *Copy
	yield  func(struct{}) bool
	resume func() (struct{}, bool)
	stop   func()
	ended  bool
}

type timer struct {
	due  time.Duration
	seq  int
	dead bool
	fire func()
}

// unwound ends a task that is still waiting when its World ends.
type unwound struct{}

// New returns a World at time zero.
func New() *World { return &World{} }

// Copy returns the runtime of a new process.
func (w *World) Copy(name string) *Copy { return &Copy{w: w, name: name} }

// Halt ends Run after the current step, whatever else could still run.
func (w *World) Halt() { w.halted = true }

// Run runs main as a task of the copy and everything it starts, until no task can go on, Halt is called or Limit is
// reached. It reports whether main came to its end; false means it still waits for something.
func (w *World) Run(c *Copy, main func()) (ended bool) {
	first := w.spawn(c, main)
	for !w.halted && (len(w.ready) > 0 || w.fire()) {
		if len(w.ready) == 0 {
			continue
		}
		t := w.ready[0]
		w.ready = w.ready[1:]
		if t.ended || t.c.killed {
			continue
		}
		w.step(t, func() {
			if _, more := t.resume(); !more {
				t.ended = true
			}
		})
	}
	ended = first.ended
	w.closed = true
	for _, t := range w.tasks {
		if !t.ended {
			t.ended = true
			w.step(t, t.stop)
		}
	}
	return ended
}

func (w *World) step(t *task, run func()) {
	w.current = t
	run()
	w.current = nil
}

func (w *World) spawn(c *Copy, fn func()) *task {
	t := &task{c: c}
	t.resume, t.stop = iter.Pull(func(yield func(struct{}) bool) {
		defer func() {
			if reason := recover(); reason != nil {
				if _, ok := reason.(unwound); !ok {
					panic(reason)
				}
			}
		}()
		t.yield = yield
		fn()
	})
	w.tasks = append(w.tasks, t)
	w.ready = append(w.ready, t)
	return t
}

// at runs fire once virtual time has reached due.
func (w *World) at(due time.Duration, fire func()) *timer {
	w.seq++
	t := &timer{due: due, seq: w.seq, fire: fire}
	i, _ := slices.BinarySearchFunc(w.timers, t, func(a, b *timer) int {
		return cmp.Or(cmp.Compare(a.due, b.due), cmp.Compare(a.seq, b.seq))
	})
	w.timers = slices.Insert(w.timers, i, t)
	return t
}

// fire moves time to the next timer and runs it. It reports false when there is none, or none before the limit.
func (w *World) fire() bool {
	for len(w.timers) > 0 {
		t := w.timers[0]
		w.timers = w.timers[1:]
		if t.dead {
			continue
		}
		if w.Limit > 0 && t.due > w.Limit {
			return false
		}
		t.dead = true
		w.now = max(w.now, t.due)
		t.fire()
		return true
	}
	return false
}

// park gives the processor back until something makes the task ready.
func (w *World) park() {
	if !w.current.yield(struct{}{}) {
		panic(unwound{})
	}
}

// Kill ends the copy like a process that dies: none of its tasks runs another step.
func (c *Copy) Kill() { c.killed = true }

// Now returns a wall clock that starts at a fixed moment.
func (c *Copy) Now() time.Time { return time.Unix(1_767_225_600, 0).UTC().Add(c.w.now) }

// Steady returns the time since the World began.
func (c *Copy) Steady() time.Duration { return c.w.now }

// Go starts fn as a task of the copy.
func (c *Copy) Go(_ string, fn func()) {
	if !c.w.closed && !c.killed {
		c.w.spawn(c, fn)
	}
}

// Sleep lets every other task run and returns after d.
func (c *Copy) Sleep(d time.Duration) {
	w, t := c.w, c.w.current
	if d <= 0 {
		w.ready = append(w.ready, t)
	} else {
		w.at(w.now+d, func() { w.ready = append(w.ready, t) })
	}
	w.park()
}

// After runs fn as a task of the copy after d.
func (c *Copy) After(d time.Duration, fn func()) (cancel func() bool) {
	t := c.w.at(c.w.now+max(d, 0), func() { c.Go("after", fn) })
	return func() bool {
		stopped := !t.dead
		t.dead = true
		return stopped
	}
}

// NewQueue returns a queue between the tasks of the World.
func (c *Copy) NewQueue(capacity int) core.Queue { return &queue{w: c.w, capacity: max(capacity, 1)} }

// Point is a named place; see World.OnPoint.
func (c *Copy) Point(name string) { _ = c.PointErr(name) }

// PointErr is Point for a place that can fail.
func (c *Copy) PointErr(name string) error {
	if c.w.OnPoint == nil || c.w.closed {
		return nil
	}
	err := c.w.OnPoint(c.name, name)
	if c.killed {
		c.w.park()
	}
	return err
}

// Entropy returns bytes that follow from the copy's name alone.
func (c *Copy) Entropy() io.Reader {
	if c.entropy == nil {
		var seed [32]byte
		copy(seed[:], c.name)
		c.entropy = rand.NewChaCha8(seed)
	}
	return c.entropy
}

type queue struct {
	w        *World
	capacity int
	values   []any
	takers   []*taker
}

type taker struct {
	t       *task
	value   any
	ok      bool
	timeout *timer
}

func (q *queue) Len() int { return len(q.values) }

func (q *queue) Put(v any) bool {
	if len(q.takers) > 0 {
		first := q.takers[0]
		q.takers = q.takers[1:]
		first.value, first.ok = v, true
		if first.timeout != nil {
			first.timeout.dead = true
		}
		q.w.ready = append(q.w.ready, first.t)
		return true
	}
	if len(q.values) >= q.capacity {
		return false
	}
	q.values = append(q.values, v)
	return true
}

func (q *queue) Take(timeout time.Duration) (any, bool) {
	if len(q.values) > 0 {
		v := q.values[0]
		q.values = q.values[1:]
		return v, true
	}
	if timeout == 0 {
		return nil, false
	}
	w := q.w
	me := &taker{t: w.current}
	if timeout > 0 {
		me.timeout = w.at(w.now+timeout, func() {
			q.takers = slices.DeleteFunc(q.takers, func(other *taker) bool { return other == me })
			w.ready = append(w.ready, me.t)
		})
	}
	q.takers = append(q.takers, me)
	w.park()
	return me.value, me.ok
}
