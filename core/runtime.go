package core

import (
	"context"
	"crypto/rand"
	"io"
	"runtime/pprof"
	"sync"
	"time"
)

// steadySlice is the longest single wait of the real runtime. A wait is measured on
// the steady clock, but the timers of the Go runtime stop while the machine is
// suspended; by waiting in slices and reading the steady clock in between, a timer is
// at most one slice late after a suspend (FG29).
const steadySlice = time.Second

// SystemClock returns the clock of this machine: the wall clock, and the steady clock
// that counts sleep (FG29; see SteadyCountsSleep).
func SystemClock() Clock { return systemClock{} }

// NewRuntime returns the real Runtime: tasks are goroutines, queues are channels and
// time is the system clock (FG29). Its values are safe for use by any number of tasks.
func NewRuntime() Runtime { return realRuntime{} }

// EntropySource is implemented by a Runtime that gives its own random bytes (FG29). The
// simulated runtime returns seeded bytes, so that a seed replays the same ids; the real one
// returns the generator of the operating system.
type EntropySource interface {
	// Entropy returns the reader random bytes are taken from.
	Entropy() io.Reader
}

// EntropyOf returns the random bytes of rt: its own when rt is an EntropySource,
// otherwise the generator of the operating system.
func EntropyOf(rt Runtime) io.Reader {
	if src, ok := rt.(EntropySource); ok {
		return src.Entropy()
	}
	return rand.Reader
}

// systemClock is the clock of this machine.
type systemClock struct{}

// Now returns the wall clock time.
func (systemClock) Now() time.Time { return time.Now() }

// Steady returns the steady time of this process.
func (systemClock) Steady() time.Duration { return processSteady.read() }

// realRuntime is the Runtime of a real process.
type realRuntime struct{ systemClock }

// Go starts fn in a goroutine labelled with the task name for profiles.
func (realRuntime) Go(name string, fn func()) {
	go pprof.Do(context.Background(), pprof.Labels("task", name), func(context.Context) { fn() })
}

// Sleep blocks the calling goroutine until d has passed on the steady clock.
func (r realRuntime) Sleep(d time.Duration) {
	if d <= 0 {
		return
	}
	deadline := r.Steady() + d
	for {
		left := deadline - r.Steady()
		if left <= 0 {
			return
		}
		time.Sleep(min(left, steadySlice))
	}
}

// After runs fn in a goroutine of its own once d has passed on the steady clock.
func (r realRuntime) After(d time.Duration, fn func()) (cancel func() bool) {
	d = max(d, 0)
	t := &steadyTimer{clock: r, deadline: r.Steady() + d, fn: fn}
	// fire takes the lock first, so it cannot see the timer field before it is set.
	t.mu.Lock()
	t.timer = time.AfterFunc(min(d, steadySlice), t.fire)
	t.mu.Unlock()
	return t.cancel
}

// NewQueue returns a queue backed by a channel.
func (r realRuntime) NewQueue(capacity int) Queue {
	return &chanQueue{clock: r, ch: make(chan any, max(capacity, 1))}
}

// Point does nothing in a real process.
func (realRuntime) Point(string) {}

// Entropy returns the generator of the operating system.
func (realRuntime) Entropy() io.Reader { return rand.Reader }

// steadyTimer is one pending After call.
type steadyTimer struct {
	mu       sync.Mutex
	clock    Clock
	deadline time.Duration
	fn       func()
	timer    *time.Timer
	done     bool // fn has started or the timer was cancelled
}

// fire runs when a slice of the wait is over: it waits again when the steady clock
// has not reached the deadline, and runs fn otherwise.
func (t *steadyTimer) fire() {
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return
	}
	if left := t.deadline - t.clock.Steady(); left > 0 {
		t.timer.Reset(min(left, steadySlice))
		t.mu.Unlock()
		return
	}
	t.done = true
	t.mu.Unlock()
	t.fn()
}

// cancel stops the timer. It reports false when fn has already started.
func (t *steadyTimer) cancel() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return false
	}
	t.done = true
	t.timer.Stop()
	return true
}

// chanQueue is a Queue backed by a buffered channel.
type chanQueue struct {
	clock Clock
	ch    chan any
}

// Put adds v when there is room.
func (q *chanQueue) Put(v any) bool {
	select {
	case q.ch <- v:
		return true
	default:
		return false
	}
}

// Take removes the oldest value, waiting up to timeout on the steady clock.
func (q *chanQueue) Take(timeout time.Duration) (any, bool) {
	if timeout < 0 {
		return <-q.ch, true
	}
	select {
	case v := <-q.ch:
		return v, true
	default:
	}
	if timeout == 0 {
		return nil, false
	}
	deadline := q.clock.Steady() + timeout
	timer := time.NewTimer(min(timeout, steadySlice))
	defer timer.Stop()
	for {
		select {
		case v := <-q.ch:
			return v, true
		case <-timer.C:
			left := deadline - q.clock.Steady()
			if left <= 0 {
				// One last look: a value may have arrived together with the deadline.
				select {
				case v := <-q.ch:
					return v, true
				default:
					return nil, false
				}
			}
			timer.Reset(min(left, steadySlice))
		}
	}
}

// Len returns the number of values waiting.
func (q *chanQueue) Len() int { return len(q.ch) }
