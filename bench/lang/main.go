// Command lang measures the turn kernel of the engine in Go against a twin in Rust: the
// same work on the same recorded input (FG4, FG5, GR248).
//
// The kernel is what the engine itself computes in a turn: read a recorded answer of 500
// events, put a request in line from the prefix and the pieces of the run, copy it out,
// and seal a journal body of 6 KB, compressed and encrypted. The Go side calls the
// packages of the engine. The twin, rs/, holds the same code in Rust and nothing else.
//
//	lang -twin <program>          check, then measure every case with both programs
//	lang -twin <program> -check   check only
//	lang -case <name> -input <folder>
//	                              one case in this process, as the program calls itself
//
// The check comes first, always: both programs must read the same events, build the same
// request bytes and seal the same bytes, or nothing is measured. Each case runs in a
// process of its own, because the memory of one case would stay in the next. For each
// case and program one JSON object goes to standard output, on one line.
//
// What is measured is the processor time of a turn, the time a turn spends in the kernel
// once it runs, and the memory of a run. How late a waiting run wakes up is not in it:
// that compares timers, not languages.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

// version is the state of the repository the program was built from; ci/build.sh sets it.
var version string

// options are the flags. The twin knows those of a single case under the same names.
type options struct {
	twin      string
	checkOnly bool
	out       string
	rounds    int

	name    string
	input   string
	window  time.Duration
	cores   int
	round   int
	commit  string
	machine string
}

func main() {
	var o options
	flag.StringVar(&o.twin, "twin", "", "the Rust twin; without it only Go is measured")
	flag.BoolVar(&o.checkOnly, "check", false, "compare the two programs and measure nothing")
	flag.StringVar(&o.out, "out", "", "a file that gets the results as well")
	flag.IntVar(&o.rounds, "rounds", 3, "how often each case is measured")
	flag.StringVar(&o.name, "case", "", "run one case in this process")
	flag.StringVar(&o.input, "input", "", "the folder with the recorded input of -case")
	flag.DurationVar(&o.window, "window", 20*time.Second, "how long each case is measured")
	flag.IntVar(&o.cores, "cores", 4, "threads that run turns")
	flag.IntVar(&o.round, "round", 1, "the number of the round, for the result of -case")
	flag.StringVar(&o.commit, "commit", commit(), "the commit, for the result")
	flag.StringVar(&o.machine, "machine", machine(), "the machine, for the result")
	flag.Parse()

	run := drive
	if o.name != "" {
		run = runCase
	}
	if err := run(o); err != nil {
		fmt.Fprintln(os.Stderr, "lang:", err)
		os.Exit(1)
	}
}

// drive writes the input, compares the two programs and measures all cases.
func drive(o options) error {
	if o.checkOnly && o.twin == "" {
		return errors.New("-check needs -twin")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "bench-lang-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := writeInput(dir); err != nil {
		return fmt.Errorf("make the input: %w", err)
	}

	programs := []string{self}
	if o.twin != "" {
		programs = append(programs, o.twin)
		if err := compare(self, o.twin, dir); err != nil {
			return err
		}
	}
	if o.checkOnly {
		return nil
	}

	out := io.Writer(os.Stdout)
	if o.out != "" {
		file, err := os.Create(o.out)
		if err != nil {
			return err
		}
		defer file.Close()
		out = io.MultiWriter(os.Stdout, file)
	}
	for round := 1; round <= o.rounds; round++ {
		for _, name := range caseNames() {
			for i := range programs {
				// The two take turns in going first, so that a machine that gets slower
				// does not always hit the same one.
				program := programs[(i+round-1)%len(programs)]
				line, err := call(program,
					"-case", name, "-input", dir,
					"-window", strconv.Itoa(int(o.window.Seconds()))+"s",
					"-cores", strconv.Itoa(o.cores),
					"-round", strconv.Itoa(round),
					"-commit", o.commit, "-machine", o.machine)
				if err != nil {
					return err
				}
				if _, err := out.Write(line); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// call runs one of the programs and returns the one line of JSON it prints.
func call(program string, args ...string) ([]byte, error) {
	cmd := exec.Command(program, args...)
	cmd.Stderr = os.Stderr
	line, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", program, strings.Join(args, " "), err)
	}
	if bytes.Count(line, []byte("\n")) != 1 || !json.Valid(line) {
		return nil, fmt.Errorf("%s %s: it did not print one line of JSON", program, strings.Join(args, " "))
	}
	return line, nil
}

// compare fails when the two programs do not do the same work on the input, and names
// every fact in which they differ.
func compare(self, twin, dir string) error {
	var facts [2]map[string]any
	for i, program := range []string{self, twin} {
		line, err := call(program, "-case", checkCase, "-input", dir)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(line, &facts[i]); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "check: %s", line)
	}
	var differ []string
	for name, value := range facts[0] {
		if facts[1][name] != value {
			differ = append(differ, fmt.Sprintf("%s: Go %v, Rust %v", name, value, facts[1][name]))
		}
	}
	if len(differ) > 0 || len(facts[0]) != len(facts[1]) {
		return fmt.Errorf("the two programs do not do the same work:\n  %s", strings.Join(differ, "\n  "))
	}
	fmt.Fprintln(os.Stderr, "check: ok, both programs do the same work")
	return nil
}

// result is what one case prints: the form that all benchmarks of this repository share.
// The twin leaves Go empty and names its own compiler in a field "rust".
type result struct {
	Bench   string `json:"bench"`
	Commit  string `json:"commit"`
	Machine string `json:"machine"`
	Go      string `json:"go"`
	Params  params `json:"params"`
	Metrics any    `json:"metrics"`
}

// params say what was measured. The sizes are of one turn.
type params struct {
	Language     string `json:"language"`
	Case         string `json:"case"`
	Round        int    `json:"round"`
	Cores        int    `json:"cores"`
	Runs         int    `json:"runs"`
	HistoryKB    int    `json:"history_kb"`
	WaitMS       int64  `json:"wait_ms"`
	WindowS      int    `json:"window_s"`
	Input        string `json:"input_sha256"`
	StreamEvents int    `json:"stream_events"`
	BodyBytes    int    `json:"body_bytes"`
	Memory       string `json:"memory"`
}

// runCase runs one case in this process and prints its result.
func runCase(o options) error {
	in, err := readInput(o.input)
	if err != nil {
		return fmt.Errorf("read the input: %w", err)
	}
	if o.name == checkCase {
		facts, err := check(in)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(facts)
	}

	runtime.GOMAXPROCS(o.cores)
	p := params{
		Language: "go", Case: o.name, Round: o.round, Cores: o.cores, WindowS: int(o.window.Seconds()),
		Input: in.hash, StreamEvents: len(in.events), BodyBytes: len(in.body), Memory: collector(),
	}
	var metrics any
	if o.name == operationsCase {
		p.Runs, p.HistoryKB = 1, operationsHistoryKB
		metrics, err = measureOperations(in, o.window)
	} else {
		load, ok := findLoad(o.name)
		if !ok {
			return fmt.Errorf("there is no case %q", o.name)
		}
		p.Runs, p.HistoryKB, p.WaitMS = load.runs, load.historyKB, load.wait.Milliseconds()
		metrics, err = load.measure(in, o.window)
	}
	if err != nil {
		return fmt.Errorf("case %s: %w", o.name, err)
	}
	return json.NewEncoder(os.Stdout).Encode(result{
		Bench: "lang", Commit: o.commit, Machine: o.machine, Go: runtime.Version(), Params: p, Metrics: metrics,
	})
}

// collector says how the garbage collector is set.
func collector() string {
	percent := debug.SetGCPercent(100)
	debug.SetGCPercent(percent)
	return "GOGC=" + strconv.Itoa(percent)
}

// commit returns the commit the program was built from, as far as it knows it.
func commit() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				return s.Value
			}
		}
	}
	return "unknown"
}
