// Command waiting measures runs that wait, inside one process: the memory of a run while the model thinks, what the waiting
// runs do to those that work (gate GT3, measurement ME-2), how fast the shards and the runs of a dead copy find another one
// (GT12), and how long a run waits for the longest turn of its shard when a copy gives its shards away.
//
//	go run ./bench/waiting                  every part, about six minutes and up to 4 GiB
//	go run ./bench/waiting -runs 2000,5000,8000 -hold 8h -measure memory
//
// The stores are in memory. The journals of the waiting runs are thrown away, because in an installation they are not in the
// memory of the engine. docs/notes/bench/README.md describes the output.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/veyraco/fingers/bench/internal/kit"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// options are the settings of the program.
type options struct {
	family    string
	runs      []int
	histories []int
	hold      time.Duration

	server     bool          // the copies stand behind their service
	active     int           // runs that work while the others wait
	copies     int           // engine copies before one dies
	plan       int           // the planned runs of a copy
	shards     int           // of the installation
	latency    time.Duration // of the run store
	turnRate   float64       // turns per second of a copy, for the share of the looks
	turnWrites float64       // statements per turn, for the same

	handoverShards int
	shardRuns      int
	longest        time.Duration
	again          time.Duration // from the first death to the second
	copyRuns       int           // the runs of each copy before one dies; 0: as many as fill those that stay

	collect bool   // the collector works during the hold
	touched int    // without it: the GB that the process has touched before and the memory grows into first
	trace   string // the file for an execution trace of the hold; "": none
	slow    time.Duration
}

func main() {
	var o options
	measure := flag.String("measure", "all", "all, or some of memory,shards,handover,takeover; also untouched and cause, for the first history alone")
	runs := flag.String("runs", "500,1000,2000", "how many runs wait, one step after the other")
	histories := flag.String("histories", "24576,204800", "the bytes of tool results in the conversation of a waiting run")
	out := flag.String("out", "", "write the result to this file too")
	flag.StringVar(&o.family, "family", dialect.AnthropicMessages, "the request family")
	flag.DurationVar(&o.hold, "hold", 20*time.Second, "how long the runs are watched while they wait")
	flag.IntVar(&o.copies, "copies", 4, "the engine copies of the installation in the part shards")
	flag.IntVar(&o.plan, "plan", 5000, "the planned runs of a copy; those that stay have about so many after the loss")
	flag.IntVar(&o.shards, "shards", 1024, "the run shards of the installation in the part shards")
	flag.DurationVar(&o.latency, "store-latency", 2*time.Millisecond, "how long a statement takes in the part shards")
	flag.Float64Var(&o.turnRate, "turn-rate", 500, "turns per second of a copy, to compare the looks with")
	flag.Float64Var(&o.turnWrites, "turn-statements", 0.6, "statements per turn, to compare the looks with; bench/turns measures it")
	flag.IntVar(&o.handoverShards, "handover-shards", 64, "the run shards in the part handover")
	flag.IntVar(&o.shardRuns, "shard-runs", 5, "the runs of a shard in the part handover")
	flag.DurationVar(&o.longest, "longest-turn", 20*time.Second, "the longest turn in the part handover")
	flag.DurationVar(&o.again, "second-death", 0, "in the part takeover, a second copy dies so long after the first; 0: none")
	flag.IntVar(&o.copyRuns, "copy-runs", 0, "in the part takeover, the runs of each copy before one dies; 0: as many as fill those that stay to their plan")
	flag.BoolVar(&o.collect, "collect", true, "the collector works during the hold; without it the memory grows all that time")
	flag.IntVar(&o.touched, "touched", 0, "with -collect=false, the GB into which the memory grows without a page fault")
	flag.StringVar(&o.trace, "trace", "", "write an execution trace of the hold to this file; the part cause does it by itself")
	flag.DurationVar(&o.slow, "slow", 20*time.Millisecond, "a turn with more own work than this is a slow one")
	flag.BoolVar(&o.server, "server", true, "every hook of a product, and the runs are woken through the service of the copy")
	flag.IntVar(&o.active, "active", 50, "the runs that work while the others wait")
	spread := kit.SpreadFlags()
	flag.Parse()
	if spread.Wanted() {
		kit.Exit(spread.Run("waiting", *out))
	}

	var errs [3]error
	o.runs, errs[0] = kit.Ints(*runs)
	o.histories, errs[1] = kit.Ints(*histories)
	errs[2] = o.check()
	if err := errors.Join(errs[:]...); err != nil {
		kit.Exit(err)
	}
	parts := strings.Split(*measure, ",")
	if *measure == "all" {
		parts = []string{"memory", "shards", "handover", "takeover"}
	}
	report := kit.NewReport("waiting", map[string]any{
		"family": o.family, "runs": o.runs, "histories": o.histories, "hold_s": o.hold.Seconds(), "copies": o.copies, "plan_runs": o.plan,
		"shards": o.shards, "store_latency_ms": kit.Millis(o.latency), "turns_per_s_of_a_copy": o.turnRate,
		"statements_per_turn": o.turnWrites, "handover_shards": o.handoverShards, "runs_per_shard": o.shardRuns,
		"longest_turn_s": o.longest.Seconds(), "active_runs": o.active, "second_death_s": o.again.Seconds(), "server": o.server,
		"copy_runs": o.copyRuns, "collect": o.collect, "touched_gb": o.touched, "slow_ms": kit.Millis(o.slow),
		"measure": parts, "stores": "in memory",
	})
	err := o.measure(parts, report.Metrics)
	kit.Exit(errors.Join(report.Write(*out), err))
}

// check refuses the numbers that do not fit their types: a shard has 16 bits, and the program numbers its copies with 8. It
// also refuses a flag that would have no effect, because the result would then name a setting that was not measured.
func (o options) check() error {
	if min(o.shards, o.handoverShards) < 1 || max(o.shards, o.handoverShards) > math.MaxUint16 {
		return fmt.Errorf("an installation has 1 to %d shards", math.MaxUint16)
	}
	if o.copies < 1 || o.copies > math.MaxUint8 {
		return fmt.Errorf("an installation has 1 to %d copies here", math.MaxUint8)
	}
	if o.touched < 0 || o.touched > 0 && o.collect {
		return errors.New("-touched is a number of GB and needs -collect=false")
	}
	return nil
}

func (o options) measure(parts []string, metrics map[string]any) error {
	if at := slices.Index(parts, "takeover"); at >= 0 && at != len(parts)-1 {
		return errors.New("takeover comes last: it leaves the tasks of dead copies behind")
	}
	for _, part := range parts {
		var got any
		var err error
		switch part {
		case "memory":
			got, err = o.memory()
		case "history": // the part memory calls it in a process of its own
			got, err = o.history(o.histories[0], false)
		case "untouched": // and this one
			got, err = o.history(o.histories[0], true)
		case "cause":
			got, err = o.cause()
		case "shards":
			got, err = o.shardsOnly()
		case "takeover":
			got, err = o.takeover()
		case "handover":
			got, err = o.handover()
		default:
			err = errors.New("there is no such part")
		}
		if err != nil {
			return fmt.Errorf("%s: %w", part, err)
		}
		metrics[part] = got
		kit.Logf("%s: done", part)
		kit.Rest()
	}
	return nil
}

// memory measures every length of history in two processes of its own, so that nothing of the one before is left: in one of
// them the collector is forced, which tells what is in use, and in the other nobody touches the memory (GT3).
func (o options) memory() (any, error) {
	own, err := os.Executable()
	if err != nil {
		return nil, err
	}
	all := []any{}
	for _, history := range o.histories {
		found, err := o.child(own, "history", history)
		if err != nil {
			return nil, err
		}
		if found["untouched"], err = o.child(own, "untouched", history); err != nil {
			return nil, err
		}
		all = append(all, found)
	}
	return all, nil
}

// child measures one part of memory in a process of its own.
func (o options) child(own, part string, history int, more ...string) (map[string]any, error) {
	runs := make([]string, len(o.runs))
	for i, n := range o.runs {
		runs[i] = strconv.Itoa(n)
	}
	var text bytes.Buffer
	child := exec.Command(own, append([]string{"-measure", part, "-histories", strconv.Itoa(history), "-runs", strings.Join(runs, ","),
		"-hold", o.hold.String(), "-family", o.family, "-server=" + strconv.FormatBool(o.server), "-active", strconv.Itoa(o.active),
		"-collect=" + strconv.FormatBool(o.collect), "-touched", strconv.Itoa(o.touched), "-slow", o.slow.String()}, more...)...)
	child.Stdout, child.Stderr = &text, os.Stderr
	if err := child.Run(); err != nil {
		return nil, fmt.Errorf("%s of %d bytes: %w", part, history, err)
	}
	var report struct{ Metrics map[string]map[string]any }
	if err := json.Unmarshal(text.Bytes(), &report); err != nil {
		return nil, err
	}
	return report.Metrics[part], nil
}

// workers is the number of the first organization whose runs work while the others wait.
const workers = 1000

// noted throws the entries of the waiting runs away and keeps those of the runs that work.
type noted struct{ journal.Store }

func (s noted) Append(ctx context.Context, ref journal.Ref, e journal.Entry) error {
	if bytes.Compare(ref.Org[:], first[:]) < 0 {
		return ctx.Err()
	}
	return s.Store.Append(ctx, ref, e)
}

// first is the id of the first organization whose runs work.
var first = kit.Org(workers)

// history lets more and more runs wait for the model with a conversation of so many bytes, and measures one of them. Then they
// are watched for a while, with a few runs that work beside them. When the memory is untouched, no collection is forced and
// nothing is given back from the first run on, so the resident size is the one that an installation would see.
func (o options) history(size int, untouched bool) (any, error) {
	const resultBytes, organizations, think = 8 << 10, 20, 500 * time.Millisecond
	text := kit.NewText(1 << 20)
	turns := (size + resultBytes - 1) / resultBytes
	list := make([]kit.Call, turns)
	for i := range list {
		list[i] = kit.CallOf(kit.ToolRead, i)
	}
	streams, err := kit.Streams(o.family, text, 300, list)
	if err != nil {
		return nil, err
	}
	busy, err := kit.Streams(o.family, text, 300, list[:min(turns, 10)])
	if err != nil {
		return nil, err
	}
	var (
		c       *kit.Copy
		waiting sync.WaitGroup // the runs that do not wait yet
		mu      sync.Mutex
		own     []time.Duration
		over    bool // the hold
		held    time.Time
		slow    slowTurns
		failed  error
	)
	usage := port.Usage{Input: 1000, Output: 100}
	c, err = kit.NewCopy(kit.Setup{
		Family: o.family, Tools: kit.Tools(text), Journal: func(s journal.Store) journal.Store { return noted{s} },
		Server: o.server, Record: kit.NeverCompact, // a conversation without a journal cannot be made shorter
		Answer: func(run *kit.Run, _ port.StepRequest) kit.Answer {
			switch {
			case run.Org >= workers:
				takes := think/2 + think*time.Duration((run.Number*31+run.Steps*17)%101)/100
				return kit.Answer{Data: busy[min(run.Steps, len(busy)-1)], Pieces: 20, Takes: takes, Usage: usage}
			case run.Steps < turns:
				return kit.Answer{Data: streams[run.Steps], Usage: usage}
			}
			waiting.Done()
			return kit.Answer{Waits: true}
		},
		Result: func(run *kit.Run, _ port.ToolPlan) port.ToolResult {
			return port.ToolResult{Body: text.Cut(run.Number*100+run.Steps, resultBytes)}
		},
		OnTurn: func(run *kit.Run, took time.Duration) {
			if run.Org < workers {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if over {
				return
			}
			own = append(own, took)
			if took > o.slow {
				slow.note(time.Since(held), run.Steps)
			}
		},
		OnEnd: func(run *kit.Run) {
			mu.Lock()
			defer mu.Unlock()
			if run.Org >= workers && !over {
				go func() {
					if err := c.Place(run.Org, nil); err != nil {
						mu.Lock()
						failed = errors.Join(failed, err)
						mu.Unlock()
					}
				}()
			}
		},
	})
	if err != nil {
		return nil, err
	}
	kit.Rest()
	empty, steps, placed := kit.MemoryNow(), []any{}, 0
	before := kit.UsedNow().Forced
	sizes := func(runs int) map[string]any {
		if untouched {
			now := kit.Resident()
			return map[string]any{
				"runs": runs, "resident_bytes_per_run_untouched": (now - empty.Resident) / int64(runs), "resident_bytes_untouched": now,
			}
		}
		kit.Rest() // the resident size without what the beginning left behind
		m := kit.MemoryNow()
		return map[string]any{
			"runs": runs, "live_bytes_per_run": (m.Live - empty.Live) / int64(runs),
			"resident_bytes_per_run_after_release": (m.Resident - empty.Resident) / int64(runs), "resident_bytes_after_release": m.Resident,
		}
	}
	for _, runs := range o.runs {
		for ; placed < runs; placed++ {
			waiting.Add(1)
			if err := c.Place(placed%organizations, nil); err != nil {
				return nil, err
			}
			if placed%100 == 99 {
				waiting.Wait() // so that the peak is that of the waiting runs, not that of their beginning
			}
		}
		waiting.Wait()
		steps = append(steps, sizes(runs))
		kit.Logf("history %d: %d runs wait", size, runs)
	}

	var start kit.Memory
	if !untouched {
		start = kit.MemoryNow()
	}
	forced := kit.UsedNow().Forced - before // while the runs came
	collectAgain := func() {}
	if !o.collect {
		collectAgain = kit.StopCollecting(o.touched * 1e9)
	}
	before = kit.UsedNow().Forced // the one that StopCollecting makes does not count
	endTrace, err := o.startTrace()
	if err != nil {
		return nil, err
	}
	used, busyBefore := kit.UsedNow(), kit.BusyNow()
	mu.Lock()
	held = used.At
	mu.Unlock()
	for n := range o.active {
		if err := c.Place(workers+n, nil); err != nil {
			return nil, err
		}
	}
	time.Sleep(o.hold)
	out := map[string]any{"history_bytes": turns * resultBytes, "waiting": steps, "hold_s": o.hold.Seconds()}
	switch {
	case !o.collect:
		out["resident_bytes_at_the_end_of_the_hold"] = kit.Resident()
	case untouched:
		out["at_the_end_of_the_hold"] = sizes(placed) // with what the runs that work take
	}
	pauses, now := used.Pauses(), kit.UsedNow()
	out["processors"] = kit.BusyNow().Since(busyBefore)
	out["collector_cpu_ms_per_s"] = kit.Round(kit.Millis(now.Collect-used.Collect)/now.At.Sub(used.At).Seconds(), 2)
	out["collector_cpu_share"] = kit.Share(now.Collect-used.Collect, now.CPU-used.CPU)
	mu.Lock()
	out["turns_per_s_beside_them"] = kit.Round(float64(len(own))/now.At.Sub(used.At).Seconds(), 1)
	over = true
	mu.Unlock()
	if err := endTrace(); err != nil { // before the collector comes back, whose work is not that of the hold
		return nil, err
	}
	collectAgain()
	for began := time.Now(); c.Running() > placed; time.Sleep(50 * time.Millisecond) {
		if time.Since(began) > time.Minute {
			return nil, errors.New("the runs that work did not end")
		}
	}
	if untouched {
		if n := forced + kit.UsedNow().Forced - before; n > 0 {
			return nil, fmt.Errorf("the memory was touched: %d collections were forced", n)
		}
	} else {
		time.Sleep(6 * time.Second) // their journals are dropped
		kit.Rest()
		out["growth_bytes_per_run"] = (kit.MemoryNow().Live - start.Live) / int64(placed)
	}
	if list := c.Problems(); len(list) > 0 {
		return nil, errors.New(strings.Join(list, "; "))
	}
	if n := c.Running(); n != placed {
		return nil, fmt.Errorf("%d runs wait and not %d", n, placed)
	}
	mu.Lock()
	defer mu.Unlock()
	out["own_work_beside_them"], out["collector_pause"], out["collector_cycles"] = kit.Times(own), kit.Times(pauses), len(pauses)
	out["slow_turns"] = slow.report(o.slow)
	return out, failed
}
