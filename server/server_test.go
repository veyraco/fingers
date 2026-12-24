package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/sim/kernel"
)

// play runs fn as a task on a virtual clock, with the loops of the server beside it.
func play(t *testing.T, until time.Duration, fn func(rt core.Runtime)) {
	t.Helper()
	w := kernel.New(1)
	rt, done := w.Runtime("copy"), false
	rt.Go("test", func() {
		fn(rt)
		done = true
	})
	if err := w.Run(until); err != nil {
		t.Fatal(err)
	}
	if !done {
		t.Fatalf("the test did not end in %v", until)
	}
}

// TestStartIsRefused: no copy works on stored state of another version, and none starts without a part it needs.
func TestStartIsRefused(t *testing.T) {
	r := newRig()
	r.version++
	if err := r.server(t, core.NewRuntime()).Start(t.Context()); !errors.Is(err, ErrContract) {
		t.Errorf("another version: %v", err)
	}
	if r.started {
		t.Error("the keeper claims shards all the same")
	}
	for name, drop := range map[string]func(*Deps){
		"no copy id":                   func(d *Deps) { d.Copy = core.CopyID{} },
		"no sweeper":                   func(d *Deps) { d.Sweeper.Store = nil },
		"a sweeper that does not ask":  func(d *Deps) { d.Sweeper.Ready = nil },
		"a sweeper that lists nothing": func(d *Deps) { d.Sweeper.Relist = nil },
		"nobody to tell":               func(d *Deps) { d.Alarm = nil },
		"no contract version":          func(d *Deps) { d.Contract = nil },
	} {
		d := newRig().deps(core.NewRuntime())
		drop(&d)
		if _, err := New(d); err == nil {
			t.Errorf("%s: the server was made", name)
		}
	}
}

// TestLoops: a copy looks for work every second and for old journals every ten minutes, tells once of each broken journal, and
// both loops end with the copy.
func TestLoops(t *testing.T) {
	r := newRig()
	play(t, time.Hour, func(rt core.Runtime) {
		s := r.server(t, rt)
		if err := s.Start(context.Background()); err != nil {
			t.Error(err)
			return
		}
		if err := s.Start(context.Background()); err == nil {
			t.Error("a second start was accepted")
		}
		rt.Sleep(10*time.Second + 500*time.Millisecond)
		if n := len(r.sweeps); n != 10 || r.sweeps[1]-r.sweeps[0] < time.Second {
			t.Errorf("%d sweeps in 10 s: %v", n, r.sweeps)
		}
		r.stats.Unreadable, r.stats.LastUnreadable = 2, "run 5"
		rt.Sleep(5 * time.Second)
		r.stats.Unreadable = 3
		rt.Sleep(5 * time.Second)
		r.stats.Unreadable = 2 // a look with an older number is no news
		rt.Sleep(5 * time.Second)
		if len(r.alarms) != 2 || r.alarms[0] != (Alarm{AlarmUnreadable, 2, "run 5"}) || r.alarms[1].New != 1 {
			t.Errorf("the alarms are %v", r.alarms)
		}
		rt.Sleep(20 * time.Minute)
		if n := len(r.journalSweeps); n != 2 {
			t.Errorf("%d sweeps of the journals in 20 minutes", n)
		}
		if err := s.Drain(context.Background()); err != nil {
			t.Error(err)
		}
		rt.Sleep(time.Second)
		before := len(r.sweeps)
		rt.Sleep(15 * time.Minute)
		if len(r.sweeps) != before || len(r.journalSweeps) != 2 {
			t.Error("a loop goes on after the end")
		}
	})
}

// TestDrain: the copy refuses new work while it gives its shards away, still looks for stops meanwhile, and waits for the
// records, but not for ever.
func TestDrain(t *testing.T) {
	for name, c := range map[string]struct {
		packed time.Duration // when the last record is written, from the end of the hand-over
		want   error
		took   time.Duration // the longest
	}{
		"the records are written": {4 * time.Second, nil, 10 * time.Second},
		"a record hangs":          {time.Hour, ErrNotPacked, 17 * time.Second},
	} {
		r := newRig()
		play(t, 2*time.Hour, func(rt core.Runtime) {
			s := r.server(t, rt)
			if err := s.Start(context.Background()); err != nil {
				t.Error(err)
				return
			}
			r.stats.Packing = 1
			r.drains = func() error {
				before := len(r.sweeps)
				rt.Sleep(5 * time.Second)
				if !r.refuses || s.notReady(context.Background()) != "draining" {
					t.Errorf("%s: the copy takes work while it gives its shards away", name)
				}
				if len(r.sweeps)-before < 4 {
					t.Errorf("%s: nobody looks for stops during the hand-over", name)
				}
				rt.Go("pack", func() {
					rt.Sleep(c.packed)
					r.stats.Packing = 0
				})
				return nil
			}
			began := rt.Steady()
			err := s.Drain(context.Background())
			if !errors.Is(err, c.want) {
				t.Errorf("%s: %v", name, err)
			}
			if took := rt.Steady() - began; took > c.took || took < 9*time.Second {
				t.Errorf("%s: the end took %v", name, took)
			}
		})
	}
}

// TestReadiness: a copy is ready when it can prove its lease and both stores answer, and many probes ask the stores once a
// second.
func TestReadiness(t *testing.T) {
	r := newRig()
	play(t, time.Minute, func(rt core.Runtime) {
		s := r.server(t, rt)
		expect := func(want string) {
			t.Helper()
			if got := s.notReady(context.Background()); got != want {
				t.Errorf("not ready because of %q, want %q", got, want)
			}
		}
		for range 5 {
			expect("")
		}
		if r.asked != 1 {
			t.Errorf("five probes asked the store %d times", r.asked)
		}
		r.stateErr = errPrivate
		expect("")
		rt.Sleep(readyFor)
		expect("run store")
		r.stateErr, r.journalErr = nil, errPrivate
		rt.Sleep(readyFor)
		expect("journal store")
		r.valid = false
		expect("lease")
		r.valid, r.journalErr = true, nil
		rt.Sleep(readyFor)
		expect("")
	})
}

// TestEndOfASweep: a sweep that hangs in its store ends with the copy.
func TestEndOfASweep(t *testing.T) {
	r := newRig()
	r.journalHangs = true
	play(t, time.Hour, func(rt core.Runtime) {
		s := r.server(t, rt)
		if err := s.Start(context.Background()); err != nil {
			t.Error(err)
			return
		}
		rt.Sleep(sweepJournals + time.Second)
		if len(r.journalSweeps) != 1 || r.journalFreed {
			t.Errorf("%d sweeps of the journals began, and one ended: %v", len(r.journalSweeps), r.journalFreed)
		}
		if err := s.Drain(context.Background()); err != nil {
			t.Error(err)
		}
		rt.Sleep(time.Second)
		if !r.journalFreed {
			t.Error("the sweep goes on after the end of the copy")
		}
	})
}

// TestHealth: /readyz answers 503 and why while the copy has no lease or ends, and /livez says yes all the time.
func TestHealth(t *testing.T) {
	r := newRig()
	play(t, time.Minute, func(rt core.Runtime) {
		s := r.server(t, rt)
		health := s.Health()
		expect := func(path string, status int, word string) {
			t.Helper()
			w := httptest.NewRecorder()
			health.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != status || w.Body.String() != word+"\n" {
				t.Errorf("%s: %d %q, want %d %q", path, w.Code, w.Body.String(), status, word)
			}
		}
		expect("/readyz", http.StatusOK, "ok")
		r.valid = false
		expect("/readyz", http.StatusServiceUnavailable, "lease")
		expect("/livez", http.StatusOK, "ok")
		r.valid = true
		if err := s.Drain(context.Background()); err != nil {
			t.Error(err)
		}
		expect("/readyz", http.StatusServiceUnavailable, "draining")
		expect("/livez", http.StatusOK, "ok")
	})
}
