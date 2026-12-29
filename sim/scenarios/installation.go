package scenarios

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/external"
	"github.com/veyraco/fingers/engine/lifecycle"
	"github.com/veyraco/fingers/engine/recovery"
	"github.com/veyraco/fingers/engine/sandbox"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	journalmem "github.com/veyraco/fingers/journal/mem"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	statemem "github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/shard"
	"github.com/veyraco/fingers/sim/checkers"
	"github.com/veyraco/fingers/sim/kernel"
)

const allDone = "Everything agrees now."

// setup is what a scenario wants to be different from the usual installation.
type setup struct {
	shards  uint16 // 0: four
	planted bool   // the run store has no fence: see unfenced
	faults  faults // other planted faults, for the tests
	crosses bool   // a write that was sent arrives, also when the copy has given it up meanwhile: see onItsWay
	storm   bool   // every write that closes, parks or settles something arrives three times
	runs    int    // the runs a copy is planned for (0: the default of package shard)
	tools   []fake.Tool

	external bool   // there is a worker for external loops: see newWorker
	compacts bool   // copies cut the context of a run, and the model has a small window: see compaction
	plan     string // the plan of every job, for a compaction
}

// faults are what a test breaks on purpose, to see that a scenario finds it. The zero value breaks nothing.
type faults struct {
	state  func(runstate.Store) runstate.Store                   // stands in front of the run store of each copy
	broker func(port.SandboxBroker) port.SandboxBroker           // stands in front of the broker of each copy
	tools  func(port.ToolGateway, core.Runtime) port.ToolGateway // stands in front of the tool gateway of each copy
	model  func(port.ModelStepper) port.ModelStepper             // stands in front of the model of each copy
	owner  func(shard.Owner) shard.Owner                         // stands between the keeper and the engine of each copy
	deaf   bool                                                  // no copy looks for signals
	noPlan bool                                                  // a compaction is told that the job has no plan

	signalOnly bool // a request to close is only a signal to the run that lives, and nothing is written into the order
}

// installation is one installation in the simulator: the stores, the fake host, and engine copies with the real engine, life
// cycle, recovery, shard keeper and sandbox sessions. Nothing here ends a test. A scenario reports through the World, because
// many Worlds run side by side.
type installation struct {
	setup
	w      *kernel.World
	db     *statemem.Database
	kept   *journalmem.Store
	host   *fake.Host
	ids    *core.IDSource
	org    core.OrgID
	claims *checkers.Claims
	files  *checkers.Files
	copies []*engineCopy
	jobs   []*job
	of     map[core.RunID]*job
	yes    map[core.RunID][]core.Digest // what people approved since the run parked
	asked  []question
	left   []*handOver
	began  []call // the tool calls, reading ones and commands of the sandbox too, as they reached their other side
	calls  int
	looks  map[string]int // how often a copy asked the run store about shards, by its name
	loops  *fake.External // the worker of the external loops that runs now

	summaries int // how often the model was asked for the summary of a compaction
}

// engineCopy is one process.
type engineCopy struct {
	name  string
	id    core.CopyID
	rt    core.Runtime
	e     *engine.Engine
	k     *shard.Keeper
	rec   *recovery.Recovery
	boxes *sandbox.Sessions
}

// handOver is one call of Lose: a copy gives a shard away, or has lost it.
type handOver struct {
	shard    core.RunShard
	from, to time.Duration // to is 0 while it goes on
	taken    bool          // Keep said that the copy has it back
	kept     bool          // Lose said so
}

// question is one step that the model was asked for.
type question struct {
	run  core.RunID
	turn int // how many answers the conversation had
	at   time.Duration
	text string
	over bool          // the answer was read to its end, or the step failed or was cancelled
	end  time.Duration // when it was over
}

// call is one tool call that began.
type call struct {
	run    core.RunID
	tool   string
	target string
	at     time.Duration
}

func must[T any](v T, err error) T {
	check(err)
	return v
}

// check ends the World as a panic of its task: the kernel then reports the seed.
func check(err error) {
	if err != nil {
		panic(err)
	}
}

func install(w *kernel.World, s setup) *installation {
	if s.shards == 0 {
		s.shards = 4
	}
	s.planted = s.planted || brokenFence
	clock, store := w.Runtime("host"), w.Runtime("store")
	in := &installation{
		setup: s, w: w, db: statemem.New(store, s.shards), kept: journalmem.New(store), ids: core.NewIDs(clock), org: core.OrgID{1},
		claims: checkers.NewClaims(), files: checkers.NewFiles(), of: map[core.RunID]*job{}, yes: map[core.RunID][]core.Digest{},
		looks: map[string]int{},
	}
	in.claims.Intervals = in.db.Intervals
	in.host = must(fake.NewHost(clock, mind{in}, s.tools...))
	check(in.host.Proofs.Set("done", port.ProofResult{
		State: port.ProofProved, Evidence: port.Evidence{Kind: core.ProofOutsideEvent, ID: "the records agree"},
	}))
	return in
}

// lease lets the engine and its hooks ask a keeper that can only be made after them.
type lease struct{ *shard.Keeper }

// store is the way of a copy to the run store: the faults of the scenario, and the record of its claims.
func (in *installation) store(rt core.Runtime) runstate.Store {
	var state runstate.Store = in.db.Connect(rt)
	if in.planted {
		state = unfenced{state, in.db}
	}
	if in.faults.state != nil { // behind the network and the storm: a fault of the store itself
		state = in.faults.state(state)
	}
	if in.crosses {
		state = onItsWay{state}
	}
	if in.storm {
		state = repeated{state}
	}
	return in.claims.Watch(state, in.quiet())
}

// add starts an engine copy.
func (in *installation) add(name string, id byte) *engineCopy {
	rt := in.w.Runtime(name)
	c := &engineCopy{name: name, id: core.CopyID{id}, rt: rt}
	ports, held := in.host.Connect(rt), &lease{}
	if in.compacts {
		ports.Definitions = small{ports.Definitions}
	}
	ports.Tools = gateway{ports.Tools, in}
	if in.faults.tools != nil {
		ports.Tools = in.faults.tools(ports.Tools, rt)
	}
	if in.faults.model != nil {
		ports.Model = in.faults.model(ports.Model)
	}
	state := runstate.Store(looking{in.store(rt), in.looks, name})
	sealer := journal.NewSealer(rt, ports.KeyRing)
	broker := in.files.Watch(commands{ports.Sandbox, in})
	if in.faults.broker != nil {
		broker = in.faults.broker(broker)
	}
	c.boxes = sandbox.New(sandbox.Deps{RT: rt, Broker: broker, State: state, Lease: held})
	life := lifecycle.New(lifecycle.Deps{
		RT: rt, Lease: held, State: state, Journal: in.kept, Sealer: sealer, Objects: ports.Objects, Proof: ports.Proof,
		Sandbox: c.boxes, Approvals: people{in},
	})
	c.rec = recovery.New(recovery.Deps{
		RT: rt, Copy: c.id, Lease: held, Journal: in.kept, Signals: in.kept, Sealer: sealer, State: state, Tools: ports.Tools, Lifecycle: life,
	})
	families := map[string]dialect.Family{dialect.OpenAIChat: openaichat.Family{}}
	hooks := engine.Hooks{Lifecycle: life, Recovery: c.rec, Sandbox: c.boxes}
	if in.external {
		hooks.External = external.New(rt, worker{in, rt}, external.Config{})
	}
	if in.compacts {
		hooks.Context = in.context(rt, ports, families)
	}
	c.e = engine.New(engine.Deps{
		RT: rt, Copy: c.id, Config: engine.Config{}, Lease: held, Journal: in.kept, Signals: in.kept,
		Sealer: sealer, State: state, Prompt: prompt.New(ports.Definitions, ports.Tools, families, 1<<20), Families: families,
		Model: ports.Model, Tools: ports.Tools, Defs: ports.Definitions, Memory: ports.Memory, Objects: ports.Objects,
		Tokens: ports.Tokens, Access: ports.Access, Live: ports.Live, Steps: ports.Records, Updates: ports.Updates, Orders: orders{},
		Hooks: hooks,
	})
	var owner shard.Owner = c.e
	if in.faults.owner != nil {
		owner = in.faults.owner(owner)
	}
	c.k = shard.New(rt, state, c.id, shard.Config{Address: name, Zone: "zone-1", PlanRuns: in.runs}, leaving{owner, in})
	held.Keeper = c.k
	in.copies = append(in.copies, c)
	c.k.Start()
	rt.Go("sweep", func() {
		for !in.faults.deaf {
			rt.Sleep(time.Second)
			_ = c.e.Sweep(context.Background()) // the next one does what this one could not
		}
	})
	return c
}

// leaving writes down when a copy gives a shard away, and when it takes it back.
type leaving struct {
	shard.Owner
	in *installation
}

func (l leaving) Lose(s core.RunShard) bool {
	h := &handOver{shard: s, from: l.in.w.Now()}
	l.in.left = append(l.in.left, h)
	gone := l.Owner.Lose(s)
	h.to, h.kept = l.in.w.Now(), !gone
	return gone
}

func (l leaving) Keep(s core.RunShard) bool {
	if !l.Owner.Keep(s) {
		return false
	}
	for _, h := range l.in.left {
		if h.shard == s && h.to == 0 {
			h.taken = true
		}
	}
	return true
}

// givenAway reports whether a copy was giving a shard away at a time.
func (in *installation) givenAway(s core.RunShard, at time.Duration) bool {
	return slices.ContainsFunc(in.left, func(h *handOver) bool {
		return h.shard == s && h.from <= at && (h.to == 0 || at <= h.to)
	})
}

// gateway writes down when each call reaches the tool gateway (GT6).
type gateway struct {
	port.ToolGateway
	in *installation
}

func (g gateway) Execute(ctx context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	g.in.began = append(g.in.began, call{rc.Run, p.Tool, p.Target, g.in.w.Now()})
	return g.ToolGateway.Execute(ctx, rc, p, key)
}

// commands writes down when each command reaches the sandbox (GT6).
type commands struct {
	port.SandboxBroker
	in *installation
}

func (c commands) Exec(ctx context.Context, sb port.SandboxRef, key core.ToolKey, p port.ToolPlan) (port.ToolResult, error) {
	c.in.began = append(c.in.began, call{sb.Run, p.Tool, p.Target, c.in.w.Now()})
	return c.SandboxBroker.Exec(ctx, sb, key, p)
}

// repeated is a run store whose client sends each closing write three times, as one does that got no answer (GT19). Only the
// answer to the last one is heard.
type repeated struct{ runstate.Store }

func (r repeated) SettleChange(ctx context.Context, f core.Fence, org core.OrgID, key core.ToolKey, st core.ChangeState, ref string) error {
	for range 2 {
		_ = r.Store.SettleChange(ctx, f, org, key, st, ref)
	}
	return r.Store.SettleChange(ctx, f, org, key, st, ref)
}

func (r repeated) Park(ctx context.Context, f core.Fence, in runstate.ParkInput) error {
	for range 2 {
		_ = r.Store.Park(ctx, f, in)
	}
	return r.Store.Park(ctx, f, in)
}

func (r repeated) EndRun(ctx context.Context, f core.Fence, in runstate.EndInput) (runstate.EndResult, error) {
	for range 2 {
		_, _ = r.Store.EndRun(ctx, f, in)
	}
	return r.Store.EndRun(ctx, f, in)
}

// onItsWay is a run store on the other side of a network: what was sent arrives, however long the copy stood still meanwhile, and
// a copy that gave up hears no answer. The store in memory looks at the context before it writes, so without this a copy that
// wakes up late would almost never get as far as the fence (FG29).
type onItsWay struct{ runstate.Store }

func (o onItsWay) PlanChanges(ctx context.Context, f core.Fence, org core.OrgID, plans []runstate.ChangePlan, flags runstate.Flags) ([]runstate.PlanOutcome, error) {
	out, err := o.Store.PlanChanges(context.WithoutCancel(ctx), f, org, plans, flags)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}

func (o onItsWay) SettleChange(ctx context.Context, f core.Fence, org core.OrgID, key core.ToolKey, st core.ChangeState, ref string) error {
	err := o.Store.SettleChange(context.WithoutCancel(ctx), f, org, key, st, ref)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// looking counts the statements with which a copy looks at the shards (GR688).
type looking struct {
	runstate.Store
	n    map[string]int
	name string
}

func (l looking) ShardsOf(ctx context.Context, by core.CopyID) ([]runstate.ShardGrant, uint16, error) {
	l.n[l.name]++
	return l.Store.ShardsOf(ctx, by)
}

func (l looking) Leases(ctx context.Context) ([]runstate.Lease, error) {
	l.n[l.name]++
	return l.Store.Leases(ctx)
}

func (l looking) ClaimShards(ctx context.Context, by core.CopyID, most int) ([]runstate.ShardGrant, error) {
	l.n[l.name]++
	return l.Store.ClaimShards(ctx, by, most)
}

// quiet is a way to the run store that has no part in the schedule.
func (in *installation) quiet() *statemem.Store { return in.db.Connect(core.NewRuntime()) }

// when runs fn in a task of the outside world, some time after ready reported true.
func (in *installation) when(ready func() bool, later time.Duration, fn func()) {
	rt := in.w.Runtime("platform")
	rt.Go("when", func() {
		for !ready() {
			rt.Sleep(100 * time.Millisecond)
		}
		rt.Sleep(later)
		fn()
	})
}

func (in *installation) at(t time.Duration, fn func()) { in.when(func() bool { return true }, t, fn) }

func (in *installation) dead(name string) func() bool {
	return func() bool { return in.w.Killed(name) }
}

// ends looks at the World once, when its time is over: nothing may have panicked, every rule of package checkers holds, and
// then what the scenario itself asks for.
func (in *installation) ends(until time.Duration, after func() error) {
	looked := false
	in.w.Check("the end", func() error {
		if looked || in.w.Now() < until {
			return nil
		}
		looked = true
		for _, c := range in.copies {
			if s := c.e.Stats(); s.Panics > 0 {
				return errors.New(s.LastPanic)
			}
			if s := c.rec.Stats(); s.Panics > 0 {
				return errors.New(s.LastPanic)
			}
			if s := c.boxes.Stats(); s.Panics > 0 {
				return errors.New(s.LastPanic)
			}
		}
		if err := in.rules().Check(in.orders()...); err != nil {
			return err
		}
		return after()
	})
}

func (in *installation) rules() checkers.Installation {
	rt := core.NewRuntime()
	return checkers.Installation{
		DB: in.db, Journal: in.kept, Sealer: journal.NewSealer(rt, in.host.KeyRing.Connect(rt)), Owner: in.host.Owner,
		Claims: in.claims, Files: in.files, InSandbox: func(tool string) bool {
			return slices.ContainsFunc(in.tools, func(t fake.Tool) bool { return t.Sandbox && t.Def.Name == tool })
		},
	}
}

func (in *installation) orders() (out []checkers.Order) {
	for _, j := range in.jobs {
		out = append(out, checkers.Order{Org: in.org, ID: j.rc.Order, Runs: j.runs, Asked: j.asked})
	}
	return out
}

type orders struct{}

func (orders) Message(context.Context, port.RunContext) ([]dialect.ContentPart, error) {
	return []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte("Tidy the records of the spring season.")}}, nil
}

type people struct{ in *installation }

func (p people) Approved(_ context.Context, rc port.RunContext) ([]core.Digest, error) {
	return p.in.yes[rc.Run], nil
}

// mind is a model that answers by what it reads: the number of answers in the conversation decides which one is next. So a step
// that another copy asks again gets the same answer.
type mind struct{ in *installation }

func (m mind) Connect(rt core.Runtime) port.ModelStepper { return thinking{m.in, rt} }

type thinking struct {
	in *installation
	rt core.Runtime
}

func (s thinking) Step(ctx context.Context, req port.StepRequest) (port.StepStream, error) {
	j, q := s.in.of[req.Run], question{run: req.Run, at: s.in.w.Now()}
	var all bytes.Buffer
	for _, section := range req.Content.Sections {
		if section.Name == dialect.SectionMessages {
			q.text = string(bytes.Join(section.Data, nil))
		}
		all.Write(bytes.Join(section.Data, nil))
	}
	q.turn = strings.Count(q.text, `{"role":"assistant"`)
	if s.in.compacts {
		if bytes.Contains(all.Bytes(), []byte(asksForSummary)) {
			s.in.summaries++
			return s.say(ctx, req, slow(fake.Answer{Parts: []fake.Part{fake.Text(poor)}, Usage: port.Usage{Input: 100, Output: 10}}, time.Second))
		}
		q.turn = numbered(q.text)
	}
	s.in.asked = append(s.in.asked, q)
	answers := j.says
	if req.Run != j.runs[0] && j.again != nil {
		answers = j.again
	}
	a := answers[min(q.turn, len(answers)-1)]
	if s.in.compacts {
		a.Usage.Input = uint64(all.Len() / 4)
	}
	h := &heard{in: s.in, n: len(s.in.asked) - 1}
	var err error
	if h.StepStream, err = s.say(ctx, req, a); err != nil {
		h.over()
		return nil, err
	}
	return h, nil
}

// heard is the stream of one step. It writes down when the step was over: read to its end, failed, or cancelled (GT6).
type heard struct {
	port.StepStream
	in *installation
	n  int // of the question
}

func (h *heard) over() {
	if q := &h.in.asked[h.n]; !q.over {
		q.over, q.end = true, h.in.w.Now()
	}
}

func (h *heard) Read(p []byte) (int, error) {
	n, err := h.StepStream.Read(p)
	if err != nil {
		h.over()
	}
	return n, err
}

func (h *heard) Close() error {
	h.over()
	return h.StepStream.Close()
}

// say answers a step.
func (s thinking) say(ctx context.Context, req port.StepRequest, a fake.Answer) (port.StepStream, error) {
	one, err := fake.NewScripted(nil, a)
	if err != nil {
		return nil, err
	}
	return one.Connect(s.rt).Step(ctx, req)
}

// job is one order with its runs.
type job struct {
	in    *installation
	m     port.ManifestRef
	rc    port.RunContext
	runs  []core.RunID        // the attempts
	says  []fake.Answer       // the answers of the model, by turn; the last one is given again and again
	again []fake.Answer       // the same for the later attempts
	turns []fake.ExternalTurn // what the external loop of an attempt does; such a job has no answers

	waited bool      // the next attempt was due while an order below was open
	asked  time.Time // when a request to close was written into the order, in the time of the store
}

// place takes an order in and gives it a place at once (GR666). Its result is checked by the rule "done", which finds a proof.
func (in *installation) place(p core.Priority, answers ...fake.Answer) *job {
	return in.order(p, "done", answers...)
}

func (in *installation) order(p core.Priority, rule string, answers ...fake.Answer) *job {
	return in.submit(p, rule, core.LoopEngine, nil, append(answers, in.answer(allDone))...)
}

// sub places a sub-job as the newest attempt of the job does, and gives it a place at once (FG49).
func (j *job) sub(answers ...fake.Answer) *job {
	return j.in.take(j, core.PriorityOrdered, "done", core.LoopEngine, nil, append(answers, j.in.answer(allDone))...)
}

// submit takes an order in whose attempts run in this loop, and places the first one.
func (in *installation) submit(p core.Priority, rule string, loop core.LoopKind, turns []fake.ExternalTurn, says ...fake.Answer) *job {
	return in.take(nil, p, rule, loop, turns, says...)
}

// take is submit for an order that a run of the job above placed, unless above is nil.
func (in *installation) take(
	above *job, p core.Priority, rule string, loop core.LoopKind, turns []fake.ExternalTurn, says ...fake.Answer,
) *job {
	m := must(in.host.Definitions.Manifest(in.org, fake.AgentGardener, fake.JobTidy, fake.ModelOpenAI()))
	j := &job{in: in, m: m, rc: must(in.host.Run(in.ids, in.org, m)), says: says, turns: turns}
	j.rc.Loop = loop
	row := runstate.OrderRow{
		Org: in.org, ID: j.rc.Order, Kind: j.rc.OrderKind, RunKind: j.rc.Kind, Priority: p, AgentInstallation: j.rc.Installation,
		TaskID: j.rc.Task, StartedBy: j.rc.StartedBy, PrincipalRef: j.rc.Principal, ProofKind: core.ProofOutsideEvent,
		CapActiveSeconds: 7200, LongestRunSeconds: 7200, AttemptsAllowed: 2, State: core.OrderQueued, DoneCheck: rule,
	}
	if above != nil {
		row.ParentOrder, row.ParentRun, row.Depth = above.rc.Order, above.run(), above.order().Depth+1
	}
	check(in.db.AddOrder(row))
	in.jobs = append(in.jobs, j)
	check(j.attempt(j.rc.Run))
	return j
}

// attempt gives the order a place for its next attempt. After an error there is no attempt.
func (j *job) attempt(id core.RunID) error {
	if err := j.in.db.PlaceRun(runstate.RunRow{
		Org: j.rc.Org, ID: id, Order: j.rc.Order, Loop: j.rc.Loop, Manifest: must(json.Marshal(j.m.Doc)), ManifestHash: j.m.Hash,
		JobHandle: j.rc.Handle,
	}); err != nil {
		return err
	}
	j.runs, j.in.of[id] = append(j.runs, id), j // no other task ran since
	if j.turns != nil {
		j.in.loops.Script(id, j.turns...)
	}
	return nil
}

// repeats places the next attempt whenever the order is queued again, as the platform does. While an order below it is open it
// waits and asks again (FG58).
func (j *job) repeats() {
	rt := j.in.w.Runtime("platform")
	rt.Go("places", func() {
		for {
			rt.Sleep(time.Second)
			if j.order().State != core.OrderQueued {
				continue
			}
			err := j.attempt(core.RunID(must(j.in.ids.New())))
			if errors.Is(err, runstate.ErrOpenBelow) {
				j.waited = true
				rt.Sleep(runstate.OpenBelowRetry)
				continue
			}
			check(err)
		}
	})
}

// takesAlong is the step of the platform after the end of a run, as its sweep does it: the open sub-jobs of a run that has ended are
// cancelled, and their runs are stopped (FG49, FG58). A stop is stored under the id of the ended run, so a repeat stores nothing new.
func (in *installation) takesAlong(every time.Duration) {
	rt := in.w.Runtime("platform")
	rt.Go("takes along", func() {
		for {
			rt.Sleep(every)
			for _, ended := range in.db.LeftBehind(in.org) {
				for _, run := range must(in.db.TakeAlong(in.org, ended)) {
					check(in.kept.Put(context.Background(), journal.Ref{Org: in.org, Run: run}, journal.Signal{ID: ended, Kind: journal.SignalStop}))
					if _, err := in.db.NoteSignal(in.org, run); !errors.Is(err, runstate.ErrState) { // it can have ended meanwhile
						check(err)
					}
				}
			}
		}
	})
}

// run is the newest attempt.
func (j *job) run() core.RunID { return j.runs[len(j.runs)-1] }

func (j *job) ref() journal.Ref { return journal.Ref{Org: j.rc.Org, Run: j.run()} }

func (j *job) row() runstate.RunRow {
	row, ok := j.in.db.Run(j.rc.Org, j.run())
	if !ok {
		panic("the run is gone")
	}
	return row
}

func (j *job) order() runstate.OrderRow {
	return must(j.in.quiet().Order(context.Background(), j.rc.Org, j.rc.Order))
}

func (j *job) changes() []runstate.ChangeRow {
	return must(j.in.quiet().ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order))
}

// stop stores a stop for the run and counts it, as the platform does. A sweep finds it.
func (j *job) stop() {
	check(j.in.kept.Put(context.Background(), j.ref(), journal.Signal{ID: [16]byte{1}, Kind: journal.SignalStop}))
	must(j.in.db.NoteSignal(j.rc.Org, j.run()))
}

// lose takes the journal of the newest attempt out of the store, and its signals, as a store loses them whose disk is gone.
func (j *job) lose() { check(j.in.kept.Drop(context.Background(), j.ref())) }

// ended returns an error when the newest attempt and the order did not end this way.
func (j *job) ended(o core.Outcome, s core.OrderState) error {
	if row, order := j.row(), j.order(); row.State != core.RunEnded || row.Outcome != o || order.State != s {
		return fmt.Errorf("attempt %d is %s %s with the outcome %s, its order is %s; want the outcome %s and %s",
			row.Attempt, row.State, row.ParkReason, row.Outcome, order.State, o, s)
	}
	return nil
}

// asks reports whether the run waits for a person because nobody knows what became of a change of this tool (FG33).
func (j *job) asks(tool string) bool {
	row := j.row()
	return row.State == core.RunParked && row.ParkReason == core.ParkChangeUnknown &&
		slices.ContainsFunc(j.changes(), func(c runstate.ChangeRow) bool { return c.State == core.ChangeUnknown && c.Tool == tool })
}

// tool returns a tool whose argument id says what a call changes, and text is what it writes.
func tool(name string, effect core.EffectKind, scope core.Scope, takes time.Duration) fake.Tool {
	return fake.Tool{
		Def: port.ToolDef{
			Name: name, Description: "The tool " + name,
			Schema: []byte(`{"type":"object","properties":{"id":{"type":"string"},"text":{"type":"string"}},"required":["id"]}`),
		},
		Effect: effect, Scope: scope, Core: true, Target: "id", Takes: takes,
	}
}

// workshop is every kind of tool: one that reads, two whose changes may be repeated, one whose change may not, and the three of
// the sandbox.
func workshop() []fake.Tool {
	out := []fake.Tool{
		tool("look", core.EffectReads, core.ScopeInside, 200*time.Millisecond),
		tool("set", core.EffectRepeatableWithKey, core.ScopeInside, 400*time.Millisecond),
		tool("put", core.EffectRepeatable, core.ScopeInside, 300*time.Millisecond),
		tool("pay", core.EffectNotRepeatable, core.ScopeOutside, 1500*time.Millisecond),
	}
	for _, t := range fake.SampleTools() {
		if t.Sandbox {
			t.Core = true
			out = append(out, t)
		}
	}
	return out
}

// answer returns an answer of the model. A part "tool>id:text" is a call; any other part is text. For the tools of the sandbox
// id is the path, or the command.
func (in *installation) answer(parts ...string) fake.Answer {
	a := fake.Answer{Usage: port.Usage{Input: 100, Output: 10}}
	for _, p := range parts {
		name, about, isCall := strings.Cut(p, ">")
		if !isCall {
			a.Parts = append(a.Parts, fake.Text(p))
			continue
		}
		in.calls++
		id, text, _ := strings.Cut(about, ":")
		arguments := fmt.Sprintf(`{"id":%q,"text":%q}`, id, text)
		switch name {
		case "write":
			arguments = fmt.Sprintf(`{"path":%q,"content":%q}`, id, text)
		case "read":
			arguments = fmt.Sprintf(`{"path":%q}`, id)
		case "bash":
			arguments = fmt.Sprintf(`{"command":%q}`, id)
		}
		a.Parts = append(a.Parts, fake.Call(fmt.Sprintf("call_%d", in.calls), name, arguments))
	}
	return a
}

// slow is the answer after a wait.
func slow(a fake.Answer, wait time.Duration) fake.Answer {
	a.Wait = wait
	return a
}
