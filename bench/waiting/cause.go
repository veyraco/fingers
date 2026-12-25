package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
	"time"

	"github.com/veyraco/fingers/bench/internal/kit"
	"github.com/veyraco/fingers/bench/internal/sched"
)

// slowTurns counts turns that were slow for the beginning of the load and not for its course.
type slowTurns struct{ all, early, first int }

// early is how long the runs that work, which are placed all at once, count as beginning.
const early = time.Second

// note counts a slow turn that ended so long after the hold began, the steps-th of its run.
func (s *slowTurns) note(at time.Duration, steps int) {
	s.all++
	if at <= early {
		s.early++
	}
	if steps == 1 {
		s.first++
	}
}

func (s *slowTurns) report(limit time.Duration) map[string]any {
	return map[string]any{"over_ms": kit.Millis(limit), "count": s.all, "in_the_first_second": s.early, "first_of_their_run": s.first}
}

// startTrace begins the execution trace of the hold, with the samples of the processor profile in it.
func (o options) startTrace() (end func() error, err error) {
	if o.trace == "" {
		return func() error { return nil }, nil
	}
	file, err := os.Create(o.trace)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(trace.Start(file), pprof.StartCPUProfile(io.Discard)); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return func() error {
		pprof.StopCPUProfile()
		trace.Stop()
		return file.Close()
	}, nil
}

// cause says why the own work beside the waiting runs grows. It measures the part untouched in a process of its own with an
// execution trace of the hold, and reads the trace when that process and its memory are gone. A trace costs processor time, so
// the times stand beside those of the part untouched without one.
func (o options) cause() (any, error) {
	own, err := os.Executable()
	if err != nil {
		return nil, err
	}
	file, err := os.CreateTemp("", "bench-*.trace")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	if err := file.Close(); err != nil {
		return nil, err
	}
	out, err := o.child(own, "untouched", o.histories[0], "-trace", file.Name())
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(file.Name()); err == nil {
		kit.Logf("the trace has %d MB", info.Size()/1e6)
	}
	tool := exec.Command("go", "tool", "trace", "-d=parsed", file.Name())
	tool.Stderr = os.Stderr
	text, err := tool.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := tool.Start(); err != nil {
		return nil, err
	}
	found, err := sched.Read(text, o.slow, runtime.GOMAXPROCS(0))
	if err != nil {
		_ = tool.Process.Kill() // it may still print
	}
	if err := errors.Join(err, tool.Wait()); err != nil {
		return nil, fmt.Errorf("the trace: %w", err)
	}
	out["trace"] = traced(found)
	return out, nil
}

// traced is the report of a trace.
func traced(s sched.Summary) map[string]any {
	collector := map[string]any{}
	for kind, took := range s.Collector {
		collector[kind] = kit.Round(kit.Millis(took)/s.Took.Seconds(), 2)
	}
	meanwhile := s.MeanwhileCollector + s.MeanwhileTasks + s.MeanwhileNothing
	return map[string]any{
		"trace_s": kit.Round(s.Took.Seconds(), 1), "marking_phases": s.Phases, "marking_share_of_the_time": kit.Share(s.Marking, s.Took),
		"collector_ms_per_s": collector, "all_turns": turnsOf(s.All), "slow_turns": turnsOf(s.Slow),
		"processors_while_slow_turns_waited": map[string]any{
			"collector": kit.Share(s.MeanwhileCollector, meanwhile), "tasks": kit.Share(s.MeanwhileTasks, meanwhile),
			"nothing": kit.Share(s.MeanwhileNothing, meanwhile),
		},
	}
}

func turnsOf(t sched.Turns) map[string]any {
	const most = 12
	own, taken := t.Where.Sum(), 0
	for _, f := range t.Functions {
		taken += f.Samples
	}
	functions := []any{}
	for _, f := range t.Functions[:min(most, len(t.Functions))] {
		functions = append(functions, fmt.Sprintf("%d %s", f.Samples, f.Name))
	}
	return map[string]any{
		"count": len(t.Marking) + len(t.Calm), "inside_a_marking_phase": len(t.Marking), "mostly_waited_for_a_processor": t.Waiters,
		"own_work_inside_a_marking_phase": kit.Times(t.Marking), "own_work_outside": kit.Times(t.Calm),
		"share_of_their_own_work_while_marking": kit.Share(t.InPhases, own),
		"own_work_went_to": map[string]any{
			"work": kit.Share(t.Where.Worked, own), "system_calls": kit.Share(t.Where.System, own),
			"marking_for_the_collector": kit.Share(t.Where.Collected, own), "waiting_for_a_processor": kit.Share(t.Where.Waited, own),
			"late_timers": kit.Share(t.Where.Slept, own), "unknown": kit.Share(t.Where.Unknown, own),
		},
		// The profile takes a sample every 10 ms that a processor works. Fewer than the work asks for: the task stood still there.
		"own_work_ms": kit.Millis(own), "samples_taken": taken, "samples": functions,
	}
}
