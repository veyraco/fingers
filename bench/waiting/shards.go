package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/veyraco/fingers/bench/internal/kit"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	statemem "github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/shard"
)

// site is the connection of one copy to the run store: every statement takes a while, and after the death of the copy none
// ever ends.
type site struct {
	*kit.Statements
	latency time.Duration
	dead    atomic.Bool
}

// Point implements core.Runtime.
func (s *site) Point(name string) {
	if s.dead.Load() {
		select {}
	}
	s.Statements.Point(name)
	if !strings.HasSuffix(name, "/answer") {
		s.Sleep(s.latency)
	}
}

// member is one engine copy as the keeper sees it. It holds runs and does nothing with them: it lists the runs of a shard when
// it gets one, as the engine does.
type member struct {
	id     core.CopyID
	site   *site
	store  runstate.Store
	keeper *shard.Keeper
	listed func(g runstate.ShardGrant)

	mu   sync.Mutex
	held map[core.RunShard]int // the runs of each held shard
	runs int
	most int
}

var _ shard.Owner = (*member)(nil)

// Adopt implements shard.Owner.
func (m *member) Adopt(g runstate.ShardGrant, _ *runstate.Lease) {
	m.mu.Lock()
	m.held[g.Shard] = 0
	m.mu.Unlock()
	m.site.Go("bench/list", func() {
		const page = 500
		fence, after, found := core.Fence{Shard: g.Shard, Copy: m.id, Epoch: g.Epoch}, runstate.RunCursor{}, 0
		for {
			rows, err := m.store.RunsOfShard(context.Background(), fence, after, page)
			if err != nil {
				return // the shard is gone again
			}
			if found += len(rows); len(rows) < page {
				break
			}
			last := rows[len(rows)-1]
			after = runstate.RunCursor{Org: last.Org, Run: last.ID}
		}
		m.mu.Lock()
		if _, ok := m.held[g.Shard]; ok {
			m.held[g.Shard], m.runs = found, m.runs+found
			m.most = max(m.most, m.runs)
		}
		m.mu.Unlock()
		m.listed(g)
	})
}

// Lose implements shard.Owner.
func (m *member) Lose(s core.RunShard) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs -= m.held[s]
	delete(m.held, s)
	return true
}

// Keep implements shard.Owner. Lose has returned long before anybody asks.
func (m *member) Keep(core.RunShard) bool { return false }

// Suspend implements shard.Owner.
func (m *member) Suspend(string) {}

// Resume implements shard.Owner.
func (m *member) Resume() {}

// Load implements shard.Owner.
func (m *member) Load() (runs int, memoryFraction float64, draining bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runs, 0.1, false
}

// installation is a run store with waiting runs and the copies that share them.
type installation struct {
	o       options
	rt      core.Runtime
	db      *statemem.Database
	members []*member

	mu    sync.Mutex
	dead  core.CopyID
	died  time.Duration
	found []time.Duration // from the death of a copy to the moment at which another one has listed the runs of its shard
}

func (o options) installation(copies, runs int) (*installation, error) {
	in := &installation{o: o, rt: core.NewRuntime()}
	in.db = statemem.New(in.rt, uint16(o.shards))
	ids := core.NewIDs(in.rt)
	for n := range runs {
		order, first := ids.New()
		run, second := ids.New()
		if err := errors.Join(first, second); err != nil {
			return nil, err
		}
		org := kit.Org(n % 20)
		row := runstate.OrderRow{Org: org, ID: order, Kind: core.OrderKindJob, RunKind: core.RunKindProduction, AttemptsAllowed: 1, State: core.OrderQueued}
		if err := in.db.AddOrder(row); err != nil {
			return nil, err
		}
		if err := in.db.PlaceRun(runstate.RunRow{Org: org, ID: run, Order: order, Loop: core.LoopEngine}); err != nil {
			return nil, err
		}
	}
	for n := range copies {
		s := &site{Statements: kit.NewStatements(in.rt), latency: o.latency}
		m := &member{id: core.CopyID{byte(n + 1)}, site: s, store: in.db.Connect(s), listed: in.listed, held: map[core.RunShard]int{}}
		m.keeper = shard.New(s, m.store, m.id, shard.Config{PlanRuns: o.plan, Address: fmt.Sprint("copy-", n), Zone: "zone-1"}, m)
		in.members = append(in.members, m)
	}
	return in, nil
}

func (in *installation) listed(g runstate.ShardGrant) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.died > 0 && g.Previous == in.dead {
		in.found = append(in.found, in.rt.Steady()-in.died)
	}
}

// wait waits until the copies hold every shard together and none has more than spread shards more than another one. It returns
// how long that took and how many shards nobody held at the end of the limit.
func (in *installation) wait(limit time.Duration, spread int) (took time.Duration, left int) {
	for began := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		counts := []int{}
		left = in.o.shards
		for _, m := range in.members {
			if m.id != in.dead {
				n := m.keeper.Snapshot().Held
				counts, left = append(counts, n), left-n
			}
		}
		took = time.Since(began)
		if left == 0 && slices.Max(counts)-slices.Min(counts) <= spread || took > limit {
			return took, max(left, 0)
		}
	}
}

// looks returns the statements with which the copies that live look for shards, and those that renew their leases.
func (in *installation) looks() (looks, statements, renewals int64) {
	for _, m := range in.members {
		if m.id != in.dead {
			looks += m.site.Count("Leases")
			statements += m.site.Count("Leases", "ClaimShards", "ShardsOf")
			renewals += m.site.Count("RenewLease")
		}
	}
	return looks, statements, renewals
}

func (in *installation) stop() {
	var all sync.WaitGroup
	for _, m := range in.members {
		if m.id != in.dead {
			all.Go(func() { _ = m.keeper.Drain(context.Background()) }) // nobody is left to take the shards
		}
	}
	all.Wait()
}

// takeover measures the numbers of package shard that are guesses: the shards that a copy moves at once, those of its first
// claim, and the pause between two looks.
func (o options) takeover() (any, error) {
	first, err := o.installation(1, o.plan*9/10)
	if err != nil {
		return nil, err
	}
	first.members[0].keeper.Start()
	took, left := first.wait(2*time.Minute, 0)
	looks, _, _ := first.looks()
	out := map[string]any{"first_copy": map[string]any{
		"runs": o.plan * 9 / 10, "all_shards_ms": kit.Millis(took), "looks": looks, "shards_left": left,
	}}
	first.stop()
	deaths := []any{}
	for _, percent := range []int{90, 100} {
		death, err := o.death(percent)
		if err != nil {
			return nil, err
		}
		deaths = append(deaths, death)
		kit.Logf("shards: a death with copies that are full to %d percent", percent)
	}
	out["dead_copy"] = deaths
	return out, nil
}

// death lets one copy die, when the others have room for its runs and are then full to so many percent of the plan.
func (o options) death(percent int) (any, error) {
	if o.copies < 2 {
		return nil, errors.New("a copy that dies needs another one")
	}
	runs := o.plan * (o.copies - 1) * percent / 100
	in, err := o.installation(o.copies, runs)
	if err != nil {
		return nil, err
	}
	for _, m := range in.members {
		m.keeper.Start()
	}
	even, left := in.wait(2*time.Minute, 2)
	if left > 0 {
		return nil, fmt.Errorf("%d shards found no copy", left)
	}
	const watched = 10 * time.Second
	looks, statements, renewals := in.looks()
	time.Sleep(watched)
	looksAfter, statementsAfter, renewalsAfter := in.looks()
	perSecond := func(before, after int64) float64 { return float64(after-before) / watched.Seconds() }
	calm := perSecond(statements, statementsAfter)
	turns := float64(o.copies) * o.turnRate * o.turnWrites

	victim := in.members[0]
	victim.mu.Lock()
	lost := victim.runs
	victim.mu.Unlock()
	for _, m := range in.members {
		m.mu.Lock()
		m.most = m.runs
		m.mu.Unlock()
	}
	_, before, _ := in.looks()
	victim.site.dead.Store(true)
	in.mu.Lock()
	in.dead, in.died = victim.id, in.rt.Steady()
	in.mu.Unlock()
	own := victim.site.Count("Leases", "ClaimShards", "ShardsOf")
	took, left := in.wait(2*time.Minute, o.shards)
	time.Sleep(time.Second) // the last lists
	_, after, _ := in.looks()
	busy := float64(after-(before-own)) / (took + time.Second).Seconds()

	most := 0
	for _, m := range in.members[1:] {
		m.mu.Lock()
		most = max(most, m.most)
		m.mu.Unlock()
	}
	in.stop()
	in.mu.Lock()
	defer in.mu.Unlock()
	return map[string]any{
		"runs": runs, "even_after_ms": kit.Millis(even), "runs_of_the_dead_copy": lost, "death_to_adoption": kit.Times(in.found),
		"shards_left": left, "most_runs_of_a_copy": most, "most_runs_to_plan": kit.Share(most, o.plan),
		"calm": map[string]any{
			"looks_per_s": kit.Round(perSecond(looks, looksAfter), 2), "look_statements_per_s": kit.Round(calm, 2),
			"renewals_per_s": kit.Round(perSecond(renewals, renewalsAfter), 2), "look_share_of_statements": kit.Round(calm/(calm+turns), 5),
		},
		"takeover": map[string]any{
			"look_statements_per_s": kit.Round(busy, 2), "look_share_of_statements": kit.Round(busy/(busy+turns), 5),
		},
	}, nil
}

// handing notes when the actors of a shard have ended.
type handing struct {
	shard.Owner
	lost func(s core.RunShard)
}

// Lose implements shard.Owner.
func (h handing) Lose(s core.RunShard) bool {
	gone := h.Owner.Lose(s)
	if gone {
		h.lost(s)
	}
	return gone
}

// handover gives all shards of a working copy away. A shard goes when every run of it has ended its turn, so a run with a
// short turn waits for the longest one. The lengths of the turns are an assumption, and the numbers follow from it: nine of
// ten take one tenth of the longest turn or less, the others up to the longest.
func (o options) handover() (any, error) {
	text := kit.NewText(1 << 20)
	list := make([]kit.Call, 180)
	for i := range list {
		list[i] = kit.CallOf(kit.ToolRead, i)
	}
	streams, err := kit.Streams(o.family, text, 300, list)
	if err != nil {
		return nil, err
	}
	var (
		mu    sync.Mutex
		ended = map[core.RunID]time.Time{} // the last turn of each run
		waits []time.Duration
	)
	c, err := kit.NewCopy(kit.Setup{
		Family: o.family, Tools: kit.Tools(text), Shards: uint16(o.handoverShards),
		Answer: func(run *kit.Run, _ port.StepRequest) kit.Answer {
			draw := (run.Number*7919 + run.Steps*104729) % 1000
			takes := o.longest / 10 * time.Duration(100+draw) / 1000
			if draw >= 900 {
				takes = o.longest/10 + o.longest*9/10*time.Duration(draw-900)/100
			}
			return kit.Answer{Data: streams[min(run.Steps, len(list))], Pieces: 10, Takes: takes, Usage: port.Usage{Input: 1000, Output: 100}}
		},
		Result: func(run *kit.Run, _ port.ToolPlan) port.ToolResult {
			return port.ToolResult{Body: text.Cut(run.Steps, 2048)}
		},
		OnTurn: func(run *kit.Run, _ time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			ended[run.Ref.Run] = time.Now()
		},
		Owner: func(owner shard.Owner) shard.Owner {
			return handing{owner, func(s core.RunShard) {
				mu.Lock()
				defer mu.Unlock()
				for run, at := range ended {
					if core.ShardOf(run, uint16(o.handoverShards)) == s {
						waits = append(waits, time.Since(at))
					}
				}
			}}
		},
	})
	if err != nil {
		return nil, err
	}
	runs := o.handoverShards * o.shardRuns
	for n := range runs {
		if err := c.Place(n%20, nil); err != nil {
			return nil, err
		}
	}
	time.Sleep(o.longest) // now the runs are somewhere in a turn
	if list := c.Problems(); len(list) > 0 {
		return nil, errors.New(strings.Join(list, "; "))
	}
	began := time.Now()
	if err := c.Close(); err != nil {
		return nil, err
	}
	took := time.Since(began)
	mu.Lock()
	defer mu.Unlock()
	long := 0
	for _, wait := range waits {
		if wait > time.Second {
			long++
		}
	}
	return map[string]any{
		"runs": runs, "all_shards_ms": kit.Millis(took), "end_of_turn_to_release": kit.Times(waits), "share_over_1_s": kit.Share(long, len(waits)),
	}, nil
}
