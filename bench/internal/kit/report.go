// Package kit is what the benchmark programs share: an engine copy in one process, a model and tools that cost little,
// and the form of the results.
//
// The files:
//
//	report.go    the result of a program and how it is written
//	machine.go   processor time, memory and pauses of the process
//	busy.go      the collector by its kinds, waits for a processor, page faults, what the host took
//	copy.go      engine copies over the stores in memory, with their service or without it
//	load.go      the model and the tools that load it, and what they cost themselves
//	spread.go    a program that runs itself several times, and how far its numbers lie apart
//	script.go    a made-up job for them
//
// It is no part of the engine and no other package imports it. docs/notes/bench/README.md says which gate each number
// belongs to.
package kit

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Report is the result of one run of a program: one JSON object. Metrics holds numbers and groups of numbers; the unit is the
// last word of a name.
type Report struct {
	Bench   string         `json:"bench"`
	Commit  string         `json:"commit"`
	Machine string         `json:"machine"`
	Go      string         `json:"go"`
	Params  map[string]any `json:"params"`
	Metrics map[string]any `json:"metrics"`
}

// NewReport returns a report without numbers. It names the machine by its processor and never by its name or address.
func NewReport(bench string, params map[string]any) Report {
	return Report{
		Bench: bench, Commit: commit(), Machine: machine(), Go: runtime.Version(), Params: params, Metrics: map[string]any{},
	}
}

// Write prints the report to the standard output, and to the file out when it is not empty.
func (r Report) Write(out string) error {
	text, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	text = append(text, '\n')
	if _, err := os.Stdout.Write(text); err != nil || out == "" {
		return err
	}
	return os.WriteFile(out, text, 0o644)
}

// commit returns the commit that the go command noted in the program.
func commit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	revision, changed := "unknown", ""
	for _, s := range info.Settings {
		switch {
		case s.Key == "vcs.revision":
			revision = s.Value
		case s.Key == "vcs.modified" && s.Value == "true":
			changed = " with changes"
		}
	}
	return revision + changed
}

func machine() string {
	processor := "unknown processor"
	if info, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for line := range strings.Lines(string(info)) {
			if name, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(name) == "model name" {
				processor = strings.TrimSpace(value)
				break
			}
		}
	}
	return fmt.Sprintf("%s, %d processors, %s/%s", processor, runtime.NumCPU(), runtime.GOOS, runtime.GOARCH)
}

// Quantile returns the smallest of the sorted values that at least the share q of them does not pass (the nearest rank). It
// never gives a value that was not measured. Without values it returns zero.
func Quantile[T cmp.Ordered](sorted []T, q float64) T {
	if len(sorted) == 0 {
		var none T
		return none
	}
	rank := int(math.Ceil(q*float64(len(sorted)) - 1e-9))
	return sorted[min(max(rank, 1), len(sorted))-1]
}

// Times are the usual numbers of a list of durations, in milliseconds.
func Times(list []time.Duration) map[string]any {
	list = slices.Sorted(slices.Values(list))
	return map[string]any{
		"count": len(list), "p50_ms": Millis(Quantile(list, 0.50)), "p95_ms": Millis(Quantile(list, 0.95)),
		"p99_ms": Millis(Quantile(list, 0.99)), "p999_ms": Millis(Quantile(list, 0.999)), "max_ms": Millis(Quantile(list, 1)),
	}
}

// Millis returns d in milliseconds, to the microsecond.
func Millis(d time.Duration) float64 { return Round(float64(d)/float64(time.Millisecond), 3) }

// Round returns v with so many digits behind the point. What is no number, such as a share of nothing, becomes zero, because
// JSON has no word for it.
func Round(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	shift := math.Pow10(digits)
	return math.Round(v*shift) / shift
}

// Share returns part of whole as a fraction with four digits.
func Share[A, B int | int64 | uint64 | float64 | time.Duration](part A, whole B) float64 {
	return Round(float64(part)/float64(whole), 4)
}

// Ints reads a list such as "500,1000".
func Ints(text string) ([]int, error) {
	var out []int
	for word := range strings.SplitSeq(text, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(word))
		if err != nil || n < 1 {
			return nil, fmt.Errorf("%q is no list of numbers above zero", text)
		}
		out = append(out, n)
	}
	return out, nil
}

// Logf tells the person in front of the program what it does. The standard output holds nothing but the report.
func Logf(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }

// Exit ends the program. Without an error the status is 0.
func Exit(err error) {
	if err != nil {
		Logf("%v", err)
		os.Exit(1)
	}
	os.Exit(0)
}
