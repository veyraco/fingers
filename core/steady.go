package core

import (
	"sync"
	"time"
)

// sleepGap is how far the wall clock must run ahead of the monotonic clock between
// two readings before the fallback clock takes the difference for sleep.
const sleepGap = 2 * time.Second

// processStart carries the monotonic reading every later reading is compared with.
var processStart = time.Now()

// processSteady is the steady clock of this process.
var processSteady = newSteadyClock(kernelSteady, wallAndMonotonic)

// SteadyCountsSleep reports whether the steady clock of this process is read from a
// kernel clock that counts the time the machine is suspended (CLOCK_BOOTTIME on
// Linux, FG29). Where it returns false the clock is the fallback described at
// sleepAwareClock: good enough to try the engine on a laptop, not valid for lease
// timing (OP4). A production engine must refuse to start on false.
func SteadyCountsSleep() bool { return processSteady.exact }

// steadyClock reads the kernel's sleep-counting clock when the system has one, and
// the fallback otherwise.
type steadyClock struct {
	kernel   func() (time.Duration, bool)
	exact    bool
	base     time.Duration
	fallback *sleepAwareClock
}

// newSteadyClock probes the kernel clock once and settles on a source for good.
func newSteadyClock(kernel func() (time.Duration, bool), read func() (time.Time, time.Duration)) *steadyClock {
	c := &steadyClock{kernel: kernel}
	if v, ok := kernel(); ok {
		c.exact, c.base = true, v
		return c
	}
	c.fallback = newSleepAwareClock(read)
	return c
}

// read returns the steady time since the clock was made.
func (c *steadyClock) read() time.Duration {
	if !c.exact {
		return c.fallback.read()
	}
	v, ok := c.kernel()
	if !ok {
		// The clock answered when the process started. A copy that can no longer read
		// it cannot judge its lease and must not go on (FG29).
		panic("core: the steady clock stopped answering")
	}
	return v - c.base
}

// sleepAwareClock is the fallback steady clock for systems where the engine cannot
// read a sleep-counting kernel clock without cgo (darwin). It is the monotonic clock
// of the Go runtime plus the sleep it detects: when the wall clock ran ahead of the
// monotonic clock by more than sleepGap between two readings, the difference is added
// as time slept. A wall clock that is set forward by hand is therefore taken for
// sleep, which errs on the safe side: a lease looks older, never younger. A wall
// clock that is set back is ignored.
type sleepAwareClock struct {
	mu       sync.Mutex
	readTime func() (wall time.Time, monotonic time.Duration)
	base     time.Duration
	lastWall time.Time
	lastMono time.Duration
	slept    time.Duration
	last     time.Duration
}

// newSleepAwareClock starts a fallback clock at zero.
func newSleepAwareClock(read func() (time.Time, time.Duration)) *sleepAwareClock {
	wall, mono := read()
	return &sleepAwareClock{readTime: read, base: mono, lastWall: wall, lastMono: mono}
}

// read returns the steady time since the clock was made. It never goes back.
func (c *sleepAwareClock) read() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	wall, mono := c.readTime()
	if gap := wall.Sub(c.lastWall) - (mono - c.lastMono); gap > sleepGap {
		c.slept += gap
	}
	c.lastWall, c.lastMono = wall, mono
	v := mono - c.base + c.slept
	if v < c.last {
		v = c.last
	}
	c.last = v
	return v
}

// wallAndMonotonic reads the wall clock and the monotonic clock of the Go runtime at
// the same moment.
func wallAndMonotonic() (wall time.Time, monotonic time.Duration) {
	now := time.Now()
	return now.Round(0), now.Sub(processStart)
}
