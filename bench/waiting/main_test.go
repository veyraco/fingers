package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/bench/internal/sched"
	"github.com/veyraco/fingers/core"
)

// The bound of 30 s holds from the death of a run's own copy, and that of the shards from the last death. A mix-up of the two
// would hide a run that waited too long.
func TestARunWaitsFromTheDeathOfItsOwnCopy(t *testing.T) {
	one, two, both := core.RunID{1}, core.RunID{2}, core.RunID{3}
	d := &deaths{runs: map[core.RunID]*lostRun{}}
	d.asked(5*time.Second, one) // before any death
	d.died(10*time.Second, []core.RunID{one, both})
	d.died(15*time.Second, []core.RunID{two, both}) // it had not come back, so it waits since the first
	d.asked(22*time.Second, one)
	d.asked(24*time.Second, one) // the next turn
	d.asked(27*time.Second, two)
	if n := d.missing(); n != 1 {
		t.Errorf("%d runs are missing, want 1", n)
	}
	d.asked(31*time.Second, both)
	own, last := d.waits()
	slices.Sort(own)
	slices.Sort(last)
	if want := []time.Duration{12 * time.Second, 12 * time.Second, 21 * time.Second}; !slices.Equal(own, want) {
		t.Errorf("from the own death: %v, want %v", own, want)
	}
	if want := []time.Duration{7 * time.Second, 12 * time.Second, 16 * time.Second}; !slices.Equal(last, want) {
		t.Errorf("from the last death: %v, want %v", last, want)
	}
}

// A number that does not fit its type would be cut without a word, and the result would be that of another installation.
func TestCheckRefusesWhatDoesNotFitItsType(t *testing.T) {
	for _, c := range []struct {
		shards, handover, copies int
		fits                     bool
	}{
		{1024, 64, 4, true}, {65535, 65535, 255, true}, {1, 1, 1, true}, {65536, 64, 4, false}, {1024, 65536, 4, false},
		{1024, 64, 256, false}, {0, 64, 4, false}, {1024, 0, 4, false}, {1024, 64, 0, false},
	} {
		o := options{shards: c.shards, handoverShards: c.handover, copies: c.copies}
		if err := o.check(); (err == nil) != c.fits {
			t.Errorf("%d and %d shards, %d copies: %v", c.shards, c.handover, c.copies, err)
		}
	}
}

// With more runs than the plan of those that stay, shards would stay without a copy, and the runs in them would wait for ever.
func TestTheCopiesThatStayHaveRoomForAllRuns(t *testing.T) {
	for _, c := range []struct {
		copies, plan, each int
		second             time.Duration
		runs, dying        int // 0 runs: refused
	}{
		{4, 5000, 0, 0, 15000, 1}, {4, 5000, 0, 5 * time.Second, 10000, 2}, // full to their plan
		{4, 7000, 5000, 0, 20000, 1}, {4, 5000, 3750, 0, 15000, 1},
		{4, 7000, 5000, 5 * time.Second, 0, 0}, {4, 6000, 5000, 0, 0, 0}, {4, 7000, -1, 0, 0, 0},
		{1, 5000, 0, 0, 0, 0}, {2, 5000, 0, 5 * time.Second, 0, 0},
	} {
		o := options{copies: c.copies, plan: c.plan, copyRuns: c.each, again: c.second}
		runs, dying, err := o.takeoverRuns()
		if runs != c.runs || dying != c.dying && c.runs > 0 || (err == nil) != (c.runs > 0) {
			t.Errorf("%d copies, plan %d, %d on each, second death %v: %d runs, %d die, %v; want %d and %d",
				c.copies, c.plan, c.each, c.second, runs, dying, err, c.runs, c.dying)
		}
	}
}

// The runs that work are placed all at once. Slow turns that come of that say nothing about the course of the load.
func TestSlowTurnsOfTheBeginningAreToldApart(t *testing.T) {
	var s slowTurns
	s.note(500*time.Millisecond, 1)
	s.note(time.Second, 2)
	s.note(1100*time.Millisecond, 1)
	s.note(5*time.Second, 7)
	if want := (slowTurns{all: 4, early: 2, first: 2}); s != want {
		t.Errorf("got %+v, want %+v", s, want)
	}
}

// A flag without an effect would give its name to numbers that do not belong to it.
func TestTouchedMemoryNeedsAHoldWithoutTheCollector(t *testing.T) {
	for _, c := range []struct {
		touched       int
		collect, fits bool
	}{{0, true, true}, {0, false, true}, {5, false, true}, {5, true, false}, {-1, false, false}} {
		o := options{shards: 1024, handoverShards: 64, copies: 4, touched: c.touched, collect: c.collect}
		if err := o.check(); (err == nil) != c.fits {
			t.Errorf("%d GB, collector %v: %v", c.touched, c.collect, err)
		}
	}
}

// The locks of the hold are looked at, not those of the program before and behind it: the profile is on from the beginning of the
// trace to its end, and it lies beside the trace.
func TestTheLocksAreProfiledDuringTheTraceOnly(t *testing.T) {
	o := options{trace: filepath.Join(t.TempDir(), "hold.trace")}
	end, err := o.startTrace()
	if err != nil {
		t.Fatal(err)
	}
	during := runtime.SetMutexProfileFraction(-1) // it reads and changes nothing
	if err := end(); err != nil {
		t.Fatal(err)
	}
	if behind := runtime.SetMutexProfileFraction(-1); during != 1 || behind != 0 {
		t.Errorf("one of %d waits is noted during the trace and one of %d behind it, want 1 and 0 (none)", during, behind)
	}
	profile, err := os.Open(locksOf(o.trace))
	if err != nil {
		t.Fatal(err)
	}
	defer profile.Close()
	if _, err := sched.ReadLocks(profile); err != nil {
		t.Error(err)
	}
}
