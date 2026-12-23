package main

import (
	"errors"
	"math"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
)

// load is one case with many runs. Every run waits, does the work of a turn, and waits
// again, in a task of its own, as in the engine.
type load struct {
	name      string
	runs      int
	historyKB int
	// wait is the mean time between two turns of a run. The times lie between half of
	// it and one and a half, by a sequence that is the same in both programs.
	wait time.Duration
}

// loads returns the cases of the language measurement (F-22, GT17). The twin has the
// same table.
//
//   - steady-200k offers 2,000 turns a second, less than half of four threads;
//   - loaded-200k offers 8,000, near or above what four threads can do;
//   - many-24k holds many small runs, where what a task itself costs counts most.
func loads() []load {
	return []load{
		{name: "steady-200k", runs: 4000, historyKB: 200, wait: 2 * time.Second},
		{name: "loaded-200k", runs: 4000, historyKB: 200, wait: 500 * time.Millisecond},
		{name: "many-24k", runs: 20000, historyKB: 24, wait: 10 * time.Second},
	}
}

func findLoad(name string) (load, bool) {
	for _, l := range loads() {
		if l.name == name {
			return l, true
		}
	}
	return load{}, false
}

// caseNames returns the cases that are measured, in their order.
func caseNames() []string {
	names := []string{operationsCase}
	for _, l := range loads() {
		names = append(names, l.name)
	}
	return names
}

// loadMetrics are the numbers of a case with many runs. Own work is the time from the
// moment a run begins its turn to its end: the time it waited for a thread before that
// is not in it.
type loadMetrics struct {
	Turns     int     `json:"turns"`
	TurnsPerS float64 `json:"turns_per_s"`
	CPU       float64 `json:"cpu_ms_per_turn"`
	OwnP50    float64 `json:"own_work_p50_ms"`
	OwnP99    float64 `json:"own_work_p99_ms"`
	OwnP999   float64 `json:"own_work_p999_ms"`
	// Resident memory in MiB: before the first run, the mean and the peak while turns
	// were measured, and the highest of the whole process.
	Base    float64 `json:"resident_base_mb"`
	Mean    float64 `json:"resident_mean_mb"`
	Peak    float64 `json:"resident_peak_mb"`
	Highest float64 `json:"resident_highest_mb"`
	// PerRun is what the peak has above the base, for one run, in KiB.
	PerRun float64 `json:"resident_kb_per_run"`
}

// span is the time of a case: turns begin at start, and those that end between from and
// end are measured.
type span struct{ start, from, end time.Time }

// sampleEvery is the time between two looks at the resident memory.
const sampleEvery = 250 * time.Millisecond

// measure runs the case. After one and a half mean waits every run has had a turn, and
// the window begins.
func (l load) measure(in *input, window time.Duration) (loadMetrics, error) {
	var m loadMetrics
	k := newKernel(in, core.NewRuntime())
	base, err := readMemory()
	if err != nil {
		return m, err
	}

	runs := make([]*run, l.runs)
	var tasks sync.WaitGroup
	for n := range runs {
		tasks.Go(func() { runs[n] = k.newRun(n, l.historyKB<<10) })
	}
	tasks.Wait()

	start := time.Now()
	s := span{start: start, from: start.Add(l.wait * 3 / 2)}
	s.end = s.from.Add(window)
	own := make([][]uint32, l.runs)
	failed := make([]error, l.runs)
	for n, r := range runs {
		tasks.Go(func() { own[n], failed[n] = k.live(r, l.wait, s) })
	}

	time.Sleep(time.Until(s.from))
	before, err := processorTime()
	if err != nil {
		return m, err
	}
	total, samples, peak := 0, 0, 0
	for time.Now().Before(s.end) {
		time.Sleep(min(sampleEvery, time.Until(s.end)))
		now, err := readMemory()
		if err != nil {
			return m, err
		}
		total += now.now
		samples++
		peak = max(peak, now.now)
	}
	after, err := processorTime()
	if err != nil {
		return m, err
	}
	tasks.Wait()
	highest, err := readMemory()
	if err != nil {
		return m, err
	}
	runtime.KeepAlive(runs)

	if err := errors.Join(failed...); err != nil {
		return m, err
	}
	turns := slices.Concat(own...)
	if len(turns) == 0 || samples == 0 {
		return m, errors.New("no turn ended in the window")
	}
	slices.Sort(turns)
	at := func(share int) float64 { // share in thousandths
		return thousandths(float64(turns[min(len(turns)*share/1000, len(turns)-1)]) / 1e6)
	}
	const mb = 1024
	return loadMetrics{
		Turns:     len(turns),
		TurnsPerS: thousandths(float64(len(turns)) / window.Seconds()),
		CPU:       thousandths((after - before).Seconds() * 1000 / float64(len(turns))),
		OwnP50:    at(500),
		OwnP99:    at(990),
		OwnP999:   at(999),
		Base:      thousandths(float64(base.now) / mb),
		Mean:      thousandths(float64(total) / float64(samples) / mb),
		Peak:      thousandths(float64(peak) / mb),
		Highest:   thousandths(float64(highest.highest) / mb),
		PerRun:    thousandths(float64(peak-base.now) / float64(l.runs)),
	}, nil
}

// live is the task of one run. It returns the own work of its measured turns in
// nanoseconds. The run keeps its transcript until the case ends, also when it has no
// turn left.
func (k *kernel) live(r *run, wait time.Duration, s span) ([]uint32, error) {
	var own []uint32
	due := s.start.Add(time.Duration(r.next() % uint64(wait)))
	for due.Before(s.end) {
		time.Sleep(time.Until(due))
		began := time.Now()
		if err := k.turn(r); err != nil {
			return nil, err
		}
		ended := time.Now()
		if !ended.Before(s.from) && ended.Before(s.end) {
			own = append(own, uint32(min(ended.Sub(began).Nanoseconds(), math.MaxUint32)))
		}
		due = ended.Add(wait/2 + time.Duration(r.next()%uint64(wait)))
	}
	time.Sleep(time.Until(s.end))
	return own, nil
}

// next returns the next number of the sequence of waiting times (xorshift64).
func (r *run) next() uint64 {
	r.random ^= r.random << 13
	r.random ^= r.random >> 7
	r.random ^= r.random << 17
	return r.random
}

// The case that measures each operation alone.
const (
	operationsCase      = "operations"
	operationsHistoryKB = 200
	// operationsBatch is how many times an operation runs between two looks at the clock.
	operationsBatch = 32
)

// operationMetrics is the processor time of one operation in microseconds, measured in a
// loop on one thread. The garbage its loop makes is collected at the program's expense.
type operationMetrics struct {
	Read     float64 `json:"read_us"`     // read the 500 events
	Assemble float64 `json:"assemble_us"` // put the request in line
	Send     float64 `json:"send_us"`     // copy it out
	Seal     float64 `json:"seal_us"`     // compress and encrypt the body
	Turn     float64 `json:"turn_us"`     // all of it, with the change of the transcript
}

// measureOperations gives every operation a fifth of the window.
func measureOperations(in *input, window time.Duration) (operationMetrics, error) {
	k := newKernel(in, core.NewRuntime())
	r := k.newRun(1, operationsHistoryKB<<10)
	request := k.family.Assemble(in.prefix, r.pieces)
	number := uint32(0)

	var m operationMetrics
	for _, operation := range []struct {
		into *float64
		do   func() error
	}{
		{&m.Read, func() error {
			a, err := k.read()
			runtime.KeepAlive(a)
			return err
		}},
		{&m.Assemble, func() error {
			c := k.family.Assemble(in.prefix, r.pieces)
			runtime.KeepAlive(c)
			return nil
		}},
		{&m.Send, func() error {
			k.send(request)
			return nil
		}},
		{&m.Seal, func() error {
			number++
			sealed, err := k.seal(r.id, number)
			runtime.KeepAlive(sealed)
			return err
		}},
		{&m.Turn, func() error { return k.turn(r) }},
	} {
		cost, err := timeOperation(window/5, operation.do)
		if err != nil {
			return m, err
		}
		*operation.into = cost
	}
	return m, nil
}

// timeOperation repeats an operation for a while and returns its processor time in
// microseconds.
func timeOperation(while time.Duration, do func() error) (float64, error) {
	for range operationsBatch { // warm the caches and the pools
		if err := do(); err != nil {
			return 0, err
		}
	}
	before, err := processorTime()
	if err != nil {
		return 0, err
	}
	count := 0
	for began := time.Now(); time.Since(began) < while; count += operationsBatch {
		for range operationsBatch {
			if err := do(); err != nil {
				return 0, err
			}
		}
	}
	after, err := processorTime()
	if err != nil {
		return 0, err
	}
	return thousandths(float64((after - before).Nanoseconds()) / 1000 / float64(count)), nil
}

// thousandths rounds to three digits.
func thousandths(x float64) float64 { return math.Round(x*1000) / 1000 }
