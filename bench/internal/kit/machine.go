package kit

import (
	"os"
	"runtime"
	"runtime/debug"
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
	cycles  uint32        // of the collector
}

// UsedNow reads what the process has used.
func UsedNow() Used {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return Used{At: time.Now(), CPU: cpu(), Objects: m.Mallocs, Bytes: m.TotalAlloc, cycles: m.NumGC}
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

// MemoryNow reads the memory. The resident size comes first: a collection changes it. The two are different questions: between
// two collections the runtime lets the heap grow to about twice what is in use (GOGC), and the resident size shows that.
func MemoryNow() Memory {
	out := Memory{Resident: resident()}
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	out.Live = int64(m.HeapAlloc + m.StackInuse)
	return out
}

// Rest gives free memory back to the system, so that the next phase begins like the first.
func Rest() { debug.FreeOSMemory() }

func resident() int64 {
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
