package engine

import (
	"context"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine/internal/halting"
	"github.com/veyraco/fingers/port"
)

// halted says why a run must not go on. A higher reason wins.
type halted uint8

const (
	notHalted halted = iota
	byStop           // a person stopped the run: nothing starts any more, and what is there is written (FG54)
	byLoss           // the shard is gone: nothing is written any more (FG29)
)

// halt is the one place that says that a run must not go on. The run's own task may sit in a model step, in a tool or in
// a wait when the word comes, so whoever brings it ends the contexts and wakes the waits from here.
//
// A context that it ends says why (context.Cause): port.ErrStopped or port.ErrLost. An adapter acts on that, so every
// context on the way to a tool or a sandbox is derived from work, or ends with it. A context keeps its first cause: after
// a loss a stop is not heard any more, and a stop that was heard before a loss stays one. That stop was stored, so the
// next holder ends the run as stopped and does not ask for the command again.
type halt struct {
	work     context.Context // ends with a stop and with a loss: model steps, hooks and tools run under it
	endWork  context.CancelCauseFunc
	write    context.Context // ends with a loss only: writes run under it
	endWrite context.CancelCauseFunc

	mu       sync.Mutex // never held while a waiter is called
	reason   halted
	waiters  []waiter
	nextWait int
}

type waiter struct {
	id int
	fn func(halted)
}

func newHalt(parent context.Context) *halt {
	h := &halt{}
	h.write, h.endWrite = context.WithCancelCause(parent)
	h.work, h.endWork = context.WithCancelCause(h.write)
	return h
}

// set halts the run. The first word for a reason counts.
func (h *halt) set(reason halted) {
	h.mu.Lock()
	if reason <= h.reason {
		h.mu.Unlock()
		return
	}
	h.reason = reason
	waiters := append([]waiter(nil), h.waiters...)
	// The contexts end under the lock, so that their causes come in the order of the words: a stop that was taken before a
	// loss cannot end a context after it, and the other way round.
	if reason == byLoss {
		h.endWrite(reason.cause()) // work is a child of write and ends with the same cause
	} else {
		h.endWork(reason.cause())
	}
	h.mu.Unlock()
	for _, w := range waiters {
		w.fn(reason)
	}
}

func (h *halt) why() halted {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reason
}

func (h *halt) stopped() bool { return h.why() == byStop }
func (h *halt) lost() bool    { return h.why() == byLoss }

// err returns the error that stands for the reason, nil while the run goes on.
func (h *halt) err() error { return h.why().cause() }

// cause returns the error that stands for the reason, nil for notHalted.
func (r halted) cause() error {
	switch r {
	case byStop:
		return port.ErrStopped
	case byLoss:
		return port.ErrLost
	}
	return nil
}

// on calls fn when the run is halted, at once when it is already, and again when a loss follows a stop. It must not wait.
func (h *halt) on(fn func(halted)) (off func()) {
	h.mu.Lock()
	h.nextWait++
	id := h.nextWait
	h.waiters = append(h.waiters, waiter{id, fn})
	reason := h.reason
	h.mu.Unlock()
	if reason != notHalted {
		fn(reason)
	}
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		for i, w := range h.waiters {
			if w.id == id {
				h.waiters = append(h.waiters[:i:i], h.waiters[i+1:]...)
				return
			}
		}
	}
}

// close ends the contexts when the run is over. Their cause is then neither a stop nor a loss.
func (h *halt) close() {
	h.endWork(nil)
	h.endWrite(nil)
}

var _ halting.Run = (*actor)(nil)

// OnHalt implements halting.Run: fn gets the cause when the run is halted, as a waiter of halt.on does. What is done for
// a run under a context of its own, not one of halt, takes the cause from here (engine/sandbox, repeat).
func (a *actor) OnHalt(fn func(cause error)) (off func()) {
	return a.halt.on(func(why halted) { fn(why.cause()) })
}

// sleep waits for d, or until the run is halted. It returns the reason.
func (h *halt) sleep(rt core.Runtime, d time.Duration) error {
	q := rt.NewQueue(1)
	defer h.on(func(halted) { q.Put(nil) })()
	q.Take(max(d, 0))
	return h.err()
}

// bounded calls fn with a context that ends after d.
func bounded(rt core.Runtime, parent context.Context, d time.Duration, fn func(context.Context) error) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer rt.After(d, cancel)()
	return fn(ctx)
}
