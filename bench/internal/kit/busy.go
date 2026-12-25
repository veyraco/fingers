package kit

import (
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// classes are the kinds of processor time of which the runtime keeps an account, under the names of the report. It settles the
// account at the end of a collection, so a phase holds the collections that ended in it.
var classes = []struct{ name, metric string }{
	{"collector_dedicated", "/cpu/classes/gc/mark/dedicated:cpu-seconds"},
	{"collector_assist", "/cpu/classes/gc/mark/assist:cpu-seconds"},
	{"collector_idle", "/cpu/classes/gc/mark/idle:cpu-seconds"},
	{"collector_pause", "/cpu/classes/gc/pause:cpu-seconds"},
	{"scavenger", "/cpu/classes/scavenge/total:cpu-seconds"},
}

const (
	latencies = "/sched/latencies:seconds"
	lockWaits = "/sync/mutex/wait/total:seconds"
)

// Busy is what the processors and the pages of memory have done for the process up to a moment.
type Busy struct {
	at           time.Time
	classes      []float64
	waits        metrics.Float64Histogram // how long tasks were ready before they got a processor
	locked       float64                  // seconds that tasks waited for a lock, those of the runtime itself included
	minor, major int64                    // page faults
	user, kernel time.Duration            // processor time; the kernel's part holds what page faults cost
	stolen       time.Duration            // that the host of a virtual machine gave to others while a processor here had work
}

// BusyNow reads it.
func BusyNow() Busy {
	samples := make([]metrics.Sample, len(classes)+2)
	for i, c := range classes {
		samples[i].Name = c.metric
	}
	samples[len(classes)].Name, samples[len(classes)+1].Name = latencies, lockWaits
	metrics.Read(samples)
	out := Busy{at: time.Now()}
	if last := samples[len(classes)+1].Value; last.Kind() == metrics.KindFloat64 {
		out.locked = last.Float64()
	}
	for _, s := range samples[:len(classes)+1] {
		switch s.Value.Kind() {
		case metrics.KindFloat64:
			out.classes = append(out.classes, s.Value.Float64())
		case metrics.KindFloat64Histogram:
			out.waits = *s.Value.Float64Histogram()
		default:
			out.classes = append(out.classes, 0) // this version of Go does not know it
		}
	}
	if text, err := os.ReadFile("/proc/stat"); err == nil {
		out.stolen = stolen(string(text))
	}
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err == nil {
		out.minor, out.major = int64(u.Minflt), int64(u.Majflt)
		out.user, out.kernel = time.Duration(u.Utime.Nano()), time.Duration(u.Stime.Nano())
	}
	return out
}

// stolen reads the member steal of all processors out of /proc/stat. It is the eighth number, in hundredths of a second. A host
// that does not tell its machines about it leaves a zero there.
func stolen(text string) time.Duration {
	for line := range strings.Lines(text) {
		if fields := strings.Fields(line); len(fields) > 8 && fields[0] == "cpu" {
			n, _ := strconv.ParseInt(fields[7], 10, 64)
			return time.Duration(n) * 10 * time.Millisecond
		}
	}
	return 0
}

// Since says what happened between before and b.
func (b Busy) Since(before Busy) map[string]any {
	seconds := b.at.Sub(before.at).Seconds()
	cpu := map[string]any{}
	for i, c := range classes {
		cpu[c.name] = Round((b.classes[i]-before.classes[i])*1000/seconds, 2)
	}
	perSecond := func(d time.Duration) float64 { return Round(Millis(d)/seconds, 1) }
	return map[string]any{
		"process_ms_per_s":           map[string]any{"user": perSecond(b.user - before.user), "kernel": perSecond(b.kernel - before.kernel)},
		"taken_by_the_host_ms_per_s": perSecond(b.stolen - before.stolen),
		"cpu_ms_per_s":               cpu, "waits_for_a_lock_ms_per_s": Round((b.locked-before.locked)*1000/seconds, 1),
		"waits_for_a_processor": waitsBetween(before.waits, b.waits, seconds),
		"page_faults_per_s":     Round(float64(b.minor-before.minor)/seconds, 0), "page_faults_from_disk": b.major - before.major,
	}
}

// waitsBetween compares two states of a histogram that only grows. A wait counts as the upper end of its bucket, so no number
// is smaller than the truth; the last bucket, which has no upper end, counts as its lower one.
func waitsBetween(before, after metrics.Float64Histogram, seconds float64) map[string]any {
	counts, all, total := make([]uint64, len(after.Counts)), uint64(0), 0.0
	size := func(i int) float64 {
		if upper := after.Buckets[i+1]; !math.IsInf(upper, 1) {
			return max(0, upper)
		}
		return after.Buckets[i]
	}
	for i, n := range after.Counts {
		if i < len(before.Counts) {
			n -= before.Counts[i]
		}
		counts[i], all, total = n, all+n, total+float64(n)*size(i)
	}
	quantile := func(q float64) float64 {
		rank, seen := uint64(max(1, math.Ceil(q*float64(all)-1e-9))), uint64(0)
		for i, n := range counts {
			if seen += n; seen >= rank {
				return Round(size(i)*1000, 3)
			}
		}
		return 0
	}
	return map[string]any{
		"count": all, "p50_ms": quantile(0.5), "p99_ms": quantile(0.99), "p999_ms": quantile(0.999), "max_ms": quantile(1),
		"together_ms_per_s": Round(total*1000/seconds, 1),
	}
}

// StopCollecting collects once and then turns the collector off, so that the memory grows until again is called. It grows into
// touched bytes first that the process has had before, so they cost no page fault; 0: at once into memory that is new to it.
// The collector comes back by itself when so little of the memory of the machine is left that the system would end the process.
func StopCollecting(touched int) (again func()) {
	runtime.GC()
	limit := int64(math.MaxInt64)
	if all := machineMemory(); all > 0 {
		limit = all - 2<<30
	}
	limit = debug.SetMemoryLimit(limit)
	percent := debug.SetGCPercent(-1) // from here on the runtime gives nothing back to the system either
	if touched > 0 {
		touch(touched)
		runtime.GC()
	}
	return func() {
		debug.SetGCPercent(percent)
		debug.SetMemoryLimit(limit)
	}
}

// touch takes memory from the system, writes to each of its pages, and leaves it to the next collection.
func touch(n int) {
	if n > 0 {
		return
	}
	block := make([]byte, n)
	for i := 0; i < n; i += os.Getpagesize() {
		block[i] = 1
	}
	runtime.KeepAlive(block)
}

// machineMemory returns the bytes of the machine; 0: unknown.
func machineMemory() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(data)) {
		if fields := strings.Fields(line); len(fields) > 1 && fields[0] == "MemTotal:" {
			n, _ := strconv.ParseInt(fields[1], 10, 64)
			return n << 10
		}
	}
	return 0
}
