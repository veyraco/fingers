package kit

import (
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Used is what the process has used up to a moment. Two of them give what a phase used.
type Used struct {
	At      time.Time
	CPU     time.Duration // of all threads, in the program and in the system for it
	Objects uint64        // allocated
	Bytes   uint64        // allocated
	Forced  uint32        // collections that the program asked for itself
	Collect time.Duration // processor time of the collector, as the runtime reckons it at the end of each cycle
	cycles  uint32        // of the collector
}

// UsedNow reads what the process has used.
func UsedNow() Used {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return Used{Collect: collecting(), At: time.Now(), CPU: cpu(), Objects: m.Mallocs, Bytes: m.TotalAlloc, Forced: m.NumForcedGC, cycles: m.NumGC}
}

func collecting() time.Duration {
	sample := []metrics.Sample{{Name: "/cpu/classes/gc/total:cpu-seconds"}}
	metrics.Read(sample)
	if sample[0].Value.Kind() != metrics.KindFloat64 {
		return 0
	}
	return time.Duration(sample[0].Value.Float64() * float64(time.Second))
}

func cpu() time.Duration {
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		return 0
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// Pauses returns how long the collector stopped the program in each cycle since u, for the last 256 of them.
func (u Used) Pauses() []time.Duration {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	out := make([]time.Duration, 0, len(m.PauseNs))
	for i := range min(m.NumGC-u.cycles, uint32(len(m.PauseNs))) {
		out = append(out, time.Duration(m.PauseNs[(m.NumGC-i+255)%256]))
	}
	return out
}

// Memory is the memory of the process at a moment.
type Memory struct {
	Live     int64 // bytes in use on the heap and by stacks, after a collection
	Resident int64 // bytes the system has given to the process
}

// MemoryNow reads the memory. It forces a collection for Live, after it has read Resident. Behind Rest, Resident leaves out
// the room that the heap takes between two collections; Resident (the function) in a process that never forces one has it.
func MemoryNow() Memory {
	out := Memory{Resident: Resident()}
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	out.Live = int64(m.HeapAlloc + m.StackInuse)
	return out
}

// Rest forces a collection and gives all free memory back to the system, so that the next phase begins like the first. A
// resident size that is read behind it is smaller than the one that a process has by itself.
func Rest() { debug.FreeOSMemory() }

// Resident returns the bytes that the system has given to the process. It collects nothing and gives nothing back: between two
// collections the runtime lets the heap grow to about twice what is in use (GOGC), and this number has that room in it.
func Resident() int64 {
	if data, err := os.ReadFile("/proc/self/statm"); err == nil {
		if fields := strings.Fields(string(data)); len(fields) > 1 {
			if pages, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				return pages * int64(os.Getpagesize())
			}
		}
	}
	var m runtime.MemStats // elsewhere: what the runtime holds, without the program itself
	runtime.ReadMemStats(&m)
	return int64(m.Sys - m.HeapReleased)
}
