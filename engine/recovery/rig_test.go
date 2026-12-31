package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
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
	"github.com/veyraco/fingers/sim/kernel"
)

// errAway is the answer of somebody who does not answer.
var errAway = errors.New("nobody answers")

const (
	shards  = 4
	allDone = "Everything agrees now."
)

// rig is one installation in the simulator: the stores, the fake host, and engine copies with the real engine, the real
// life cycle and the real recovery. Nothing here ends a test: a scenario reports through the invariants of its World,
// because many Worlds run side by side.
type rig struct {
	w    *kernel.World
	db   *statemem.Database
	kept *journalmem.Store
	host *fake.Host
	ids  *core.IDSource
	org  core.OrgID

	// What a test may set before it adds a copy.
	config Config
	life   func(m *member) engine.Lifecycle // what recovery gets in place of the life cycle of the copy
	// owner answers in place of the owners of the tools when a key is closed. Without it they answer themselves.
	owner func() (port.CloseOutcome, error)
	// plan changes a call before the tool gateway plans it, or gives the error of the gateway.
	plan func(call port.ToolCall) (port.ToolCall, error)
	// The journals do not let recovery read, or write.
	noRead, noWrite bool
	// mute keeps the journal of a run from answering recovery.
	mute func(run core.RunID) bool
	// refuses keeps the journals from taking one kind of entry of a copy in recovery. appended is told of every entry that
	// they took.
	refuses  func(by string, kind journal.Kind) bool
	appended func(by string, kind journal.Kind)
	// deaf makes the journals take one kind of entry of a copy, in its engine and in its recovery, and lose every answer
	// that says so: the entry is there, and the copy never hears it.
	deaf func(by string, kind journal.Kind) bool
	// onRead and onAsk are told before a copy reads a journal in recovery, and before it asks a model.
	onRead, onAsk func(by string, run core.RunID)
	// reads is told of every journal that an engine or its life cycle reads.
	reads func(ref journal.Ref)
	// recStates and engStates stand in front of the run store of the recovery, and of that of the engine.
	recStates, engStates func(rt core.Runtime, s runstate.Store) runstate.Store
	// lifeStates stands in front of the run store of the life cycle.
	lifeStates func(s runstate.Store) runstate.Store

	copies []*member
	jobs   []*job
	of     map[core.RunID]*job
	grants map[core.RunShard][]taken // every claim, in the order of the epochs
	asked  []question
	closed map[core.ToolKey]bool // the keys that somebody closed
	late   int                   // calls whose key was closed before they arrived
	inBox  int                   // commands that began in a sandbox
	wrong  bool                  // the tool gateway was asked about the key of a command
	yes    map[core.RunID][]core.Digest
	calls  int
}

// member is one engine copy.
type member struct {
	name  string
	rt    core.Runtime
	id    core.CopyID
	e     *engine.Engine
	k     *shard.Keeper
	life  *lifecycle.Lifecycle
	rec   *Recovery
	ports fake.Ports
}

// taken is one claim of a shard.
type taken struct {
	runstate.ShardGrant
	previous *runstate.Lease
}

// question is one step that the model was asked for.
type question struct {
	by   string
	run  core.RunID
	turn int // how many answers the conversation had
	at   time.Duration
	text string
}

func newRig(w *kernel.World, tools ...fake.Tool) *rig {
	clock := w.Runtime("host")
	r := &rig{
		w: w, org: core.OrgID{1}, db: statemem.New(w.Runtime("store"), shards), ids: core.NewIDs(clock),
		kept: journalmem.New(w.Runtime("store")), of: map[core.RunID]*job{}, grants: map[core.RunShard][]taken{},
		closed: map[core.ToolKey]bool{}, yes: map[core.RunID][]core.Digest{},
	}
	r.host = must(fake.NewHost(clock, mind{r}, tools...))
	check(r.host.Proofs.Set("done", port.ProofResult{
		State: port.ProofProved, Evidence: port.Evidence{Kind: core.ProofOutsideEvent, ID: "the records agree"},
	}))
	return r
}

func must[T any](v T, err error) T {
	check(err)
	return v
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

// play runs one scenario with several seeds, one after the other.
func play(t *testing.T, seeds int, until time.Duration, tools []fake.Tool, build func(r *rig) (after func() error)) {
	t.Helper()
	for seed := 1; seed <= seeds; seed++ {
		w := kernel.New(uint64(seed))
		r := newRig(w, tools...)
		r.ends(until, build(r))
		if err := w.Run(until); err != nil {
			t.Fatal(err)
		}
	}
}

// explore runs one scenario with many seeds, on all processors.
func explore(t *testing.T, name string, seeds int, until time.Duration, build func(w *kernel.World)) {
	t.Helper()
	report := kernel.Explore(kernel.Scenario{Name: name, Until: until, Build: build}, kernel.Seeds(1, seeds), 0)
	t.Log(report)
	if !report.OK() {
		t.Fatalf("%s\n%v", report, report.Failures[0])
	}
	if report.Seeds != seeds {
		t.Fatalf("%s: want %d seeds", report, seeds)
	}
}

// many is the number of seeds of a scenario. The race detector looks at the memory, and for that a part of them is enough.
func many(seeds int) int {
	if raceEnabled {
		return seeds / 20
	}
	if testing.Short() {
		return seeds / 10
	}
	return seeds
}

// ends looks at the World when its time is over. No engine may have panicked by then.
func (r *rig) ends(until time.Duration, after func() error) {
	looked := false
	r.w.Check("the end", func() error {
		if r.w.Now() < until || looked {
			return nil
		}
		looked = true
		for _, m := range r.copies {
			if s := m.e.Stats(); s.Panics > 0 {
				return errors.New(s.LastPanic)
			}
		}
		return after()
	})
}

// lose takes entries of the newest attempt out of the store, as a store loses them whose disk is gone. They are counted
// from 1. The signals of the run are gone too.
func (j *job) lose(gone func(n int) bool) {
	all, ctx := j.stored(j.run()), context.Background()
	check(j.r.kept.Drop(ctx, j.ref()))
	for i, e := range all {
		if !gone(i + 1) {
			check(j.r.kept.Append(ctx, j.ref(), e))
		}
	}
}

// lease lets the engine and its hooks ask a keeper that can only be made after them.
type lease struct{ *shard.Keeper }

// add starts an engine copy.
func (r *rig) add(name string, id byte) *member {
	rt := r.w.Runtime(name)
	m := &member{name: name, rt: rt, id: core.CopyID{id}, ports: r.host.Connect(rt)}
	r.copies = append(r.copies, m)
	held, state := &lease{}, r.db.Connect(rt)
	recState, engState := runstate.Store(state), runstate.Store(state)
	if r.recStates != nil {
		recState = r.recStates(rt, state)
	}
	lifeState := runstate.Store(state)
	if r.lifeStates != nil {
		lifeState = r.lifeStates(state)
	}
	if r.engStates != nil {
		engState = r.engStates(rt, state)
	}
	sealer, tools := journal.NewSealer(rt, m.ports.KeyRing), closing{m.ports.Tools, r}
	stored := journal.Store(deafened{r.kept, r, name})
	if r.reads != nil {
		stored = watched{stored, r.reads}
	}
	m.life = lifecycle.New(lifecycle.Deps{
		RT: rt, Lease: held, State: lifeState, Journal: stored, Sealer: sealer, Objects: m.ports.Objects, Proof: m.ports.Proof,
		Approvals: people{r},
	})
	var life engine.Lifecycle = m.life
	if r.life != nil {
		life = r.life(m)
	}
	m.rec = New(Deps{
		RT: rt, Copy: m.id, Lease: held, Journal: shaky{deafened{r.kept, r, name}, r, name}, Signals: r.kept, Sealer: sealer, State: recState, Tools: tools,
		Lifecycle: life, Config: r.config,
	})
	families := map[string]dialect.Family{dialect.OpenAIChat: openaichat.Family{}}
	m.e = engine.New(engine.Deps{
		RT: rt, Copy: m.id, Config: engine.Config{}, Lease: held, Journal: stored, Signals: r.kept,
		Sealer: sealer, State: engState,
		Prompt: prompt.New(m.ports.Definitions, m.ports.Tools, families, 1<<20), Families: families, Model: m.ports.Model, Tools: tools,
		Defs: m.ports.Definitions, Memory: m.ports.Memory, Objects: m.ports.Objects, Tokens: m.ports.Tokens, Access: m.ports.Access,
		Live: m.ports.Live, Steps: m.ports.Records, Updates: m.ports.Updates, Orders: orders{},
		Hooks: engine.Hooks{Lifecycle: m.life, Recovery: noting{m.rec, r}, Sandbox: box{r, rt}},
	})
	m.k = shard.New(rt, r.db.Connect(rt), m.id, shard.Config{Address: name, Zone: "zone-1"}, m.e)
	held.Keeper = m.k
	m.k.Start()
	rt.Go("sweep", func() {
		for {
			rt.Sleep(time.Second)
			_ = m.e.Sweep(context.Background()) // the next one does what this one could not
		}
	})
	return m
}

// drain hands everything over, as the copy does when it is told to end. done is called when nothing is left here.
func (m *member) drain(done func()) {
	m.rt.Go("drain keeper", func() {
		check(m.k.Drain(context.Background()))
		done()
	})
	m.rt.Go("drain engine", func() { check(m.e.Drain(context.Background())) })
}

// when runs fn in a task of its own, some time after ready reported true.
func (r *rig) when(ready func() bool, later time.Duration, fn func()) {
	rt := r.w.Runtime("test")
	rt.Go("when", func() {
		for !ready() {
			rt.Sleep(100 * time.Millisecond)
		}
		rt.Sleep(later)
		fn()
	})
}

func (r *rig) at(t time.Duration, fn func()) { r.when(func() bool { return true }, t, fn) }

func (r *rig) dead(name string) func() bool { return func() bool { return r.w.Killed(name) } }

// noting writes down every claim before recovery works on it.
type noting struct {
	*Recovery
	r *rig
}

func (n noting) Adopt(ctx context.Context, e *engine.Engine, g runstate.ShardGrant, previous *runstate.Lease) error {
	list := n.r.grants[g.Shard]
	if len(list) == 0 || list[len(list)-1].Epoch < g.Epoch {
		n.r.grants[g.Shard] = append(list, taken{g, previous})
	}
	return n.Recovery.Adopt(ctx, e, g, previous)
}

// deafened is the journal store of a copy, whose answers to some appends are lost (rig.deaf).
type deafened struct {
	journal.Store
	r  *rig
	by string
}

func (d deafened) Append(ctx context.Context, ref journal.Ref, e journal.Entry) error {
	err := d.Store.Append(ctx, ref, e)
	if err == nil && d.r.deaf != nil && d.r.deaf(d.by, e.Kind) {
		return errAway
	}
	return err
}

// shaky is the journal store as recovery sees it: a test can keep it from answering.
type shaky struct {
	journal.Store
	r  *rig
	by string
}

func (s shaky) Read(ctx context.Context, ref journal.Ref, from journal.Pos, yield func(journal.Entry) error) error {
	if s.r.onRead != nil {
		s.r.onRead(s.by, ref.Run)
	}
	if s.r.noRead || s.r.mute != nil && s.r.mute(ref.Run) {
		return errAway
	}
	return s.Store.Read(ctx, ref, from, yield)
}

func (s shaky) Append(ctx context.Context, ref journal.Ref, e journal.Entry) error {
	if s.r.noWrite || s.r.w.Killed(s.by) || s.r.refuses != nil && s.r.refuses(s.by, e.Kind) {
		return errAway
	}
	err := s.Store.Append(ctx, ref, e)
	if err == nil && s.r.appended != nil {
		if s.r.appended(s.by, e.Kind); s.r.w.Killed(s.by) {
			return errAway // the copy died in the middle of the write and never heard of it
		}
	}
	return err
}

// closing notes the keys that an owner was asked to close, and the calls that came too late for it.
type closing struct {
	port.ToolGateway
	r *rig
}

func (c closing) Plan(ctx context.Context, rc port.RunContext, call port.ToolCall) (port.ToolPlan, error) {
	if c.r.plan != nil {
		var err error
		if call, err = c.r.plan(call); err != nil {
			return port.ToolPlan{}, err
		}
	}
	return c.ToolGateway.Plan(ctx, rc, call)
}

func (c closing) Execute(ctx context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	result, err := c.ToolGateway.Execute(ctx, rc, p, key)
	if err == nil && result.Status == port.ToolKeyClosed {
		c.r.late++
	}
	return result, err
}

func (c closing) CloseKey(ctx context.Context, rc port.RunContext, tool string, key core.ToolKey) (port.CloseOutcome, error) {
	c.r.wrong = c.r.wrong || tool == inSandbox
	if c.r.owner != nil {
		return c.r.owner()
	}
	out, err := c.ToolGateway.CloseKey(ctx, rc, tool, key)
	if err == nil {
		c.r.closed[key] = true
	}
	return out, err
}

// box runs the commands of the sandbox. Each takes two seconds.
type box struct {
	r  *rig
	rt core.Runtime
}

func (b box) Exec(context.Context, engine.Run, port.ToolPlan, core.ToolKey) (port.ToolResult, error) {
	b.r.inBox++
	b.rt.Sleep(2 * time.Second)
	return port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte("It ran.")}, nil
}

func (box) Flags(context.Context, engine.Run, bool, []string) error { return nil }
func (box) EndOfTurn(context.Context, engine.Run) error             { return nil }
func (box) Release(context.Context, engine.Run) (string, error)     { return "", nil }

type orders struct{}

func (orders) Message(context.Context, port.RunContext) ([]dialect.ContentPart, error) {
	return []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte("Tidy the records of the spring season.")}}, nil
}

// people remember what they said yes to since the run parked.
type people struct{ r *rig }

func (p people) Approved(_ context.Context, rc port.RunContext) ([]core.Digest, error) {
	return p.r.yes[rc.Run], nil
}

// mind is a model that answers by what it reads: the number of answers in the conversation decides which one is next. So a
// step that another copy asks again gets the same answer.
type mind struct{ r *rig }

func (m mind) Connect(rt core.Runtime) port.ModelStepper { return thinking{m.r, rt} }

type thinking struct {
	r  *rig
	rt core.Runtime
}

func (s thinking) Step(ctx context.Context, req port.StepRequest) (port.StepStream, error) {
	j, q := s.r.of[req.Run], question{run: req.Run, at: s.r.w.Now()}
	for _, m := range s.r.copies {
		if m.rt == s.rt {
			q.by = m.name
		}
	}
	for _, section := range req.Content.Sections {
		if section.Name == dialect.SectionMessages {
			q.text = string(bytes.Join(section.Data, nil))
		}
	}
	q.turn = strings.Count(q.text, `{"role":"assistant"`)
	s.r.asked = append(s.r.asked, q)
	if s.r.onAsk != nil {
		s.r.onAsk(q.by, req.Run)
	}
	answers := j.says
	if req.Run != j.runs[0] && j.again != nil {
		answers = j.again
	}
	one, err := fake.NewScripted(nil, answers[min(q.turn, len(answers)-1)])
	if err != nil {
		return nil, err
	}
	return one.Connect(s.rt).Step(ctx, req)
}

// job is one order with its runs.
type job struct {
	r     *rig
	m     port.ManifestRef
	rc    port.RunContext
	runs  []core.RunID  // the attempts
	says  []fake.Answer // the answers of the model, by turn; the last one is given again and again
	again []fake.Answer // the same for the later attempts
}

// place takes an order in and gives it a place at once.
func (r *rig) place(p core.Priority, answers ...fake.Answer) *job {
	m := must(r.host.Definitions.Manifest(r.org, fake.AgentGardener, fake.JobTidy, fake.ModelOpenAI()))
	j := &job{r: r, m: m, rc: must(r.host.Run(r.ids, r.org, m)), says: append(answers, r.answer(allDone))}
	j.rc.Priority = p
	check(r.db.AddOrder(runstate.OrderRow{
		Org: j.rc.Org, ID: j.rc.Order, Kind: j.rc.OrderKind, RunKind: j.rc.Kind, Priority: p, AgentInstallation: j.rc.Installation,
		TaskID: j.rc.Task, StartedBy: j.rc.StartedBy, PrincipalRef: j.rc.Principal, ProofKind: core.ProofOutsideEvent,
		CapActiveSeconds: 7200, LongestRunSeconds: 7200, AttemptsAllowed: 2, State: core.OrderQueued, DoneCheck: "done",
	}))
	r.jobs = append(r.jobs, j)
	j.attempt(j.rc.Run)
	return j
}

// attempt gives the order a place for its next attempt.
func (j *job) attempt(id core.RunID) {
	j.runs, j.r.of[id] = append(j.runs, id), j
	check(j.r.db.PlaceRun(runstate.RunRow{
		Org: j.rc.Org, ID: id, Order: j.rc.Order, Loop: j.rc.Loop, Manifest: must(json.Marshal(j.m.Doc)), ManifestHash: j.m.Hash,
		JobHandle: j.rc.Handle,
	}))
}

// repeats places the next attempt whenever the order is queued again, as the platform does.
func (j *job) repeats() {
	rt := j.r.w.Runtime("test")
	rt.Go("platform", func() {
		for {
			rt.Sleep(time.Second)
			if j.order().State == core.OrderQueued {
				j.attempt(must(j.r.ids.New()))
			}
		}
	})
}

// run is the newest attempt.
func (j *job) run() core.RunID { return j.runs[len(j.runs)-1] }

func (j *job) ref() journal.Ref { return journal.Ref{Org: j.rc.Org, Run: j.run()} }

func (j *job) row() runstate.RunRow { return j.rowOf(j.run()) }

func (j *job) rowOf(id core.RunID) runstate.RunRow {
	row, ok := j.r.db.Run(j.rc.Org, id)
	if !ok {
		panic("the run is gone")
	}
	return row
}

func (j *job) is(s core.RunState) func() bool { return func() bool { return j.row().State == s } }

// quiet is a way to the stores that has no part in the schedule.
func (r *rig) quiet() *statemem.Store { return r.db.Connect(core.NewRuntime()) }

func (j *job) order() runstate.OrderRow {
	return must(j.r.quiet().Order(context.Background(), j.rc.Org, j.rc.Order))
}

func (j *job) changes() []runstate.ChangeRow {
	return must(j.r.quiet().ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order))
}

func (r *rig) sealer() journal.Sealer {
	rt := core.NewRuntime()
	return journal.NewSealer(rt, r.host.KeyRing.Connect(rt))
}

// approve is the yes of a person to a call of the run, and gives it its place back.
func (j *job) approve(digest core.Digest) {
	rc := j.rc
	rc.Run = j.run()
	j.r.host.Tools.Approve(rc, port.ToolPlan{Digest: digest})
	j.r.yes[rc.Run] = []core.Digest{digest}
	j.resume()
}

func (j *job) resume() {
	check(j.r.db.ResumeRun(j.rc.Org, j.run(), j.rc.Handle))
	for _, m := range j.r.copies {
		if !j.r.w.Killed(m.name) {
			m.e.Wake(j.rc.Org, j.run(), core.ShardOf(j.run(), shards), engine.WakeResume)
		}
	}
}

// reopen opens an order again that is not finished, as a person does. The platform then places the next attempt.
func (j *job) reopen() { check(j.r.db.MoveOrder(j.rc.Org, j.rc.Order, core.OrderQueued)) }

// stop stores a stop for the run and counts it, as the platform does. A sweep finds it.
func (j *job) stop() {
	check(j.r.kept.Put(context.Background(), j.ref(), journal.Signal{ID: [16]byte{1}, Kind: journal.SignalStop}))
	must(j.r.db.NoteSignal(j.rc.Org, j.run()))
}

// stored returns everything that the journal of an attempt holds, with sealed bodies.
func (j *job) stored(id core.RunID) []journal.Entry {
	var out []journal.Entry
	check(j.r.kept.Read(context.Background(), journal.Ref{Org: j.rc.Org, Run: id}, journal.Pos{}, func(e journal.Entry) error {
		out = append(out, e)
		return nil
	}))
	return out
}

// entries returns what counts of the journal of an attempt.
func (j *job) entries(id core.RunID) ([]journal.Entry, error) {
	accepted, _, err := journal.Load(context.Background(), j.r.kept, j.r.sealer(), journal.Ref{Org: j.rc.Org, Run: id})
	if err != nil {
		return nil, fmt.Errorf("the journal of attempt %d: %w", slices.Index(j.runs, id)+1, err)
	}
	return accepted, nil
}

// kinds returns the kinds of the entries of an attempt in order.
func (j *job) kinds(id core.RunID) string {
	entries, err := j.entries(id)
	if err != nil {
		return err.Error()
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Kind.String())
	}
	return strings.Join(out, " ")
}

// made returns how often each target was changed.
func (r *rig) made() map[string]int {
	out := map[string]int{}
	for _, c := range r.host.Owner.Changes() {
		out[c.Target]++
	}
	return out
}

// ended returns an error when the newest attempt and the order did not end this way.
func (j *job) ended(o core.Outcome, s core.OrderState) error {
	if row, order := j.row(), j.order(); row.State != core.RunEnded || row.Outcome != o || order.State != s {
		return fmt.Errorf("attempt %d is %s %s with the outcome %s, its order is %s; want the outcome %s and %s; its journal is %s",
			row.Attempt, row.State, row.ParkReason, row.Outcome, order.State, o, s, j.kinds(j.run()))
	}
	return nil
}

func (j *job) parked(why core.ParkReason) error {
	if row := j.row(); row.State != core.RunParked || row.ParkReason != why {
		return fmt.Errorf("attempt %d is %s %s %s, want it parked for %s; its journal is %s",
			row.Attempt, row.State, row.ParkReason, row.Outcome, why, j.kinds(j.run()))
	}
	return nil
}

// rows returns an error when the change rows of the order do not have these states, in the order of their names.
func (j *job) rows(want ...string) error {
	var got []string
	for _, row := range j.changes() {
		got = append(got, row.State.String())
	}
	if slices.Sort(got); !slices.Equal(got, want) {
		return fmt.Errorf("the rows are %v, want %v", got, want)
	}
	return nil
}

// tool returns a tool of a test. Its argument id says what a call changes, and text is what it writes.
func tool(name string, effect core.EffectKind, scope core.Scope, takes time.Duration) fake.Tool {
	return fake.Tool{
		Def: port.ToolDef{
			Name: name, Description: "The tool " + name,
			Schema: []byte(`{"type":"object","properties":{"id":{"type":"string"},"text":{"type":"string"}},"required":["id"]}`),
		},
		Effect: effect, Scope: scope, Core: true, Target: "id", Takes: takes,
	}
}

func looks(takes time.Duration) fake.Tool {
	return tool("look", core.EffectReads, core.ScopeInside, takes)
}

func sets(takes time.Duration) fake.Tool {
	return tool("set", core.EffectRepeatableWithKey, core.ScopeInside, takes)
}

func puts(takes time.Duration) fake.Tool {
	return tool("put", core.EffectRepeatable, core.ScopeInside, takes)
}

// inSandbox is the tool that works in the sandbox.
const inSandbox = "shell"

func shell() fake.Tool {
	t := tool(inSandbox, core.EffectRepeatableWithKey, core.ScopeInside, 0)
	t.Sandbox = true
	return t
}

// pays returns a tool whose change is made outside and must not be made twice.
func pays(takes time.Duration) fake.Tool {
	return tool("pay", core.EffectNotRepeatable, core.ScopeOutside, takes)
}

// sends returns a tool that changes something outside and says that it moves no money.
func sends() fake.Tool {
	t := tool("send", core.EffectNotRepeatable, core.ScopeOutside, 0)
	t.Money = core.MoneyNo
	return t
}

func arguments(about string) string {
	id, text, _ := strings.Cut(about, ":")
	return fmt.Sprintf(`{"id":%q,"text":%q}`, id, text)
}

func digest(name, about string) core.Digest { return core.DigestOf(name, []byte(arguments(about))) }

// answer returns an answer of the model. A part "tool>id:text" is a call; any other part is text.
func (r *rig) answer(parts ...string) fake.Answer {
	a := fake.Answer{Usage: port.Usage{Input: 100, Output: 10}}
	for _, p := range parts {
		name, about, isCall := strings.Cut(p, ">")
		if !isCall {
			a.Parts = append(a.Parts, fake.Text(p))
			continue
		}
		r.calls++
		a.Parts = append(a.Parts, fake.Call(fmt.Sprintf("call_%d", r.calls), name, arguments(about)))
	}
	return a
}

// slow makes the model think before it answers.
func slow(a fake.Answer, wait time.Duration) fake.Answer {
	a.Wait = wait
	return a
}

// watched tells of every journal that is read.
type watched struct {
	journal.Store
	read func(ref journal.Ref)
}

func (w watched) Read(ctx context.Context, ref journal.Ref, from journal.Pos, yield func(journal.Entry) error) error {
	w.read(ref)
	return w.Store.Read(ctx, ref, from, yield)
}
