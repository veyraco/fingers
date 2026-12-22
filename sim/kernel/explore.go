package kernel

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// MaxKept is the number of failures a Report keeps in full.
const MaxKept = 8

// Scenario is one situation to explore (FG30): Build sets up a fresh World (groups,
// tasks, faults, invariants) and the World then runs until the true time Until. Build
// must take every random choice from World.Rand, so that the seed alone decides the run.
type Scenario struct {
	Name  string
	Build func(w *World)
	Until time.Duration
}

// Report is the result of exploring one scenario over many seeds (FG30).
type Report struct {
	Scenario string
	Seeds    int           // seeds run
	Steps    uint64        // steps of all runs together
	Failed   int           // seeds that ended in a failure
	Failures []*Failure    // the first MaxKept of them, in the order of the seeds given
	Elapsed  time.Duration // real time the exploration took
}

// OK reports whether no seed failed.
func (r Report) OK() bool { return r.Failed == 0 }

// String writes the summary line of the report.
func (r Report) String() string {
	return fmt.Sprintf("scenario %s: %d seeds, %d failed, %d steps, %s",
		r.Scenario, r.Seeds, r.Failed, r.Steps, r.Elapsed.Round(time.Millisecond))
}

// Seeds returns the n seeds first, first+1, and so on.
func Seeds(first uint64, n int) []uint64 {
	out := make([]uint64, n)
	for i := range out {
		out[i] = first + uint64(i)
	}
	return out
}

// Explore runs the scenario once per seed, on up to workers goroutines (as many as there
// are processors when workers is zero or less). The result does not depend on the number
// of workers, apart from Elapsed.
func Explore(s Scenario, seeds []uint64, workers int) Report {
	started := time.Now()
	if workers <= 0 {
		workers = runtime.GOMAXPROCS(0)
	}
	workers = min(workers, len(seeds))

	failures := make([]*Failure, len(seeds))
	var next atomic.Int64
	var steps atomic.Uint64
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(seeds) {
					return
				}
				n, f := runSeed(s, seeds[i], DefaultTrace)
				steps.Add(n)
				failures[i] = f
			}
		}()
	}
	wg.Wait()

	r := Report{Scenario: s.Name, Seeds: len(seeds), Steps: steps.Load()}
	for _, f := range failures {
		if f == nil {
			continue
		}
		r.Failed++
		if len(r.Failures) < MaxKept {
			r.Failures = append(r.Failures, f)
		}
	}
	r.Elapsed = time.Since(started)
	return r
}

// Replay runs the scenario with one seed and returns its failure, or nil when the run
// keeps every invariant. The same scenario and seed always give the same answer.
func Replay(s Scenario, seed uint64) *Failure {
	_, f := runSeed(s, seed, DefaultTrace)
	return f
}

// runSeed builds and runs one World and returns its steps and its failure.
func runSeed(s Scenario, seed uint64, trace int) (uint64, *Failure) {
	w := New(seed)
	w.KeepTrace(trace)
	s.Build(w)
	err := w.Run(s.Until)
	var f *Failure
	if errors.As(err, &f) {
		f.Scenario = s.Name
	}
	return w.Steps(), f
}
