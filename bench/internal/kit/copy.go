package kit

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"

	"github.com/veyraco/fingers/bench/internal/sched"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/ee/saving"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/engine/compact/control"
	"github.com/veyraco/fingers/engine/external"
	"github.com/veyraco/fingers/engine/lifecycle"
	"github.com/veyraco/fingers/engine/recovery"
	"github.com/veyraco/fingers/engine/sandbox"
	"github.com/veyraco/fingers/fake"
	enginev1 "github.com/veyraco/fingers/gen/veyra/fingers/engine/v1"
	"github.com/veyraco/fingers/gen/veyra/fingers/engine/v1/enginev1connect"
	"github.com/veyraco/fingers/journal"
	journalmem "github.com/veyraco/fingers/journal/mem"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	statemem "github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/server"
	"github.com/veyraco/fingers/shard"
)

// historyDays is how long the history of a job of this program stays. A platform takes the number of its plan.
const historyDays = 30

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

	// Server gives the copy every hook of a product (sandbox, recovery, external loops, the control of the context with the
	// saver when Context is nil) and puts it behind its service on a port of this machine: a run is woken through it.
	Server  bool
	Plan    int           // the planned runs of a copy; 0: as package shard has it
	Latency time.Duration // how long a statement at the run store takes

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
	asked  time.Duration // the last request
	away   time.Duration // what the model and the tools were asked to take since then
}

// Site is what the engine copies of an installation share: the stores in memory, the light ports and the runs. What people read
// about a run (steps, times, updates) goes nowhere, because a list of it would grow with the length of the measurement.
type Site struct {
	Journal *journalmem.Store
	Sealer  journal.Sealer
	Defs    port.Definitions

	in      Setup
	rt      core.Runtime
	ids     *core.IDSource
	db      *statemem.Database
	host    *fake.Host
	ports   fake.Ports
	tools   *gateway
	clients sync.Map // the address of a copy -> enginev1connect.EngineServiceClient
	runs    sync.Map // core.RunID -> *Run
	placed  atomic.Int64
	missed  atomic.Int64 // runs that no wake started

	mu        sync.Mutex
	manifests map[int]manifest
}

// Copy is one engine copy of a site.
type Copy struct {
	*Site
	Engine *engine.Engine
	Life   *lifecycle.Lifecycle
	Prompt *prompt.Builder
	State  *Statements // what the engine asked the run store
	Looks  *Statements // what the keeper of the shards asked it

	id      core.CopyID
	keeper  *shard.Keeper
	address string         // of the service
	server  *server.Server // nil without Setup.Server
	stop    func() error   // closes the port of the server
	closing atomic.Bool
	dead    atomic.Bool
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

// NewCopy starts the only engine copy of a new site and returns when it holds every shard.
func NewCopy(in Setup) (*Copy, error) {
	s, err := NewSite(in)
	if err != nil {
		return nil, err
	}
	c, err := s.Start(1)
	if err != nil {
		return nil, err
	}
	return c, s.Claimed(c)
}

// NewSite returns a site without a copy.
func NewSite(in Setup) (*Site, error) {
	if Families()[in.Family] == nil {
		return nil, fmt.Errorf("there is no request family %q", in.Family)
	}
	if in.Shards == 0 {
		in.Shards = defaultShards
	}
	rt := core.NewRuntime()
	s := &Site{
		in: in, rt: rt, ids: core.NewIDs(rt), db: statemem.New(rt, in.Shards), Journal: journalmem.New(rt), manifests: map[int]manifest{},
	}
	var err error
	if s.host, err = fake.NewHost(rt, model{s: s}, in.Tools...); err != nil {
		return nil, err
	}
	proved := port.ProofResult{State: port.ProofProved, Evidence: port.Evidence{Kind: core.ProofOutsideEvent, ID: "the records agree"}}
	if err := s.host.Proofs.Set("done", proved); err != nil {
		return nil, err
	}
	s.ports = s.host.Connect(rt)
	if !in.Keep {
		s.ports.Objects = nowhere{}
	}
	s.Defs = records{s.ports.Definitions, in.Record}
	s.tools = &gateway{ToolGateway: s.ports.Tools, s: s}
	s.Sealer = journal.NewSealer(rt, s.ports.KeyRing)
	return s, nil
}

// Start starts an engine copy with a number of its own, from 1 to 255. It does not wait until the copy holds shards.
func (s *Site) Start(number byte) (*Copy, error) {
	in, rt, ports := s.in, s.rt, s.ports
	c := &Copy{
		Site: s, id: core.CopyID{number}, address: fmt.Sprint("bench-", number), stop: func() error { return nil },
		State: NewStatements(rt), Looks: NewStatements(rt), Prompt: prompt.New(s.Defs, s.tools, Families(), 64<<20),
	}
	c.State.Latency, c.Looks.Latency = in.Latency, in.Latency
	var kept journal.Store = s.Journal
	if in.Journal != nil {
		kept = in.Journal(kept)
	}
	kept = mortal{kept, c}
	held, state := &lease{}, s.db.Connect(c.State)
	life := lifecycle.Deps{
		RT: rt, Lease: held, State: state, Journal: kept, Sealer: s.Sealer, Objects: ports.Objects, Proof: ports.Proof,
		HistoryDays: func(context.Context, core.OrgID) (int, error) { return historyDays, nil },
	}
	hooks := engine.Hooks{}
	if in.Server {
		boxes := sandbox.New(sandbox.Deps{RT: rt, Broker: ports.Sandbox, State: state, Lease: held})
		life.Sandbox, hooks.Sandbox = boxes, boxes
		hooks.External = external.New(rt, ports.External, external.Config{})
	}
	c.Life = lifecycle.New(life)
	hooks.Lifecycle = c.Life
	switch {
	case in.Context != nil:
		hooks.Context = in.Context(s.Defs)
	case in.Server:
		hooks.Context = control.New(control.Deps{RT: rt, Model: model{s, c}, Defs: s.Defs, Families: Families(), Saver: Saver})
	}
	if in.Server {
		hooks.Recovery = recovery.New(recovery.Deps{
			RT: rt, Copy: c.id, Lease: held, Journal: kept, Signals: s.Journal, Sealer: s.Sealer, State: state, Tools: s.tools,
			Lifecycle: c.Life,
		})
	}
	c.Engine = engine.New(engine.Deps{
		RT: rt, Copy: c.id, Config: engine.Config{Turns: in.Turns, RunCap: runCap}, Lease: held,
		Journal: kept, Signals: s.Journal, Sealer: s.Sealer, State: state, Prompt: c.Prompt, Families: Families(), Model: model{s, c},
		Tools: s.tools, Defs: s.Defs, Memory: ports.Memory, Objects: ports.Objects, Tokens: ports.Tokens, Access: ports.Access,
		Live: ports.Live, Steps: nowhere{}, Updates: nowhere{}, Hooks: hooks, Orders: oneOrder{}, Watch: c.watch,
	})
	var owner shard.Owner = c.Engine
	if in.Owner != nil {
		owner = in.Owner(owner)
	}
	var door net.Listener
	if in.Server { // the port is open before the keeper tells its address to the other copies
		var err error
		if door, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return nil, err
		}
		c.address = "http://" + door.Addr().String()
	}
	looks := s.db.Connect(c.Looks)
	c.keeper = shard.New(rt, looks, c.id, shard.Config{PlanRuns: in.Plan, Address: c.address, Zone: "zone-1"}, owner)
	held.Keeper = c.keeper
	if in.Server {
		return c, c.serve(door, state)
	}
	c.keeper.Start()
	rt.Go("bench/sweep", func() {
		for !c.closing.Load() {
			rt.Sleep(time.Second)
			_ = c.Engine.Sweep(context.Background()) // the next one does what this one could not
		}
	})
	return c, nil
}

// Saver makes the token saver of a run as the product has it.
func Saver(s control.Setup) compact.Saver {
	return saving.New(saving.Config{
		Counter: s.Counter, Model: s.CounterModel, CompactAt: int(s.Model.CompactAt), KeepRecentTokens: s.KeepTokens,
	})
}

// NeverCompact is a Setup.Record for a program that measures a conversation at its full length.
func NeverCompact(r *port.ModelRecord) { r.Window, r.CompactAt = 1<<30, 1<<30 }

// serve puts the copy behind its service and starts it.
func (c *Copy) serve(door net.Listener, state runstate.Store) (err error) {
	c.server, err = server.New(server.Deps{
		RT: c.rt, Copy: c.id, Zone: "zone-1", Version: "bench", Shards: c.in.Shards, Engine: c.Engine, Keeper: c.keeper, State: state,
		Contract: func(context.Context) (int, error) { return runstate.ContractVersion, nil },
		Journal: func(ctx context.Context) error {
			return c.Journal.Closed(ctx, time.Time{}, func(journal.Ref) error { return nil })
		},
		Sweeper: journal.Sweeper{Store: c.Journal, Clock: c.rt, Ready: c.Life.Ready, Relist: c.Life.Relist},
		Packing: c.Life.Stats,
		Alarm:   func(a server.Alarm) { Logf("alarm %s: %d new", a.Name, a.New) },
	})
	if err != nil {
		return errors.Join(err, door.Close())
	}
	srv := &http.Server{
		// Whoever reaches a port of this machine is the program itself.
		Handler:           c.server.Handler(func(r *http.Request) (server.Role, error) { return server.RoleOf(r.URL.Path), nil }),
		ReadHeaderTimeout: 10 * time.Second, Protocols: plainHTTP2(),
	}
	go func() { _ = srv.Serve(door) }() // a call to a closed port is an error of its own
	c.stop = srv.Close
	return c.server.Start(context.Background())
}

func plainHTTP2() *http.Protocols {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	return p
}

// client returns what calls the service of a copy.
func (s *Site) client(address string) enginev1connect.EngineServiceClient {
	if known, ok := s.clients.Load(address); ok {
		return known.(enginev1connect.EngineServiceClient)
	}
	door := &http.Client{Transport: &http.Transport{Protocols: plainHTTP2()}}
	known, _ := s.clients.LoadOrStore(address, enginev1connect.NewEngineServiceClient(door, address))
	return known.(enginev1connect.EngineServiceClient)
}

// Claimed returns when the copies hold every shard together.
func (s *Site) Claimed(copies ...*Copy) error {
	for began := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		held := 0
		for _, c := range copies {
			held += c.Engine.Stats().Shards
		}
		if held >= int(s.in.Shards) {
			return nil
		}
		if time.Since(began) > claimFor {
			return errors.New("not every shard found a copy")
		}
	}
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
		CapActiveSeconds: 7200, LongestRunSeconds: 7200, AttemptsAllowed: 1, State: core.OrderQueued, DoneCheck: "done",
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
	return c.wake(r.Ref)
}

// wake tells the copy that holds the run about it.
func (c *Copy) wake(ref journal.Ref) error {
	row, ok := c.db.Run(ref.Org, ref.Run)
	if !ok {
		return errors.New("kit: the run store does not know the run")
	}
	if c.server == nil {
		if c.Engine.Wake(ref.Org, ref.Run, row.RunShard, engine.WakePlaced) != engine.WakeAccepted {
			c.missed.Add(1)
		}
		return nil
	}
	for address := c.address; ; {
		out, err := c.client(address).Wake(context.Background(), connect.NewRequest(&enginev1.WakeRequest{
			OrganizationId: ref.Org[:], RunId: ref.Run[:], RunShard: uint32(row.RunShard),
			Reason: enginev1.WakeReason_WAKE_REASON_PLACED,
		}))
		if err != nil {
			return err
		}
		if out.Msg.GetStatus() == enginev1.WakeStatus_WAKE_STATUS_ACCEPTED {
			return nil
		}
		next := out.Msg.GetHolderAddress()
		if next == "" || next == address || address != c.address { // followed once; the sweep of the holder finds the run
			c.missed.Add(1)
			return nil
		}
		address = next
	}
}

// Holds reports whether the copy holds the shard of a run.
func (c *Copy) Holds(run core.RunID) bool {
	_, ok := c.keeper.Fence(core.ShardOf(run, c.in.Shards))
	return ok
}

// Kill ends the copy as a crash does: from now on nothing that it asks a store or the model comes back, and nothing that it
// writes arrives.
func (c *Copy) Kill() {
	c.dead.Store(true)
	c.State.Kill()
	c.Looks.Kill()
	_ = c.stop()
}

// mortal is the way of a copy to the journals. It ends with the copy.
type mortal struct {
	journal.Store
	c *Copy
}

// Append implements journal.Store.
func (m mortal) Append(ctx context.Context, ref journal.Ref, e journal.Entry) error {
	if m.c.dead.Load() {
		select {}
	}
	return m.Store.Append(ctx, ref, e)
}

// Manifest returns the manifest that the runs of an organization have.
func (s *Site) Manifest(org int) (port.ManifestRef, error) {
	m, err := s.manifest(org)
	return m.ref, err
}

func (s *Site) manifest(org int) (manifest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.manifests[org]; ok {
		return m, nil
	}
	ref, err := s.host.Definitions.Manifest(Org(org), fake.AgentGardener, fake.JobTidy, Connection(s.in.Family))
	if err != nil {
		return manifest{}, err
	}
	doc, err := json.Marshal(ref.Doc)
	if err != nil {
		return manifest{}, err
	}
	s.manifests[org] = manifest{ref, doc}
	return s.manifests[org], nil
}

// run returns what the program knows about a run.
func (s *Site) run(id core.RunID) *Run {
	if r, ok := s.runs.Load(id); ok {
		return r.(*Run)
	}
	return nil
}

// Find returns a run that has not ended, or nil.
func (s *Site) Find(id core.RunID) *Run { return s.run(id) }

// watch keeps the times of a run. The own work of a turn is the time from the end of the turn before it to its own end,
// without the time that the model and the tools were asked to take. So a timer that fires late counts as own work, as a
// task that waits for a processor does.
func (c *Copy) watch(id core.RunID, e engine.Event) {
	if c.dead.Load() || e.Kind != engine.EventRunStart && e.Kind != engine.EventTurnEnd && e.Kind != engine.EventRunEnd {
		return
	}
	r, now := c.run(id), c.rt.Steady()
	switch {
	case r == nil:
	case e.Kind == engine.EventTurnEnd:
		sched.Turn(now-r.from, now-r.asked, r.away)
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
func (s *Site) Running() (n int) {
	s.runs.Range(func(any, any) bool { n++; return true })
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
	if c.server != nil {
		return errors.Join(c.server.Drain(context.Background()), c.stop())
	}
	kept := make(chan error, 1)
	go func() { kept <- c.keeper.Drain(context.Background()) }()
	return errors.Join(c.Engine.Drain(context.Background()), <-kept)
}

// Problems returns what went wrong in the copy. Its numbers say nothing when this is not empty.
func (c *Copy) Problems() []string {
	out := c.Faults()
	if n := c.Engine.Stats().ModelRetries; n > 0 {
		out = append(out, fmt.Sprintf("%d model steps were tried again", n))
	}
	return out
}

// Faults returns what goes wrong in no copy, also not in one that took over the runs of a dead copy: there a model step whose
// answer nobody has is made once more.
func (c *Copy) Faults() []string {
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
	note(l.NotPacked, "records were not packed: "+l.LastError)
	note(l.Unreadable, "journals could not be read whole: "+l.LastUnreadable)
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
	Latency time.Duration // how long a statement takes; set before the first one

	dead   atomic.Bool
	mu     sync.Mutex
	counts map[string]int64
}

// NewStatements returns a runtime that counts. It is given to the Connect of a runstate/mem.Database.
func NewStatements(rt core.Runtime) *Statements {
	return &Statements{Runtime: rt, counts: map[string]int64{}}
}

// Kill ends the connection as the death of its process does: no answer ever comes back, also not that of a statement on its way.
func (s *Statements) Kill() { s.dead.Store(true) }

// Point implements core.Runtime.
func (s *Statements) Point(name string) {
	if s.dead.Load() {
		select {}
	}
	if strings.HasSuffix(name, "/answer") {
		return
	}
	if name, ours := strings.CutPrefix(name, "runstate/"); ours {
		s.mu.Lock()
		s.counts[name]++
		s.mu.Unlock()
	}
	if s.Latency > 0 {
		s.Sleep(s.Latency)
	}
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

func (d records) Model(ctx context.Context, m port.ManifestRef, c port.ConnectionRef) (port.ModelRecord, error) {
	record, err := d.Definitions.Model(ctx, m, c)
	if err == nil && d.change != nil {
		d.change(&record)
	}
	return record, err
}

// oneOrder gives every order the same text.
type oneOrder struct{}

func (oneOrder) Message(context.Context, port.RunContext) ([]dialect.ContentPart, error) {
	return []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte("Tidy the records of the spring season.")}}, nil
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
	return nil, port.ErrNoObject
}
