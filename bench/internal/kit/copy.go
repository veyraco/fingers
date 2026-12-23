package kit

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/lifecycle"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	journalmem "github.com/veyraco/fingers/journal/mem"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	statemem "github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/shard"
)

const (
	defaultShards = 64
	claimFor      = time.Minute     // how long a copy may take to claim every shard
	dropAfter     = 5 * time.Second // how long the journal of an ended run stays, so that its record can be packed
	runCap        = 20_000          // no program is stopped by the cap on the runs of a copy
)

// Setup is what a program wants from its engine copy. Answer, Result and Tools are needed.
type Setup struct {
	Family string      // the request family of the model
	Tools  []fake.Tool // reading and changing calls that a run may make; none of them works in a sandbox
	// Answer says what the model does with a request, and Result what a call gives. The run's own task calls Answer, and
	// the task of the call calls Result.
	Answer func(*Run, port.StepRequest) Answer
	Result func(*Run, port.ToolPlan) port.ToolResult

	Shards  uint16                                       // 0: 64
	Turns   int                                          // the limit of a run; 0: that of the engine
	Record  func(*port.ModelRecord)                      // changes the record of the model
	Context func(port.Definitions) engine.ContextControl // nil: a conversation is never made shorter
	Journal func(journal.Store) journal.Store            // stands in front of the journals in memory
	Owner   func(shard.Owner) shard.Owner                // stands between the keeper of the shards and the engine
	Keep    bool                                         // journals and objects of ended runs stay

	OnStart func(r *Run, took time.Duration) // the first request of a run was sent, so long after it got its place
	OnTurn  func(r *Run, own time.Duration)  // a turn ended; own is what it took beside the model and the tools
	OnEnd   func(r *Run)
}

// Run is what a program knows about one run. After Place only the tasks of the run use it, one after the other.
type Run struct {
	Ref    journal.Ref
	Org    int
	Steps  int // answers that the model has given
	Number int // of the run, from 0
	Data   any // for the program

	placed time.Duration
	from   time.Duration // the end of the turn before
	away   time.Duration // what the model and the tools were asked to take since then
}

// Copy is one engine copy that holds every shard, with its stores in memory and light ports. What people read about a run
// (steps, times, updates) goes nowhere, because a list of it would grow with the length of the measurement.
type Copy struct {
	Engine  *engine.Engine
	Life    *lifecycle.Lifecycle
	Journal *journalmem.Store
	Sealer  journal.Sealer
	Prompt  *prompt.Builder
	Defs    port.Definitions
	State   *Statements // what the engine asked the run store

	in      Setup
	rt      core.Runtime
	ids     *core.IDSource
	db      *statemem.Database
	host    *fake.Host
	tools   *gateway
	keeper  *shard.Keeper
	runs    sync.Map // core.RunID -> *Run
	placed  atomic.Int64
	missed  atomic.Int64 // runs that no wake started
	closing atomic.Bool

	mu        sync.Mutex
	manifests map[int]manifest
}

// manifest is the manifest of an organization and its stored form.
type manifest struct {
	ref port.ManifestRef
	doc []byte
}

// lease lets the engine ask a keeper that can only be made after it.
type lease struct{ *shard.Keeper }

// Families returns the request families by name.
func Families() map[string]dialect.Family {
	return map[string]dialect.Family{dialect.OpenAIChat: openaichat.Family{}, dialect.AnthropicMessages: anthropic.Family{}}
}

// Connection returns the pair of connection and model of a family in the fake catalogue.
func Connection(family string) port.ConnectionRef {
	if family == dialect.OpenAIChat {
		return fake.ModelOpenAI()
	}
	return fake.ModelAnthropic()
}

// Org returns the id of an organization by its number.
func Org(n int) (id core.OrgID) {
	binary.BigEndian.PutUint64(id[8:], uint64(n)+1)
	return id
}

// NewCopy starts an engine copy and returns when it holds every shard.
func NewCopy(in Setup) (*Copy, error) {
	if Families()[in.Family] == nil {
		return nil, fmt.Errorf("there is no request family %q", in.Family)
	}
	if in.Shards == 0 {
		in.Shards = defaultShards
	}
	rt := core.NewRuntime()
	c := &Copy{
		in: in, rt: rt, ids: core.NewIDs(rt), db: statemem.New(rt, in.Shards), Journal: journalmem.New(rt),
		State: NewStatements(rt), manifests: map[int]manifest{},
	}
	var err error
	if c.host, err = fake.NewHost(rt, model{c}, in.Tools...); err != nil {
		return nil, err
	}
	proved := port.ProofResult{State: port.ProofProved, Evidence: port.Evidence{Kind: core.ProofOutsideEvent, ID: "the records agree"}}
	if err := c.host.Proofs.Set("done", proved); err != nil {
		return nil, err
	}
	ports := c.host.Connect(rt)
	if !in.Keep {
		ports.Objects = nowhere{}
	}
	c.Defs = records{ports.Definitions, in.Record}
	c.tools = &gateway{ToolGateway: ports.Tools, c: c}
	c.Prompt = prompt.New(c.Defs, c.tools, Families(), 64<<20)
	c.Sealer = journal.NewSealer(rt, ports.KeyRing)
	var kept journal.Store = c.Journal
	if in.Journal != nil {
		kept = in.Journal(kept)
	}
	held, state := &lease{}, c.db.Connect(c.State)
	c.Life = lifecycle.New(lifecycle.Deps{
		RT: rt, Lease: held, State: state, Journal: kept, Sealer: c.Sealer, Objects: ports.Objects, Proof: ports.Proof, Rules: oneRule{},
	})
	hooks := engine.Hooks{Lifecycle: c.Life}
	if in.Context != nil {
		hooks.Context = in.Context(c.Defs)
	}
	c.Engine = engine.New(engine.Deps{
		RT: rt, Copy: core.CopyID{1}, Config: engine.Config{Shards: in.Shards, Turns: in.Turns, RunCap: runCap}, Lease: held,
		Journal: kept, Signals: c.Journal, Sealer: c.Sealer, State: state, Prompt: c.Prompt, Families: Families(), Model: ports.Model,
		Tools: c.tools, Defs: c.Defs, Memory: ports.Memory, Objects: ports.Objects, Tokens: ports.Tokens, Access: ports.Access,
		Live: ports.Live, Steps: nowhere{}, Updates: nowhere{}, Hooks: hooks, Orders: oneOrder{}, Watch: c.watch,
	})
	var owner shard.Owner = c.Engine
	if in.Owner != nil {
		owner = in.Owner(owner)
	}
	c.keeper = shard.New(rt, c.db.Connect(rt), core.CopyID{1}, shard.Config{Address: "bench", Zone: "zone-1"}, owner)
	held.Keeper = c.keeper
	c.keeper.Start()
	for began := time.Now(); c.Engine.Stats().Shards < int(in.Shards); time.Sleep(10 * time.Millisecond) {
		if time.Since(began) > claimFor {
			return nil, errors.New("the copy did not get its shards")
		}
	}
	rt.Go("bench/sweep", func() {
		for !c.closing.Load() {
			rt.Sleep(time.Second)
			_ = c.Engine.Sweep(context.Background()) // the next one does what this one could not
		}
	})
	return c, nil
}

// Place gives a new run a place and wakes the engine, as a platform does.
func (c *Copy) Place(org int, data any) error {
	m, err := c.manifest(org)
	if err != nil {
		return err
	}
	rc, err := c.host.Run(c.ids, m.ref.Org, m.ref)
	if err != nil {
		return err
	}
	if err := c.db.AddOrder(runstate.OrderRow{
		Org: rc.Org, ID: rc.Order, Kind: rc.OrderKind, RunKind: rc.Kind, Priority: rc.Priority, AgentInstallation: rc.Installation,
		TaskID: rc.Task, StartedBy: rc.StartedBy, PrincipalRef: rc.Principal, ProofKind: core.ProofOutsideEvent,
		CapActiveSeconds: 7200, LongestRunSeconds: 7200, AttemptsAllowed: 1, State: core.OrderQueued,
	}); err != nil {
		return err
	}
	r := &Run{
		Ref: journal.Ref{Org: rc.Org, Run: rc.Run}, Org: org, Number: int(c.placed.Add(1)) - 1, Data: data,
		placed: c.rt.Steady(),
	}
	c.runs.Store(rc.Run, r)
	if err := c.db.PlaceRun(runstate.RunRow{
		Org: rc.Org, ID: rc.Run, Order: rc.Order, Loop: rc.Loop, Manifest: m.doc, ManifestHash: m.ref.Hash, JobHandle: rc.Handle,
	}); err != nil {
		return err
	}
	if c.Engine.Wake(rc.Org, rc.Run, engine.WakePlaced) != engine.WakeAccepted {
		c.missed.Add(1)
	}
	return nil
}

// Manifest returns the manifest that the runs of an organization have.
func (c *Copy) Manifest(org int) (port.ManifestRef, error) {
	m, err := c.manifest(org)
	return m.ref, err
}

func (c *Copy) manifest(org int) (manifest, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m, ok := c.manifests[org]; ok {
		return m, nil
	}
	ref, err := c.host.Definitions.Manifest(Org(org), fake.AgentGardener, fake.JobTidy, Connection(c.in.Family))
	if err != nil {
		return manifest{}, err
	}
	doc, err := json.Marshal(ref.Doc)
	if err != nil {
		return manifest{}, err
	}
	c.manifests[org] = manifest{ref, doc}
	return c.manifests[org], nil
}

// run returns what the program knows about a run.
func (c *Copy) run(id core.RunID) *Run {
	if r, ok := c.runs.Load(id); ok {
		return r.(*Run)
	}
	return nil
}

// Find returns a run that has not ended, or nil.
func (c *Copy) Find(id core.RunID) *Run { return c.run(id) }

// watch keeps the times of a run. The own work of a turn is the time from the end of the turn before it to its own end,
// without the time that the model and the tools were asked to take. So a timer that fires late counts as own work, as a
// task that waits for a processor does.
func (c *Copy) watch(id core.RunID, e engine.Event) {
	if e.Kind != engine.EventRunStart && e.Kind != engine.EventTurnEnd && e.Kind != engine.EventRunEnd {
		return
	}
	r, now := c.run(id), c.rt.Steady()
	switch {
	case r == nil:
	case e.Kind == engine.EventTurnEnd:
		if c.in.OnTurn != nil {
			c.in.OnTurn(r, now-r.from-r.away)
		}
		r.from, r.away = now, 0
	case e.Kind == engine.EventRunStart:
		r.from, r.away = now, 0
	default:
		c.runs.Delete(id)
		if !c.in.Keep {
			time.AfterFunc(dropAfter, func() { _ = c.Journal.Drop(context.Background(), r.Ref) })
		}
		if c.in.OnEnd != nil {
			c.in.OnEnd(r)
		}
	}
}

// Running returns how many placed runs have not ended.
func (c *Copy) Running() (n int) {
	c.runs.Range(func(any, any) bool { n++; return true })
	return n
}

// Settle waits until no run is left and every record is packed.
func (c *Copy) Settle(limit time.Duration) error {
	for began := time.Now(); c.Running() > 0 || c.Life.Stats().Packing > 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(began) > limit {
			return fmt.Errorf("after %v there are %d runs and %d records left", limit, c.Running(), c.Life.Stats().Packing)
		}
	}
	return nil
}

// Close hands all shards over and ends the copy.
func (c *Copy) Close() error {
	c.closing.Store(true)
	kept := make(chan error, 1)
	go func() { kept <- c.keeper.Drain(context.Background()) }()
	return errors.Join(c.Engine.Drain(context.Background()), <-kept)
}

// Problems returns what went wrong in the copy. Its numbers say nothing when this is not empty.
func (c *Copy) Problems() []string {
	out := []string{}
	note := func(n uint64, what string) {
		if n > 0 {
			out = append(out, fmt.Sprintf("%d %s", n, what))
		}
	}
	s, l := c.Engine.Stats(), c.Life.Stats()
	note(s.Panics, "panics, the last one: "+firstLine(s.LastPanic))
	note(s.Parked, "runs parked")
	note(s.Unsettled, "runs whose end was not written")
	note(s.ModelRetries, "model steps were tried again")
	note(l.NotPacked, "records were not packed: "+l.LastError)
	note(uint64(c.missed.Load()), "runs were not woken")
	return out
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

// Statements counts what an engine copy asks the run store. The store in memory names each statement at a point of the
// runtime that it was connected with.
type Statements struct {
	core.Runtime

	mu     sync.Mutex
	counts map[string]int64
}

// NewStatements returns a runtime that counts. It is given to the Connect of a runstate/mem.Database.
func NewStatements(rt core.Runtime) *Statements {
	return &Statements{Runtime: rt, counts: map[string]int64{}}
}

// Point implements core.Runtime.
func (s *Statements) Point(name string) {
	name, ours := strings.CutPrefix(name, "runstate/")
	if !ours || strings.HasSuffix(name, "/answer") {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts[name]++
}

// Count returns how often the named statements were made; without a name, how often any was.
func (s *Statements) Count(names ...string) (n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(names) == 0 {
		for _, count := range s.counts {
			n += count
		}
	}
	for _, name := range names {
		n += s.counts[name]
	}
	return n
}

// records changes the record of the model.
type records struct {
	port.Definitions
	change func(*port.ModelRecord)
}

func (d records) Model(ctx context.Context, c port.ConnectionRef) (port.ModelRecord, error) {
	record, err := d.Definitions.Model(ctx, c)
	if err == nil && d.change != nil {
		d.change(&record)
	}
	return record, err
}

// oneOrder gives every order the same text, and oneRule the same check.
type oneOrder struct{}

func (oneOrder) Message(context.Context, port.RunContext) ([]dialect.ContentPart, error) {
	return []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte("Tidy the records of the spring season.")}}, nil
}

type oneRule struct{}

func (oneRule) Rule(context.Context, port.RunContext) (port.DoneRule, error) {
	return port.DoneRule{Name: "done"}, nil
}

// nowhere takes records, updates and objects and keeps none.
type nowhere struct{}

func (nowhere) Step(port.StepRecord) {}

func (nowhere) Timing(port.TimingRecord) {}

func (nowhere) Write(context.Context, port.RunContext, port.UpdateEntry) error { return nil }

func (nowhere) Put(_ context.Context, _ core.OrgID, _ string, r io.Reader) error {
	_, err := io.Copy(io.Discard, r)
	return err
}

func (nowhere) Get(context.Context, core.OrgID, string) (io.ReadCloser, error) {
	return nil, errors.New("this copy keeps no objects")
}
