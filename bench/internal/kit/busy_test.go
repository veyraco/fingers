package kit

import (
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"testing"
	"time"
)

// The host is one of the suspects. Another number of the line would accuse it of what the processors did here.
func TestTheTimeThatTheHostTookIsRead(t *testing.T) {
	text := "cpu  1 2 3 4 5 6 7 250 9 10\ncpu0 1 2 3 4 5 6 7 8 9 10\n"
	if got := stolen(text); got != 2500*time.Millisecond {
		t.Errorf("the host took %v, want 2.5 s", got)
	}
	if got := stolen("cpu 1 2 3\nintr 1 2 3 4 5 6 7 8 9\n"); got != 0 {
		t.Errorf("the host took %v in a text that does not say it", got)
	}
}

// The histogram of the runtime counts from the start of the process, and its last bucket has no upper end. The waits before the
// hold are not part of it, and a wait without an end cannot be written as JSON.
func TestWaitsAreThoseBetweenTwoMoments(t *testing.T) {
	buckets := []float64{0, 0.001, 0.002, 0.004, math.Inf(1)}
	before := metrics.Float64Histogram{Buckets: buckets, Counts: []uint64{100, 0, 50, 0}}
	after := metrics.Float64Histogram{Buckets: buckets, Counts: []uint64{198, 1, 51, 0}}
	got := waitsBetween(before, after, 2)
	for name, want := range map[string]any{
		"count": uint64(100), "p50_ms": 1.0, "p99_ms": 2.0, "p999_ms": 4.0, "max_ms": 4.0, "together_ms_per_s": 52.0,
	} {
		if got[name] != want {
			t.Errorf("%s is %v, want %v", name, got[name], want)
		}
	}
	after.Counts = []uint64{100, 0, 50, 1}
	if got := waitsBetween(before, after, 1)["max_ms"]; got != 4.0 {
		t.Errorf("the longest wait is %v in the bucket without an end, want its beginning, 4", got)
	}
}

var kept []byte // so that the memory of the test is really taken

// The variant without a collection says whether the collector is the cause, so none may come, and the setting comes back.
func TestNothingIsCollectedAfterStopCollecting(t *testing.T) {
	cycles := func() uint32 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.NumGC
	}
	percent, limit := debug.SetGCPercent(100), debug.SetMemoryLimit(-1)
	defer debug.SetGCPercent(percent)
	again := StopCollecting(0)
	before := cycles()
	for range 64 {
		kept = make([]byte, 1<<20)
	}
	if n := cycles() - before; n != 0 {
		t.Errorf("%d collections came", n)
	}
	again()
	if got := debug.SetGCPercent(100); got != 100 {
		t.Errorf("the collector came back with %d and not 100", got)
	}
	if got := debug.SetMemoryLimit(-1); got != limit {
		t.Errorf("the limit came back as %d and not %d", got, limit)
	}
}

// The variant that grows into touched memory says whether the page faults are the cause, so nearly none may be left. The block has
// the size of the touched one: the runtime takes the first gap that is large enough, and a smaller block would go into a gap that
// an earlier test left behind and never wrote to.
func TestTouchedMemoryCostsNoPageFault(t *testing.T) {
	percent := debug.SetGCPercent(100)
	defer debug.SetGCPercent(percent)
	const size = 64 << 20
	defer StopCollecting(size)()
	before := BusyNow()
	kept = make([]byte, size)
	for i := 0; i < size; i += os.Getpagesize() {
		kept[i] = 1
	}
	faults, pages := BusyNow().minor-before.minor, int64(size/os.Getpagesize())
	if faults > pages/4 {
		t.Errorf("%d page faults for %d pages that the process has had", faults, pages)
	}
}
