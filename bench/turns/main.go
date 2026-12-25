// Command turns measures the engine's own work for the turns of many runs, inside one process: the stores are in memory, and
// the model and the tools do nothing but give prepared bytes (gates GT1, GT2, GT4 and GT18b; measurements ME-1 and ME-2).
//
//	go run ./bench/turns                    every part, about five minutes
//	go run ./bench/turns -measure start     one part
//	go run ./bench/turns -skew              the part "skew"
//	go run ./bench/turns -rounds 3 -variants "server:;inside:-server=false"
//
// By default the copy has every hook of a product and stands behind its service on a port of this machine.
//
// The journal is in memory, so GT1's limit for a turn with its two journal writes is not measured here.
// docs/notes/bench/README.md describes the output.
package main

import (
	"errors"
	"flag"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/veyraco/fingers/bench/internal/kit"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// options are the settings of the program.
type options struct {
	family      string
	rates       []int         // turns per second
	think       time.Duration // the middle time of a model step
	seconds     time.Duration // the time that counts, of each part
	turns       int           // of a run
	pieces      int           // in which an answer arrives
	answerBytes int
	resultBytes int
	starts      int // runs per second in the part "start"
	longTurns   int
	server      bool // the copy stands behind its service
}

func main() {
	var o options
	measure := flag.String("measure", "all", "all, or some of paced,skew,saturated,start,long,parts")
	skew := flag.Bool("skew", false, "the same as -measure skew")
	procs := flag.Int("procs", 4, "GOMAXPROCS")
	rates := flag.String("rates", "250,500,1000,2000,4000", "turns per second that the part paced asks for, one after the other")
	out := flag.String("out", "", "write the result to this file too")
	flag.StringVar(&o.family, "family", dialect.AnthropicMessages, "the request family")
	flag.DurationVar(&o.think, "think", 500*time.Millisecond, "how long a model step takes in the middle")
	flag.DurationVar(&o.seconds, "for", 10*time.Second, "how long each part is measured")
	flag.IntVar(&o.turns, "turns", 20, "the turns of a run")
	flag.IntVar(&o.pieces, "pieces", 20, "the pieces in which an answer arrives")
	flag.IntVar(&o.answerBytes, "answer-bytes", 1200, "the text of an answer")
	flag.IntVar(&o.resultBytes, "result-bytes", 4096, "the text of a tool result")
	flag.IntVar(&o.starts, "starts", 100, "runs per second that the part start places")
	flag.IntVar(&o.longTurns, "long-turns", 200, "the turns of the run in the part long")
	flag.BoolVar(&o.server, "server", true, "every hook of a product, and the runs are woken through the service of the copy")
	spread := kit.SpreadFlags()
	flag.Parse()
	if spread.Wanted() {
		kit.Exit(spread.Run("turns", *out))
	}
	runtime.GOMAXPROCS(*procs)

	var err error
	o.rates, err = kit.Ints(*rates)
	if err = errors.Join(err, o.check()); err != nil {
		kit.Exit(err)
	}
	parts := strings.Split(*measure, ",")
	if *skew {
		parts = []string{"skew"}
	}
	if *measure == "all" && !*skew {
		parts = []string{"paced", "skew", "saturated", "start", "long", "parts"}
	}
	report := kit.NewReport("turns", map[string]any{
		"family": o.family, "gomaxprocs": *procs, "rates": o.rates, "think_ms": o.think.Milliseconds(), "for_s": o.seconds.Seconds(),
		"turns_per_run": o.turns, "pieces": o.pieces, "answer_bytes": o.answerBytes, "result_bytes": o.resultBytes,
		"starts_per_s": o.starts, "long_turns": o.longTurns, "measure": parts, "server": o.server, "stores": "in memory",
	})
	err = o.measure(parts, report.Metrics)
	kit.Exit(errors.Join(report.Write(*out), err))
}

// check refuses a run without a turn.
func (o options) check() error {
	if o.turns < 1 || o.longTurns < 1 {
		return errors.New("a run has at least one turn")
	}
	return nil
}

// measure runs the parts in their order. The part "parts" compares itself with what "saturated" found.
func (o options) measure(parts []string, metrics map[string]any) error {
	text := kit.NewText(1 << 20)
	var perTurn time.Duration
	for _, part := range parts {
		var got any
		var err error
		switch part {
		case "paced":
			got, err = o.paced(text)
		case "skew":
			got, err = o.skew(text)
		case "saturated":
			var r result
			if r, err = o.load(text, load{runs: 32, think: 0}); err == nil {
				got, perTurn = r.metrics(), r.cpu
			}
		case "start":
			got, err = o.start(text)
		case "long":
			got, err = o.long(text)
		case "parts":
			got, err = o.parts(text, perTurn)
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

// calls returns what the runs do: they read, they search, and every fifth call makes a change.
func calls(turns int) []kit.Call {
	out := make([]kit.Call, turns)
	for i := range out {
		tool := kit.ToolRead
		switch i % 5 {
		case 1, 3:
			tool = kit.ToolBash
		case 4:
			tool = kit.ToolSave
		}
		out[i] = kit.CallOf(tool, i)
	}
	return out
}

// load is one load on the engine.
type load struct {
	runs  int           // at the same time; a run that ends is followed by the next one
	think time.Duration // the middle time of a model step; 0: no time at all
	heavy bool          // one organization has half of the runs
	turns int           // of a run; 0: as in the options
}

// result is what was measured under a load.
type result struct {
	own        []time.Duration // of the turns of all organizations but the first one
	first      []time.Duration // of the turns of the first one
	starts     []time.Duration
	pauses     []time.Duration
	took       time.Duration
	cpu        time.Duration // per turn, with the load generator
	generator  time.Duration // per turn, alone
	objects    float64       // per turn
	bytes      float64       // per turn
	request    float64       // bytes per request
	statements float64       // per turn
	used       time.Duration // processor time in all
	collector  time.Duration // of that, the collector
}

const organizations = 20

// load puts a load on a new engine copy and measures it for a while, after a time in which it gets even.
func (o options) load(text *kit.Text, l load) (r result, err error) {
	turns := o.turns
	if l.turns > 0 {
		turns = l.turns
	}
	streams, err := kit.Streams(o.family, text, o.answerBytes, calls(turns-1))
	if err != nil {
		return r, err
	}
	var (
		c        *kit.Copy
		counts   atomic.Bool // the time that counts has begun
		over     atomic.Bool
		sent     atomic.Int64 // bytes of requests
		requests atomic.Int64
		placing  sync.WaitGroup
		mu       sync.Mutex
		failed   error
	)
	place := func(n int) {
		org := n % organizations
		if l.heavy && n%2 == 0 {
			org = 0
		} else if l.heavy {
			org = 1 + n/2%(organizations-1)
		}
		if err := c.Place(org, n); err != nil {
			mu.Lock()
			failed = errors.Join(failed, err)
			mu.Unlock()
		}
	}
	c, err = kit.NewCopy(kit.Setup{
		Family: o.family, Tools: kit.Tools(text), Server: o.server,
		Answer: func(run *kit.Run, req port.StepRequest) kit.Answer {
			if counts.Load() && len(req.Content.Sections) > 0 {
				requests.Add(1)
				sent.Add(int64(size(req.Content)))
			}
			// Steps of one length would end together: they take between half and one and a half of the middle time.
			takes := l.think/2 + l.think*time.Duration((run.Number*31+run.Steps*17)%101)/100
			a := kit.Answer{Data: streams[min(run.Steps, turns-1)], Takes: takes, Usage: port.Usage{Input: 1000, Output: 100}}
			if takes > 0 {
				a.Pieces = o.pieces
			}
			return a
		},
		Result: func(run *kit.Run, _ port.ToolPlan) port.ToolResult {
			return port.ToolResult{Body: text.Cut(run.Number*100+run.Steps, o.resultBytes)}
		},
		OnTurn: func(run *kit.Run, own time.Duration) {
			if !counts.Load() {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if run.Org == 0 {
				r.first = append(r.first, own)
			} else {
				r.own = append(r.own, own)
			}
		},
		OnStart: func(_ *kit.Run, took time.Duration) {
			if counts.Load() {
				mu.Lock()
				r.starts = append(r.starts, took)
				mu.Unlock()
			}
		},
		OnEnd: func(run *kit.Run) {
			if !over.Load() {
				placing.Go(func() { place(run.Data.(int)) })
			}
		},
	})
	if err != nil {
		return r, err
	}
	if r.generator, err = c.Cost(turns, 20_000); err != nil {
		return r, err
	}

	// The runs begin one after the other over the time that a run takes, so that their turns and their ends are spread.
	life := l.think * time.Duration(turns)
	begin := time.Now()
	for n := range l.runs {
		time.Sleep(time.Until(begin.Add(life * time.Duration(n) / time.Duration(l.runs))))
		place(n)
	}
	time.Sleep(2 * time.Second)
	before, turned, asked := kit.UsedNow(), c.Engine.Stats().Turns, c.State.Count()
	counts.Store(true)
	time.Sleep(o.seconds)
	counts.Store(false)
	after := kit.UsedNow()
	done, statements := float64(c.Engine.Stats().Turns-turned), float64(c.State.Count()-asked)
	r.pauses = before.Pauses()
	over.Store(true)
	placing.Wait()
	if err := c.Settle(life*2 + 30*time.Second); err != nil {
		return r, err
	}

	mu.Lock()
	defer mu.Unlock()
	if done == 0 {
		return r, errors.New("no turn ended")
	}
	r.took = after.At.Sub(before.At)
	r.used, r.collector = after.CPU-before.CPU, after.Collect-before.Collect
	r.cpu = time.Duration(float64(after.CPU-before.CPU) / done)
	r.objects, r.bytes = float64(after.Objects-before.Objects)/done, float64(after.Bytes-before.Bytes)/done
	r.request, r.statements = float64(sent.Load())/float64(max(requests.Load(), 1)), statements/done
	return r, errors.Join(failed, problems(c), c.Close())
}

func problems(c *kit.Copy) error {
	if list := c.Problems(); len(list) > 0 {
		return errors.New(strings.Join(list, "; "))
	}
	return nil
}

func size(content dialect.Content) (n int) {
	for _, s := range content.Sections {
		for _, b := range s.Data {
			n += len(b)
		}
	}
	return n
}

// all returns the own work of every turn.
func (r result) all() []time.Duration { return slices.Concat(r.own, r.first) }

func (r result) rate() float64 { return float64(len(r.own)+len(r.first)) / r.took.Seconds() }

func (r result) metrics() map[string]any {
	return map[string]any{
		"turns_per_s": kit.Round(r.rate(), 1), "own_work": kit.Times(r.all()), "cpu_ms_per_turn": kit.Millis(r.cpu),
		"generator_cpu_ms_per_turn": kit.Millis(r.generator), "generator_cpu_share": kit.Share(r.generator, r.cpu),
		"cpu_used": kit.Round(r.cpu.Seconds()*r.rate(), 2), "allocations_per_turn": kit.Round(r.objects, 0),
		"allocated_bytes_per_turn": kit.Round(r.bytes, 0), "request_bytes": kit.Round(r.request, 0),
		"collector_cpu_share":       kit.Share(r.collector, r.used),
		"store_statements_per_turn": kit.Round(r.statements, 2), "collector_pause": kit.Times(r.pauses),
	}
}

// ownLimit is what GT1 allows for the own work of a turn without journal writes, at the 99th percentile.
const ownLimit = 20 * time.Millisecond

// paced asks for more and more turns per second. A rate is held when nearly all of its turns came and GT1 held (GT2).
func (o options) paced(text *kit.Text) (any, error) {
	steps, held := []any{}, 0
	for _, rate := range o.rates {
		runs := max(1, int(float64(rate)*o.think.Seconds()))
		r, err := o.load(text, load{runs: runs, think: o.think})
		if err != nil {
			return nil, err
		}
		m := r.metrics()
		m["asked_turns_per_s"], m["runs"] = rate, runs
		steps = append(steps, m)
		times := slices.Sorted(slices.Values(r.all()))
		if r.rate() >= 0.95*float64(rate) && kit.Quantile(times, 0.99) <= ownLimit {
			held = max(held, rate)
		}
		kit.Logf("paced: %d asked, %.0f turns per second", rate, r.rate())
		kit.Rest()
	}
	return map[string]any{"rates": steps, "highest_rate_held": held}, nil
}

// skew compares the turns of the other organizations when one organization makes half of all turns with their turns when
// all organizations make about as many, under the same load (GT18b).
func (o options) skew(text *kit.Text) (any, error) {
	rate := o.rates[len(o.rates)/2]
	l := load{runs: max(organizations, int(float64(rate)*o.think.Seconds())), think: o.think}
	even, err := o.load(text, l)
	if err != nil {
		return nil, err
	}
	kit.Rest()
	l.heavy = true
	heavy, err := o.load(text, l)
	if err != nil {
		return nil, err
	}
	p99 := func(list []time.Duration) time.Duration {
		return kit.Quantile(slices.Sorted(slices.Values(list)), 0.99)
	}
	return map[string]any{
		"asked_turns_per_s": rate, "turns_per_s_even": kit.Round(even.rate(), 1), "turns_per_s_skewed": kit.Round(heavy.rate(), 1),
		"share_of_the_heavy_one": kit.Share(len(heavy.first), len(heavy.first)+len(heavy.own)),
		"others_even":            kit.Times(even.own), "others_skewed": kit.Times(heavy.own), "heavy_one": kit.Times(heavy.first),
		"p99_change": kit.Round(float64(p99(heavy.own))/float64(p99(even.own))-1, 4),
	}, nil
}

// start places runs at an even rate and measures the time from the place to the first request (GT4).
func (o options) start(text *kit.Text) (any, error) {
	const turns = 5
	runs := max(1, int(float64(o.starts)*o.think.Seconds()*turns))
	r, err := o.load(text, load{runs: runs, think: o.think, turns: turns})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"runs_per_s": kit.Round(float64(len(r.starts))/r.took.Seconds(), 1), "turns_per_s": kit.Round(r.rate(), 1),
		"place_to_request": kit.Times(r.starts),
	}, nil
}
