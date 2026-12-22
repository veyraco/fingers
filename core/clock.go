package core

import "time"

// Clock gives the two kinds of time the engine uses (FG29). Now is the wall clock
// and is for display only: no rule of the engine depends on it. Steady is monotonic
// and keeps counting while the machine sleeps; leases, waits and limits are measured
// on it, so that an engine copy that slept knows its lease is over.
type Clock interface {
	// Now returns the wall clock time. For display and for record fields only.
	Now() time.Time
	// Steady returns the time since a fixed moment of this process. It never goes
	// back and it counts the time the machine was suspended.
	Steady() time.Duration
}

// Runtime is the only source of time and concurrency for code that runs under the
// simulator (FG29). The real implementation (NewRuntime) uses
// goroutines and channels; the simulated one runs one task at a time from a seed, so
// that a failing schedule can be replayed. Code under the runtime rule of
// CONTRIBUTING.md starts no goroutine, reads no clock and uses no channel of its own.
type Runtime interface {
	Clock
	// Go starts fn as a task of its own. The name appears in traces and profiles.
	Go(name string, fn func())
	// Sleep blocks the calling task for d on the steady clock.
	Sleep(d time.Duration)
	// After runs fn as a task of its own once d has passed on the steady clock.
	// cancel stops it and reports whether it did: false means fn has started.
	After(d time.Duration, fn func()) (cancel func() bool)
	// NewQueue returns a queue that holds up to capacity values (at least 1). Queues
	// are the only way tasks pass values to each other.
	NewQueue(capacity int) Queue
	// Point marks a named place where the simulator may kill, freeze or delay the
	// calling task. The real runtime does nothing here.
	Point(name string)
}

// FailPoint is implemented by a Runtime whose points can be made to fail (FG30). The
// simulated runtime returns the failure a scenario set for the point; the real one has
// no such method.
type FailPoint interface {
	// PointErr is Point for a place that can fail. It returns a non-nil error when
	// the place is to fail now.
	PointErr(name string) error
}

// PointErr marks a named place that can fail: on a Runtime that is a FailPoint it
// returns that runtime's answer, on any other it calls Point and returns nil.
func PointErr(rt Runtime, name string) error {
	if f, ok := rt.(FailPoint); ok {
		return f.PointErr(name)
	}
	rt.Point(name)
	return nil
}

// Queue passes values between the tasks of one Runtime (FG29). It
// is first in, first out, and safe for any number of tasks.
type Queue interface {
	// Put adds v without waiting. It returns false when the queue is full.
	Put(v any) bool
	// Take removes the oldest value, waiting up to timeout on the steady clock for
	// one to arrive. A negative timeout waits for ever; zero does not wait. ok is
	// false when the time passed without a value.
	Take(timeout time.Duration) (v any, ok bool)
	// Len returns the number of values waiting.
	Len() int
}
