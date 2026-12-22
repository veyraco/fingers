package core

import (
	"bytes"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

func TestQueueIsFirstInFirstOutAndBounded(t *testing.T) {
	rt := NewRuntime()
	q := rt.NewQueue(2)
	if !q.Put("a") || !q.Put("b") {
		t.Fatal("a queue of two refused its first two values")
	}
	if q.Put("c") {
		t.Fatal("a full queue accepted a value")
	}
	if q.Len() != 2 {
		t.Fatalf("Len() = %d, want 2", q.Len())
	}
	if v, ok := q.Take(0); !ok || v != "a" {
		t.Fatalf("Take(0) = %v, %v; want a, true", v, ok)
	}
	if v, ok := q.Take(-1); !ok || v != "b" {
		t.Fatalf("Take(-1) = %v, %v; want b, true", v, ok)
	}
	if v, ok := q.Take(0); ok {
		t.Fatalf("Take(0) on an empty queue gave %v", v)
	}
	if !q.Put("d") {
		t.Fatal("the queue stayed full after its values were taken")
	}
}

func TestQueueHoldsAtLeastOneValue(t *testing.T) {
	q := NewRuntime().NewQueue(0)
	if !q.Put(1) {
		t.Fatal("a queue made with capacity 0 holds nothing")
	}
	if q.Put(2) {
		t.Fatal("a queue made with capacity 0 holds more than one value")
	}
}

func TestQueueTakeWaitsOnTheSteadyClock(t *testing.T) {
	rt := NewRuntime()
	q := rt.NewQueue(1)
	before := rt.Steady()
	if v, ok := q.Take(40 * time.Millisecond); ok {
		t.Fatalf("Take on an empty queue gave %v", v)
	}
	if waited := rt.Steady() - before; waited < 40*time.Millisecond {
		t.Fatalf("Take(40ms) came back after %v", waited)
	}
}

func TestQueueTakeWakesWhenAValueArrives(t *testing.T) {
	rt := NewRuntime()
	q := rt.NewQueue(1)
	rt.Go("put", func() {
		rt.Sleep(20 * time.Millisecond)
		q.Put("late")
	})
	before := rt.Steady()
	v, ok := q.Take(30 * time.Second)
	if !ok || v != "late" {
		t.Fatalf("Take = %v, %v; want late, true", v, ok)
	}
	if waited := rt.Steady() - before; waited > 20*time.Second {
		t.Fatalf("Take woke after %v, long after the value arrived", waited)
	}
}

func TestSleepWaitsOnTheSteadyClock(t *testing.T) {
	rt := NewRuntime()
	before := rt.Steady()
	rt.Sleep(40 * time.Millisecond)
	if slept := rt.Steady() - before; slept < 40*time.Millisecond {
		t.Fatalf("Sleep(40ms) came back after %v", slept)
	}
	rt.Sleep(0)
	rt.Sleep(-time.Second) // must come back at once
}

func TestAfterRunsTheTaskOnce(t *testing.T) {
	rt := NewRuntime()
	ran := rt.NewQueue(4)
	before := rt.Steady()
	cancel := rt.After(30*time.Millisecond, func() { ran.Put(rt.Steady()) })
	v, ok := ran.Take(30 * time.Second)
	if !ok {
		t.Fatal("the task did not run")
	}
	if waited := v.(time.Duration) - before; waited < 30*time.Millisecond {
		t.Fatalf("the task ran after %v, before its time", waited)
	}
	if cancel() {
		t.Fatal("cancel reported that it stopped a task that had run")
	}
	if _, again := ran.Take(50 * time.Millisecond); again {
		t.Fatal("the task ran twice")
	}
}

func TestAfterCanBeCancelled(t *testing.T) {
	rt := NewRuntime()
	var ran atomic.Bool
	cancel := rt.After(50*time.Millisecond, func() { ran.Store(true) })
	if !cancel() {
		t.Fatal("cancel did not stop a task that was 50 ms away")
	}
	if cancel() {
		t.Fatal("the second cancel reported that it stopped the task")
	}
	rt.Sleep(120 * time.Millisecond)
	if ran.Load() {
		t.Fatal("a cancelled task ran")
	}
}

func TestAfterWithNoWaitRunsAtOnce(t *testing.T) {
	rt := NewRuntime()
	ran := rt.NewQueue(1)
	rt.After(-time.Second, func() { ran.Put(true) })
	if _, ok := ran.Take(30 * time.Second); !ok {
		t.Fatal("a task with a wait below zero did not run")
	}
}

func TestPointDoesNothingInARealProcess(t *testing.T) {
	NewRuntime().Point("engine.before_journal_1")
}

// plainRuntime hides the Entropy method of the runtime it wraps.
type plainRuntime struct{ Runtime }

// seededRuntime gives its own random bytes, as the simulated runtime does.
type seededRuntime struct {
	Runtime
	seed io.Reader
}

func (r seededRuntime) Entropy() io.Reader { return r.seed }

func TestEntropyOf(t *testing.T) {
	var buf [16]byte
	for name, rt := range map[string]Runtime{"real": NewRuntime(), "without its own": plainRuntime{NewRuntime()}} {
		if _, err := io.ReadFull(EntropyOf(rt), buf[:]); err != nil {
			t.Fatalf("%s runtime: %v", name, err)
		}
	}
	seed := bytes.NewReader([]byte("0123456789abcdef"))
	if _, err := io.ReadFull(EntropyOf(seededRuntime{NewRuntime(), seed}), buf[:]); err != nil {
		t.Fatal(err)
	}
	if string(buf[:]) != "0123456789abcdef" {
		t.Fatalf("EntropyOf did not use the runtime's own bytes: %q", buf[:])
	}
}
