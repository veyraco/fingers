package core

import (
	"errors"
	"math/rand/v2"
	"runtime"
	"sync"
	"testing"
	"time"
)

// The steady clock never goes back (FG29), neither for one reader nor between readers.
func TestSteadyClockNeverGoesBack(t *testing.T) {
	clock := SystemClock()
	const (
		readers = 8
		reads   = 20000
	)
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		shared time.Duration
	)
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			last := clock.Steady()
			for i := 0; i < reads; i++ {
				now := clock.Steady()
				if now < last {
					t.Errorf("the steady clock went back for one reader: %v after %v", now, last)
					return
				}
				last = now

				// Read under the lock, so that the order of the readings is known.
				mu.Lock()
				now = clock.Steady()
				back := now < shared
				before := shared
				if !back {
					shared = now
				}
				mu.Unlock()
				if back {
					t.Errorf("the steady clock went back between readers: %v after %v", now, before)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestSteadyClockRunsWithRealTime(t *testing.T) {
	clock := SystemClock()
	before := clock.Steady()
	time.Sleep(30 * time.Millisecond)
	if got := clock.Steady() - before; got < 25*time.Millisecond {
		t.Fatalf("30 ms passed and the steady clock counted %v", got)
	}
}

// Production is Linux, and there the steady clock must be the kernel clock that
// counts sleep (CLOCK_BOOTTIME), not the fallback.
func TestSteadyClockIsTheKernelClockOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the kernel clock is read on Linux only")
	}
	if !SteadyCountsSleep() {
		t.Fatal("CLOCK_BOOTTIME did not answer: the 7-second rule of FG29 would rest on the fallback clock")
	}
	if _, ok := kernelSteady(); !ok {
		t.Fatal("CLOCK_BOOTTIME did not answer")
	}
}

// fakeTime is a machine whose wall clock and monotonic clock the test moves by hand.
type fakeTime struct {
	wall time.Time
	mono time.Duration
}

func (f *fakeTime) read() (time.Time, time.Duration) { return f.wall, f.mono }

// run lets d pass while the machine is awake: both clocks move.
func (f *fakeTime) run(d time.Duration) {
	f.wall = f.wall.Add(d)
	f.mono += d
}

// sleep lets d pass while the machine is suspended: only the wall clock moves.
func (f *fakeTime) sleep(d time.Duration) { f.wall = f.wall.Add(d) }

// setWall moves the wall clock by hand, forward or back.
func (f *fakeTime) setWall(d time.Duration) { f.wall = f.wall.Add(d) }

func newFakeTime() *fakeTime {
	return &fakeTime{wall: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC), mono: 41 * time.Hour}
}

// A copy that slept must see its lease as old: the fallback clock counts the sleep
// that the monotonic clock of the Go runtime does not see.
func TestFallbackClockCountsSleep(t *testing.T) {
	machine := newFakeTime()
	clock := newSleepAwareClock(machine.read)
	if got := clock.read(); got != 0 {
		t.Fatalf("a new clock reads %v, want 0", got)
	}

	machine.run(3 * time.Second)
	renewed := clock.read() // the lease is renewed here
	if renewed != 3*time.Second {
		t.Fatalf("after 3 s awake the clock reads %v", renewed)
	}

	machine.sleep(8 * time.Second) // the lid is closed for 8 s
	machine.run(time.Second)
	now := clock.read()
	if now != 12*time.Second {
		t.Fatalf("after 3 s awake, 8 s asleep and 1 s awake the clock reads %v, want 12s", now)
	}
	if age := now - renewed; age < 7*time.Second {
		t.Fatalf("the lease looks %v old after an 8 s sleep: the 7-second rule would not stop the copy", age)
	}
}

func TestFallbackClockIgnoresSmallDriftAndASetBackWallClock(t *testing.T) {
	machine := newFakeTime()
	clock := newSleepAwareClock(machine.read)

	machine.run(time.Second)
	machine.setWall(1500 * time.Millisecond) // a time correction below the threshold
	if got := clock.read(); got != time.Second {
		t.Fatalf("a wall clock correction of 1.5 s changed the steady clock to %v", got)
	}

	machine.setWall(-time.Hour) // the wall clock is set back
	machine.run(time.Second)
	if got := clock.read(); got != 2*time.Second {
		t.Fatalf("after the wall clock was set back the steady clock reads %v, want 2s", got)
	}
}

func TestFallbackClockNeverGoesBack(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 10))
	machine := newFakeTime()
	clock := newSleepAwareClock(machine.read)
	start := machine.mono
	var last time.Duration
	for i := 0; i < 20000; i++ {
		switch rng.IntN(6) {
		case 0:
			machine.sleep(time.Duration(rng.Int64N(int64(time.Minute))))
		case 1:
			machine.setWall(-time.Duration(rng.Int64N(int64(time.Hour))))
		case 2:
			machine.setWall(time.Duration(rng.Int64N(int64(3 * time.Second))))
		default:
			machine.run(time.Duration(rng.Int64N(int64(time.Second))))
		}
		now := clock.read()
		if now < last {
			t.Fatalf("step %d: the clock went back from %v to %v", i, last, now)
		}
		if awake := machine.mono - start; now < awake {
			t.Fatalf("step %d: the clock reads %v, less than the %v the machine was awake", i, now, awake)
		}
		last = now
	}
}

func TestSteadyClockUsesTheKernelClockWhenItAnswers(t *testing.T) {
	kernel := 100 * time.Second
	answers := true
	machine := newFakeTime()
	clock := newSteadyClock(func() (time.Duration, bool) { return kernel, answers }, machine.read)
	if !clock.exact {
		t.Fatal("the kernel clock answered and the fallback was chosen")
	}
	kernel += 5 * time.Second
	if got := clock.read(); got != 5*time.Second {
		t.Fatalf("read() = %v, want 5s since the clock was made", got)
	}

	// A copy that can no longer read its clock cannot judge its lease: it stops.
	answers = false
	defer func() {
		if recover() == nil {
			t.Fatal("read() went on although the kernel clock stopped answering")
		}
	}()
	_ = clock.read()
}

func TestSteadyClockFallsBackWhenTheKernelClockIsMissing(t *testing.T) {
	machine := newFakeTime()
	clock := newSteadyClock(func() (time.Duration, bool) { return 0, false }, machine.read)
	if clock.exact {
		t.Fatal("no kernel clock answered and the clock claims to be exact")
	}
	machine.run(2 * time.Second)
	machine.sleep(10 * time.Second)
	machine.run(0)
	if got := clock.read(); got != 12*time.Second {
		t.Fatalf("read() = %v, want 12s", got)
	}
}

// plainPoints counts the visits of its points; failingPoints makes them fail (FG30).
type plainPoints struct {
	Runtime
	visits []string
}

func (p *plainPoints) Point(name string) { p.visits = append(p.visits, name) }

type failingPoints struct {
	*plainPoints
	err error
}

func (f failingPoints) PointErr(string) error { return f.err }

// A place that can fail asks a runtime that can make it fail, and only passes the point on any other.
func TestPointErrAsksARuntimeThatCanFail(t *testing.T) {
	plain := &plainPoints{Runtime: NewRuntime()}
	if err := PointErr(plain, "store.write"); err != nil || len(plain.visits) != 1 || plain.visits[0] != "store.write" {
		t.Errorf("a runtime without failures gives %v and saw the points %q", err, plain.visits)
	}
	lost := errors.New("lost")
	for _, want := range []error{lost, nil} {
		failing := failingPoints{&plainPoints{}, want}
		if err := PointErr(failing, "store.write"); err != want || len(failing.visits) != 0 {
			t.Errorf("a runtime that answers %v gives %v and saw the points %q", want, err, failing.visits)
		}
	}
	if err := PointErr(NewRuntime(), "store.write"); err != nil {
		t.Errorf("the real runtime gives %v", err)
	}
}
