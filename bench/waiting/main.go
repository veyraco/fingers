// Command waiting measures runs that wait, inside one process: the memory of a run while the model thinks, what the waiting
// runs do to those that work (gate GT3, measurement ME-2), how fast the shards of a dead copy find another one, and how long
// a run waits for the longest turn of its shard when a copy gives its shards away.
//
//	go run ./bench/waiting                  every part, about three minutes and up to 2 GiB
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
	"os"
	"os/exec"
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

	copies     int           // engine copies before one dies
	plan       int           // the planned runs of a copy
	shards     int           // of the installation
	latency    time.Duration // of the run store
	turnRate   float64       // turns per second of a copy, for the share of the looks
	turnWrites float64       // statements per turn, for the same

	handoverShards int
	shardRuns      int
	longest        time.Duration
}

func main() {
	var o options
	measure := flag.String("measure", "all", "all, or some of memory,shards,handover")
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
	flag.Parse()

	var errs [2]error
	o.runs, errs[0] = kit.Ints(*runs)
	o.histories, errs[1] = kit.Ints(*histories)
	if err := errors.Join(errs[:]...); err != nil {
		kit.Exit(err)
	}
	parts := strings.Split(*measure, ",")
	if *measure == "all" {
		parts = []string{"memory", "shards", "handover"}
	}
	report := kit.NewReport("waiting", map[string]any{
		"family": o.family, "runs": o.runs, "histories": o.histories, "hold_s": o.hold.Seconds(), "copies": o.copies, "plan_runs": o.plan,
		"shards": o.shards, "store_latency_ms": kit.Millis(o.latency), "turns_per_s_of_a_copy": o.turnRate,
		"statements_per_turn": o.turnWrites, "handover_shards": o.handoverShards, "runs_per_shard": o.shardRuns,
		"longest_turn_s": o.longest.Seconds(), "measure": parts, "stores": "in memory",
	})
	err := o.measure(parts, report.Metrics)
	kit.Exit(errors.Join(report.Write(*out), err))
}

func (o options) measure(parts []string, metrics map[string]any) error {
	for _, part := range parts {
		var got any
		var err error
		switch part {
		case "memory":
			got, err = o.memory()
		case "history": // the part memory calls it in a process of its own
			got, err = o.history(o.histories[0])
		case "shards":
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

// memory measures every length of history in a process of its own, so that nothing of the one before is left.
func (o options) memory() (any, error) {
	own, err := os.Executable()
	if err != nil {
		return nil, err
	}
	runs := make([]string, len(o.runs))
	for i, n := range o.runs {
		runs[i] = strconv.Itoa(n)
	}
	all := []any{}
	for _, history := range o.histories {
		var text bytes.Buffer
		child := exec.Command(own, "-measure", "history", "-histories", strconv.Itoa(history), "-runs", strings.Join(runs, ","),
			"-hold", o.hold.String(), "-family", o.family)
		child.Stdout, child.Stderr = &text, os.Stderr
		if err := child.Run(); err != nil {
			return nil, fmt.Errorf("a history of %d bytes: %w", history, err)
		}
		var report kit.Report
		if err := json.Unmarshal(text.Bytes(), &report); err != nil {
			return nil, err
		}
		all = append(all, report.Metrics["history"])
	}
	return all, nil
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
// are watched for a while, with a few runs that work beside them.
func (o options) history(size int) (any, error) {
	const resultBytes, organizations, active, think = 8 << 10, 20, 50, 500 * time.Millisecond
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
		over    bool
		failed  error
	)
	usage := port.Usage{Input: 1000, Output: 100}
	c, err = kit.NewCopy(kit.Setup{
		Family: o.family, Tools: kit.Tools(text), Journal: func(s journal.Store) journal.Store { return noted{s} },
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
			if run.Org >= workers {
				mu.Lock()
				own = append(own, took)
				mu.Unlock()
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
		kit.Rest() // the resident size without what the beginning left behind
		m := kit.MemoryNow()
		steps = append(steps, map[string]any{
			"runs": runs, "live_bytes_per_run": (m.Live - empty.Live) / int64(runs),
			"resident_bytes_per_run": (m.Resident - empty.Resident) / int64(runs), "resident_bytes": m.Resident,
		})
		kit.Logf("history %d: %d runs wait", size, runs)
	}

	start, used := kit.MemoryNow(), kit.UsedNow()
	for n := range active {
		if err := c.Place(workers+n, nil); err != nil {
			return nil, err
		}
	}
	time.Sleep(o.hold)
	pauses := used.Pauses()
	mu.Lock()
	over = true
	mu.Unlock()
	for began := time.Now(); c.Running() > placed; time.Sleep(50 * time.Millisecond) {
		if time.Since(began) > time.Minute {
			return nil, errors.New("the runs that work did not end")
		}
	}
	time.Sleep(6 * time.Second) // their journals are dropped
	kit.Rest()
	end := kit.MemoryNow()
	if list := c.Problems(); len(list) > 0 {
		return nil, errors.New(strings.Join(list, "; "))
	}
	if n := c.Running(); n != placed {
		return nil, fmt.Errorf("%d runs wait and not %d", n, placed)
	}
	mu.Lock()
	defer mu.Unlock()
	return map[string]any{
		"history_bytes": turns * resultBytes, "waiting": steps, "hold_s": o.hold.Seconds(),
		"growth_bytes_per_run": (end.Live - start.Live) / int64(placed), "own_work_beside_them": kit.Times(own),
		"collector_pause": kit.Times(pauses), "collector_cycles": len(pauses),
	}, failed
}
