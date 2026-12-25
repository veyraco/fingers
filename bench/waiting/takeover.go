package main

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/veyraco/fingers/bench/internal/kit"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// The bounds that the takeover of a run is compared with, and the longest that the part waits for the last run.
const (
	soonBound = 15 * time.Second // for runs that a person waits for
	lastBound = 30 * time.Second // for every run
	giveUp    = 90 * time.Second
)

// lostRun is a run whose copy died.
type lostRun struct {
	from time.Duration // the death of its own copy
	back time.Duration // its next request; 0: none yet
}

// deaths notes when the runs of dead copies ask the model again. A request of a run before its copy dies never counts.
type deaths struct {
	mu   sync.Mutex
	runs map[core.RunID]*lostRun
	last time.Duration // the last death
	left int           // runs that have not come back
}

// died notes a death and the runs that the copy had. A run that had come back to this copy after an earlier death is lost once
// more; one that had not come back waits since the first.
func (d *deaths) died(at time.Duration, runs []core.RunID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.last = at
	for _, run := range runs {
		if known := d.runs[run]; known != nil && known.back == 0 {
			continue
		}
		d.runs[run] = &lostRun{from: at}
		d.left++
	}
}

// asked notes a request of a run.
func (d *deaths) asked(at time.Duration, run core.RunID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if r := d.runs[run]; r != nil && r.back == 0 {
		r.back = at
		d.left--
	}
}

// waits returns how long the runs were without a copy, each from the death of its own copy, and from the last death; from
// there it is 0 for a run that came back before it.
func (d *deaths) waits() (own, last []time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range d.runs {
		if r.back == 0 {
			continue
		}
		own = append(own, r.back-r.from)
		last = append(last, max(0, r.back-d.last))
	}
	return own, last
}

func (d *deaths) missing() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.left
}

// takeoverRuns returns the runs of the installation in the part takeover, and the copies that die. The copies that stay always
// have room for all of them within their plan: one at its plan takes no shard, and runs would stay without a copy. So they are
// full to their plan after the last death, or, with -copy-runs, every copy has so many runs before the first one, and the plan
// has to leave room for those of the dead.
func (o options) takeoverRuns() (runs, dying int, err error) {
	dying = 1
	if o.again > 0 {
		dying = 2
	}
	if o.copies <= dying {
		return 0, 0, fmt.Errorf("%d copies cannot die and leave one of %d", dying, o.copies)
	}
	room := o.plan * (o.copies - dying)
	if o.copyRuns == 0 {
		return room, dying, nil
	}
	if runs = o.copyRuns * o.copies; o.copyRuns < 0 || runs > room {
		return 0, 0, fmt.Errorf("%d copies with %d runs do not fit into a plan of %d when %d die", o.copies, o.copyRuns, o.plan, dying)
	}
	return runs, dying, nil
}

// takeover lets one copy of a working installation die, or two one after the other, and measures how long its runs wait for
// their next request (GT12) and the numbers of package shard that are guesses, with the real engine behind them (GR688). Every
// run makes three fast turns and then slow ones of 10 to 30 s.
func (o options) takeover() (any, error) {
	runs, dying, err := o.takeoverRuns()
	if err != nil {
		return nil, err
	}
	const quick = 3
	text := kit.NewText(1 << 20)
	list := make([]kit.Call, 60)
	for i := range list {
		list[i] = kit.CallOf(kit.ToolRead, i)
	}
	streams, err := kit.Streams(o.family, text, 300, list)
	if err != nil {
		return nil, err
	}
	lost := &deaths{runs: map[core.RunID]*lostRun{}}
	var settling sync.WaitGroup // the runs that have fast turns before them
	settling.Add(runs)
	clock := core.NewRuntime()
	var known []core.RunID
	var mu sync.Mutex
	site, err := kit.NewSite(kit.Setup{
		Family: o.family, Tools: kit.Tools(text), Shards: uint16(o.shards), Server: true, Plan: o.plan, Latency: o.latency,
		Answer: func(run *kit.Run, _ port.StepRequest) kit.Answer {
			lost.asked(clock.Steady(), run.Ref.Run)
			a := kit.Answer{Data: streams[min(run.Steps, len(list))], Usage: port.Usage{Input: 1000, Output: 100}}
			if run.Steps == quick {
				mu.Lock()
				known = append(known, run.Ref.Run)
				mu.Unlock()
				settling.Done()
			}
			if run.Steps >= quick {
				a.Takes = 10*time.Second + 20*time.Second*time.Duration((run.Number*7919+run.Steps*104729)%1000)/1000
			}
			return a
		},
		Result: func(run *kit.Run, _ port.ToolPlan) port.ToolResult {
			return port.ToolResult{Body: text.Cut(run.Number*100+run.Steps, 8<<10)}
		},
	})
	if err != nil {
		return nil, err
	}
	var copies []*kit.Copy
	for n := range o.copies {
		c, err := site.Start(byte(n + 1))
		if err != nil {
			return nil, err
		}
		copies = append(copies, c)
	}
	if err := site.Claimed(copies...); err != nil {
		return nil, err
	}
	began := time.Now()
	if !even(copies, 2, time.Minute) {
		return nil, errors.New("the shards did not spread evenly")
	}
	spread := time.Since(began)

	var placing sync.WaitGroup
	errs := make([]error, 32) // one for each task
	for task := range errs {
		placing.Go(func() {
			for n := task; n < runs && errs[task] == nil; n += len(errs) {
				errs[task] = copies[n%len(copies)].Place(n%20, nil)
			}
		})
	}
	placing.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	settling.Wait()
	kit.Logf("takeover: %d runs work", runs)

	const watched = 10 * time.Second
	calmLooks, calmAll := counted(copies)
	time.Sleep(watched)
	looks, all := counted(copies)
	calm, calmRate := kit.Share(looks-calmLooks, all-calmAll), kit.Round(float64(all-calmAll)/watched.Seconds(), 0)
	// The lease of a copy that dies right after a renewal runs longest. So the moment is a different one in every round.
	time.Sleep(rand.N(3 * time.Second))

	living, busyFrom := copies[dying:], time.Now()
	looks, all = counted(living)
	most, stop := watch(living)
	for n, victim := range copies[:dying] {
		if n > 0 {
			time.Sleep(o.again)
		}
		mu.Lock()
		held := slices.Clone(known)
		mu.Unlock()
		held = slices.DeleteFunc(held, func(run core.RunID) bool { return !victim.Holds(run) })
		victim.Kill()
		lost.died(clock.Steady(), held)
	}
	for began := time.Now(); lost.missing() > 0 && time.Since(began) < giveUp; {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(time.Second)
	stop()
	busyLooks, busyAll := counted(living)
	own, last := lost.waits()
	over := func(list []time.Duration, bound time.Duration) (n int) {
		for _, d := range list {
			if d > bound {
				n++
			}
		}
		return n
	}
	out := map[string]any{
		"runs": runs, "copies_that_die": dying, "even_after_ms": kit.Millis(spread), "runs_of_the_dead_copies": len(own) + lost.missing(),
		"runs_that_did_not_come_back": lost.missing(), "own_death_to_next_request": kit.Times(own), "last_death_to_next_request": kit.Times(last),
		"over_15_s_after_the_last_death": over(last, soonBound), "over_30_s_after_the_last_death": over(last, lastBound),
		"over_30_s_after_the_own_death": over(own, lastBound), "most_runs_of_a_copy": most(), "most_runs_to_plan": kit.Share(most(), o.plan),
		"look_share_of_statements_calm": calm, "look_share_of_statements_takeover": kit.Share(busyLooks-looks, busyAll-all),
		"watched_s": kit.Round(time.Since(busyFrom).Seconds(), 1), "statements_per_s_calm": calmRate,
	}
	var faults []string
	retries := uint64(0)
	for _, c := range living {
		faults = append(faults, c.Faults()...)
		retries += c.Engine.Stats().ModelRetries
	}
	out["model_steps_tried_again"] = retries
	if len(faults) > 0 {
		return nil, errors.New(strings.Join(faults, "; "))
	}
	return out, nil
}

// even waits until no copy holds more than spread shards more than another one.
func even(copies []*kit.Copy, spread int, limit time.Duration) bool {
	for began := time.Now(); time.Since(began) < limit; time.Sleep(20 * time.Millisecond) {
		var held []int
		for _, c := range copies {
			held = append(held, c.Engine.Stats().Shards)
		}
		if slices.Max(held)-slices.Min(held) <= spread {
			return true
		}
	}
	return false
}

// counted returns the statements with which the keepers look for shards, and all that the copies made.
func counted(copies []*kit.Copy) (looks, all int64) {
	for _, c := range copies {
		looks += c.Looks.Count("Leases", "ClaimShards", "ShardsOf")
		all += c.Looks.Count() + c.State.Count()
	}
	return looks, all
}

// watch notes the most runs that one of the copies has at a moment, until stop is called.
func watch(copies []*kit.Copy) (most func() int, stop func()) {
	var watching sync.WaitGroup
	end, found := make(chan struct{}), 0
	watching.Go(func() {
		for {
			for _, c := range copies {
				runs, _, _ := c.Engine.Load()
				found = max(found, runs)
			}
			select {
			case <-end:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	})
	return func() int { return found }, func() { close(end); watching.Wait() }
}
