// Command prefix plays many recorded runs and looks at every request: do the bytes before its last cache mark begin with those
// that the provider has from the request before it (gate GT13, measurement ME-5)? The same runs show how many tokens the
// saver saves, what pictures do to the cache, and how far the estimate of the tokens is from the count (ME-3).
//
//	go run ./bench/prefix                   1,000 runs with the saver and 1,000 without it, about a minute
//
// The runs are made up and so is the count of the tokens: the numbers show that the parts work together, not what a customer
// saves. docs/notes/bench/README.md describes the output. The program ends with status 1 when one request breaks the rule.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/veyraco/fingers/bench/internal/kit"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/ee/saving"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/engine/compact/control"
	"github.com/veyraco/fingers/port"
)

// options are the settings of the program.
type options struct {
	runs      int // of all families together
	turns     int
	compactAt int // tokens
	pictures  int // runs with pictures
	imageSize int // bytes
	parallel  int
}

func main() {
	var o options
	measure := flag.String("measure", "all", "all, or some of runs,pictures")
	out := flag.String("out", "", "write the result to this file too")
	flag.IntVar(&o.runs, "runs", 1000, "the runs, half of them for each request family")
	flag.IntVar(&o.turns, "turns", 30, "the turns of a run")
	flag.IntVar(&o.compactAt, "compact-at", 24_000, "the compaction threshold in tokens, small so that long runs are not needed")
	flag.IntVar(&o.pictures, "picture-runs", 50, "the runs in which every third result is a picture")
	flag.IntVar(&o.imageSize, "picture-bytes", 60_000, "the bytes of a picture")
	flag.IntVar(&o.parallel, "parallel", 64, "the runs at the same time")
	spread := kit.SpreadFlags()
	flag.Parse()
	if spread.Wanted() {
		kit.Exit(spread.Run("prefix", *out))
	}
	if err := o.check(); err != nil {
		kit.Exit(err)
	}

	parts := strings.Split(*measure, ",")
	if *measure == "all" {
		parts = []string{"runs", "pictures"}
	}
	report := kit.NewReport("prefix", map[string]any{
		"runs": o.runs, "turns_per_run": o.turns, "compact_at_tokens": o.compactAt, "picture_runs": o.pictures,
		"picture_bytes": o.imageSize, "parallel": o.parallel, "measure": parts, "token_count": "made up",
	})
	err := o.measure(parts, report.Metrics)
	kit.Exit(errors.Join(report.Write(*out), err))
}

// check refuses a run without a turn.
func (o options) check() error {
	if o.turns < 1 {
		return errors.New("a run has at least one turn")
	}
	return nil
}

func (o options) measure(parts []string, metrics map[string]any) error {
	text := kit.NewText(1 << 20)
	var errs []error
	for _, part := range parts {
		switch part {
		case "runs":
			for _, family := range []string{dialect.AnthropicMessages, dialect.OpenAIChat} {
				plain, first := o.play(text, job{family: family, runs: max(1, o.runs/2)})
				saved, second := o.play(text, job{family: family, runs: max(1, o.runs/2), saver: true})
				metrics[family] = map[string]any{
					"without_saver": plain.metrics(), "with_saver": saved.metrics(),
					"input_tokens_saved":    kit.Round(1-float64(saved.input())/float64(plain.input()), 4),
					"uncached_tokens_saved": kit.Round(1-saved.uncached()/plain.uncached(), 4),
				}
				errs = append(errs, first, second)
				kit.Logf("%s: done", family)
			}
		case "pictures": // only one model of the made-up catalogue takes them
			t, err := o.play(text, job{family: dialect.AnthropicMessages, runs: o.pictures, saver: true, pictures: true})
			m := t.metrics()
			m["pictures_per_run"] = (o.turns + 1) / 3
			m["most_pictures_of_a_request"], m["requests_that_left_pictures_out"] = t.most, t.trimmed
			for trimmed, name := range map[bool]string{false: "until_pictures_are_left_out", true: "from_then_on"} {
				if s := t.pictured[trimmed]; s != nil {
					m["expected_cache_read_share_"+name] = kit.Share(s.cached, s.bytes)
				}
			}
			metrics[part], errs = m, append(errs, err)
		default:
			errs = append(errs, fmt.Errorf("%s: there is no such part", part))
		}
	}
	return errors.Join(errs...)
}

// job is a set of runs of one kind.
type job struct {
	family   string
	runs     int
	saver    bool
	pictures bool
}

// totals is what the requests of a set of runs were.
type totals struct {
	runs, requests, first, rebuilt, followed, equal int
	actions                                         map[control.Action]int
	bytes, cachedBytes, largest                     int
	tokens                                          int     // of the requests of the runs
	cached                                          float64 // tokens
	summaryTokens, summaryOutput                    int     // of the calls for summaries
	summaryCached                                   float64
	trimmed                                         int                     // requests in which older pictures gave way
	most                                            int                     // pictures in one request
	pictured                                        map[bool]*pictureShares // before the first of them in a run, and from it on
	estimates                                       map[string][]float64
	breaks                                          int    // requests that broke the rule, also those after a compaction
	broken                                          string // the first of them
}

// err names the requests that broke the rule, or is nil.
func (t *totals) err() error {
	if t.breaks == 0 {
		return nil
	}
	return fmt.Errorf("%d of %d requests behind another one do not begin with what the provider has from it, the first: %s",
		t.breaks, t.requests-t.first, t.broken)
}

// input returns the tokens of all requests, those for summaries among them, and uncached those that the provider does not find
// in its cache.
func (t *totals) input() int { return t.tokens + t.summaryTokens }

func (t *totals) uncached() float64 { return float64(t.input()) - t.cached - t.summaryCached }

func (t *totals) metrics() map[string]any {
	errorsOf := map[string]any{}
	for name, list := range t.estimates {
		slices.Sort(list)
		errorsOf[name] = map[string]any{
			"count": len(list), "median": kit.Round(kit.Quantile(list, 0.5), 4), "p95": kit.Round(kit.Quantile(list, 0.95), 4),
		}
	}
	return map[string]any{
		"runs": t.runs, "requests": t.requests, "first_requests": t.first, "requests_after_a_compaction_or_pruning": t.rebuilt,
		"requests_that_follow": t.followed, "equal": t.equal, "equal_share": kit.Share(t.equal, t.followed),
		"compactions": t.actions[control.Compacted], "prunings": t.actions[control.Pruned], "failed_compactions": t.actions[control.Failed],
		"expected_cache_read_share": kit.Share(t.cachedBytes, t.bytes), "largest_request_bytes": t.largest,
		"input_tokens_per_run":            kit.Round(float64(t.input())/float64(max(t.runs, 1)), 0),
		"uncached_tokens_per_run":         kit.Round(t.uncached()/float64(max(t.runs, 1)), 0),
		"summary_input_tokens_per_run":    kit.Round(float64(t.summaryTokens)/float64(max(t.runs, 1)), 0),
		"summary_uncached_tokens_per_run": kit.Round((float64(t.summaryTokens)-t.summaryCached)/float64(max(t.runs, 1)), 0),
		"summary_output_tokens_per_run":   kit.Round(float64(t.summaryOutput)/float64(max(t.runs, 1)), 0),
		"token_estimate_error":            errorsOf,
	}
}

// state is what the program knows about the requests of one run. The task of the run alone uses it.
type state struct {
	last    *request // nil before the first one
	tokens  int      // of the last request
	bytes   int      // of the last request
	rebuilt bool     // the engine made the conversation shorter since then
	counter core.TokenCounter
	model   string
	// trims says that the engine left older pictures out since the last request, and trimmed that it ever did.
	trims, trimmed bool
}

// noted keeps what a report means for the next request.
func (s *state) noted(a control.Action) {
	if a == control.PicturesLeftOut {
		s.trims = true
	} else {
		s.rebuilt = true
	}
}

// pictureShares are the bytes that were sent, and those of them that the provider can read from its cache.
type pictureShares struct{ bytes, cached int }

// summarizer writes the summaries, and counts what is asked as look does for a run. The task of the run calls it.
type summarizer struct {
	c      **kit.Copy
	answer kit.Answer
}

// Step implements port.ModelStepper.
func (m summarizer) Step(ctx context.Context, req port.StepRequest) (port.StepStream, error) {
	count, read := tokens(req.Content), 0
	if run := (*m.c).Find(req.Run); run != nil {
		if last := run.Data.(*state).last; last != nil && newRequest(req.Content).follows(last) {
			read = int(float64(count) * float64(len(last.stable)+len(last.cached)) / float64(size(req.Content)))
		}
	}
	a := m.answer
	a.Usage = port.Usage{Input: uint64(count - read), CachedInput: uint64(read), Output: 500}
	return kit.Always(a).Step(ctx, req)
}

// play plays the runs of a job and looks at their requests.
func (o options) play(text *kit.Text, j job) (*totals, error) {
	t := &totals{actions: map[control.Action]int{}, estimates: map[string][]float64{}, pictured: map[bool]*pictureShares{}}
	calls := make([]kit.Call, o.turns-1)
	for i := range calls {
		switch i % 3 {
		case 0:
			calls[i] = kit.CallOf(kit.ToolRead, i)
		case 1:
			calls[i] = kit.CallOf(kit.ToolBash, i)
		default: // the file that was read two turns before, once more
			calls[i] = kit.CallOf(kit.ToolRead, i-2)
		}
	}
	streams, err := kit.Streams(j.family, text, 400, calls)
	if err != nil {
		return t, err
	}
	summary, err := kit.Streams(j.family, text, 2000, nil)
	if err != nil {
		return t, err
	}
	pictures := make([][]byte, 0, o.turns)
	random := rand.New(rand.NewPCG(5, 5))
	for range o.turns {
		data := make([]byte, o.imageSize)
		for i := range data {
			data[i] = byte(random.Uint32())
		}
		pictures = append(pictures, data)
	}

	var (
		c      *kit.Copy
		placed atomic.Int64
		mu     sync.Mutex
		failed error
	)
	place := func() {
		n := int(placed.Add(1))
		if n > j.runs {
			return
		}
		if err := c.Place(n%20, &state{}); err != nil {
			mu.Lock()
			failed = errors.Join(failed, err)
			mu.Unlock()
		}
	}
	c, err = kit.NewCopy(kit.Setup{
		Family: j.family, Tools: kit.Tools(text), Keep: j.pictures,
		Record: func(r *port.ModelRecord) { r.CompactAt = uint32(o.compactAt) },
		Context: func(defs port.Definitions) engine.ContextControl {
			return control.New(control.Deps{
				RT: core.NewRuntime(), Defs: defs, Families: kit.Families(),
				Model: summarizer{c: &c, answer: kit.Answer{Data: summary[0]}},
				Saver: func(s control.Setup) compact.Saver {
					if run := c.Find(s.Run.Run); run != nil {
						own := run.Data.(*state)
						own.counter, own.model = s.Counter, s.CounterModel
					}
					if !j.saver {
						return compact.SaveNothing{}
					}
					return saving.New(saving.Config{
						Counter: s.Counter, Model: s.CounterModel, CompactAt: int(s.Model.CompactAt), KeepRecentTokens: s.KeepTokens,
					})
				},
				Observe: func(r control.Report) {
					if run := c.Find(r.Run); run != nil {
						run.Data.(*state).noted(r.Action)
					}
					mu.Lock()
					t.actions[r.Action]++
					t.summaryTokens += int(r.Usage.Input + r.Usage.CachedInput)
					t.summaryCached += float64(r.Usage.CachedInput)
					t.summaryOutput += int(r.Usage.Output)
					mu.Unlock()
				},
			})
		},
		Answer: func(run *kit.Run, req port.StepRequest) kit.Answer {
			usage := t.look(&mu, run, req.Content)
			return kit.Answer{Data: streams[min(run.Steps, len(calls))], Usage: usage}
		},
		Result: func(run *kit.Run, p port.ToolPlan) port.ToolResult {
			turn := run.Steps - 1 // of the call: the answer with it was counted
			if j.pictures && turn%3 == 0 {
				data := pictures[turn]
				return port.ToolResult{Content: []dialect.ContentPart{{Kind: dialect.ContentImage, Image: dialect.ImageRef{
					MediaType: "image/png", Size: uint64(len(data)), Hash: sha256.Sum256(data), Data: data,
				}}}}
			}
			if p.Tool == kit.ToolBash {
				return port.ToolResult{Body: text.Cut(run.Number*100+turn, 8<<10), Details: []byte(`{"full":"season/output.txt"}`)}
			}
			body := text.Cut(run.Number*100+turn-turn%3, 3<<10) // the same file gives the same text
			hash := sha256.Sum256(body)
			return port.ToolResult{Body: body, Details: []byte(`{"contentHash":"` + hex.EncodeToString(hash[:]) + `"}`)}
		},
		OnEnd: func(*kit.Run) {
			mu.Lock()
			t.runs++
			mu.Unlock()
			go place()
		},
	})
	if err != nil {
		return t, err
	}
	for range o.parallel {
		place()
	}
	for began := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		mu.Lock()
		done, err := t.runs >= j.runs, failed
		mu.Unlock()
		if err != nil {
			return t, err
		}
		if done {
			break
		}
		if time.Since(began) > 10*time.Minute {
			return t, errors.New("the runs did not end")
		}
	}
	if err := c.Settle(time.Minute); err != nil {
		return t, err
	}
	mu.Lock()
	defer mu.Unlock()
	err = t.err()
	if list := c.Problems(); len(list) > 0 {
		err = errors.Join(err, errors.New(strings.Join(list, "; ")))
	}
	return t, errors.Join(err, c.Close())
}

// look compares a request with the one before it, and returns the count that the provider would report.
func (t *totals) look(mu *sync.Mutex, run *kit.Run, content dialect.Content) port.Usage {
	s, now := run.Data.(*state), newRequest(content)
	size, count := size(content), tokens(content)
	cached, equal := 0, true
	first, rebuilt := s.last == nil, s.rebuilt
	shown := pictures(content)
	trims := !first && !rebuilt && s.trims // more than 20 pictures, FG26
	switch {
	case first:
	case trims: // the provider still has what stands before the messages, and perhaps a part of them
		if equal = now.sameStable(s.last); equal {
			cached = len(now.stable)
		}
	case rebuilt: // the conversation is another one; what stands before it is the same
		if equal = now.sameStable(s.last); equal {
			cached = len(now.stable)
		}
	default:
		if equal = now.follows(s.last); equal {
			cached = len(s.last.stable) + len(s.last.cached)
		}
	}
	part := float64(cached) / float64(size)
	estimates := map[string]float64{}
	if s.counter != nil {
		off := func(estimate int) float64 {
			return max(float64(estimate-count), float64(count-estimate)) / float64(count)
		}
		whole := s.counter.Count(s.model, make([]byte, size))
		if first {
			estimates["first_request"] = off(whole)
		} else {
			estimates["later_request_from_its_bytes"] = off(whole)
			if !rebuilt && !trims { // as the engine reckons: the last count and the estimate of what came after it
				estimates["later_request_from_the_last_count"] = off(s.tokens + s.counter.Count(s.model, make([]byte, max(size-s.bytes, 0))))
			}
		}
	}
	s.last, s.tokens, s.bytes, s.rebuilt = now, count, size, false
	s.trims, s.trimmed = false, s.trimmed || trims

	mu.Lock()
	defer mu.Unlock()
	t.requests++
	t.most = max(t.most, shown)
	if t.pictured != nil {
		if t.pictured[s.trimmed] == nil {
			t.pictured[s.trimmed] = new(pictureShares)
		}
		t.pictured[s.trimmed].bytes += size
		t.pictured[s.trimmed].cached += cached
	}
	t.bytes, t.cachedBytes, t.largest = t.bytes+size, t.cachedBytes+cached, max(t.largest, size)
	t.tokens, t.cached = t.tokens+count, t.cached+part*float64(count)
	for name, value := range estimates {
		t.estimates[name] = append(t.estimates[name], value)
	}
	switch {
	case first:
		t.first++
	case rebuilt:
		t.rebuilt++
	case trims:
		t.trimmed++
	default:
		t.followed++
		if equal {
			t.equal++
		}
	}
	if !equal {
		if t.breaks++; t.breaks == 1 {
			t.broken = fmt.Sprintf("request %d of run %d", run.Steps+1, run.Number)
		}
	}
	read := uint64(part * float64(count))
	return port.Usage{Input: uint64(count) - read, CachedInput: read, Output: 120}
}
