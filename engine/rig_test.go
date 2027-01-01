package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	journalmem "github.com/veyraco/fingers/journal/mem"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	statemem "github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/shard"
	"github.com/veyraco/fingers/sim/kernel"
)

// The engine is what the keeper of the shards calls the owner of the runs.
var _ shard.Owner = (*Engine)(nil)

const shards = 4

// rig is one installation in the simulator: the stores, the fake host, and the engine copies that work for it.
type rig struct {
	sideBySide bool // calls of one answer run beside a question about the rights
	t          *testing.T
	w          *kernel.World
	db         *statemem.Database
	kept       *journalmem.Store
	host       *fake.Host
	script     *fake.Scripted
	limits     *fake.Limits
	code       map[string]fake.ScriptCode // the scripts that the runner of the simulator knows, by their code
	runner     *fake.Scripts
	ids        *core.IDSource
	clock      core.Runtime // of the host
	org        core.OrgID

	config Config
	log    []string // what happened to journals, rows and tools, in the order in which it was confirmed
	broken error    // a rule that a copy broke
	panics uint64   // the panics that the test causes in one copy
	watch  func(core.RunID, Event)
	copies []*member
	calls  int                  // the calls that says made
	sentAt []time.Duration      // when each model step was sent, by the steady clock of its copy
	parks  []runstate.ParkInput // that the store of the rows took
	deaf   bool                 // no tool notices the end of its context
	gap    uint32               // the usual gap between two requests, as the manifests of place name it
	pools  []port.ManifestPool  // the pool records that the manifests of place come with
	loop   core.LoopKind        // the loop that the runs of place name, when it is set
	// procedure is the host's work of every copy that is added after it; nil: none
	procedure port.Procedure
	set    *port.RunSettings    // the run settings that the manifests of place carry
	// defs, when it is set, stands in front of the definitions of every copy that is added after it
	defs func(port.Definitions) port.Definitions
	// gateway, when it is set, stands in front of the tool gateway of every copy that is added after it
	gateway func(port.ToolGateway) port.ToolGateway
	// wrap, when it is set, stands in front of every request family of every copy that is added after it
	wrap func(dialect.Family) dialect.Family
}

// member is one engine copy with its keeper.
type member struct {
	name  string
	rt    core.Runtime
	e     *Engine
	k     *shard.Keeper
	ports fake.Ports
}

// lease lets the engine ask a keeper that can only be made after it.
type lease struct{ *shard.Keeper }

// play runs one scenario with several seeds. build sets the rig up and returns what is looked at when the time is over.
func play(t *testing.T, seeds int, until time.Duration, tools []fake.Tool, build func(r *rig) (after func())) {
	t.Helper()
	for seed := 1; seed <= seeds; seed++ {
		w := kernel.New(uint64(seed))
		r := newRig(t, w, tools...)
		after := build(r)
		w.Check("the engine keeps its rules", func() error { return r.broken })
		w.Check("nothing panics", func() error {
			for _, m := range r.copies {
				if s := &m.e.stats; s.Panics > r.panics {
					return errors.New(s.LastPanic)
				}
			}
			return nil
		})
		if err := w.Run(until); err != nil {
			t.Fatal(err)
		}
		if after != nil {
			after()
		}
		if t.Failed() {
			t.Fatalf("this was seed %d; the last things that happened were %q", seed, r.log[max(len(r.log)-20, 0):])
		}
	}
}

func newRig(t *testing.T, w *kernel.World, tools ...fake.Tool) *rig {
	r := &rig{t: t, w: w, clock: w.Runtime("host"), org: core.OrgID{1}, limits: fake.NewLimits()}
	r.db, r.kept, r.ids = statemem.New(w.Runtime("store"), shards), journalmem.New(w.Runtime("store")), core.NewIDs(r.clock)
	r.script = must(fake.NewScripted(r.limits))
	r.code = map[string]fake.ScriptCode{}
	r.runner = fake.NewScripts(r.code)
	r.host = must(fake.NewHost(r.clock, r.script, tools...))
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

// add starts an engine copy. The hooks that a test gives are completed with a life cycle that asks for the proof.
func (r *rig) add(name string, id byte, hooks Hooks) *member {
	rt := r.w.Runtime(name)
	m := &member{name: name, rt: rt, ports: r.host.Connect(rt)}
	r.copies = append(r.copies, m)
	if r.defs != nil {
		m.ports.Definitions = r.defs(m.ports.Definitions)
	}
	if r.gateway != nil {
		m.ports.Tools = r.gateway(m.ports.Tools)
	}
	families := map[string]dialect.Family{
		dialect.OpenAIChat: openaichat.Family{}, dialect.AnthropicMessages: anthropic.Family{},
	}
	if r.wrap != nil {
		for name, f := range families {
			families[name] = r.wrap(f)
		}
	}
	if hooks.Lifecycle == nil {
		hooks.Lifecycle = &proving{r: r, m: m}
	}
	if hooks.Recovery == nil {
		hooks.Recovery = recovering{}
	}
	c, held := r.config, &lease{}
	m.e = New(Deps{
		RT: rt, Copy: core.CopyID{id}, Config: c, Lease: held, Journal: loggedJournal{r.kept, r}, Signals: r.kept,
		Sealer: journal.NewSealer(rt, m.ports.KeyRing), State: loggedRows{r.db.Connect(rt), r},
		Prompt: prompt.New(m.ports.Definitions, m.ports.Tools, families, 1<<20), Families: families,
		Model: guardedModel{m.ports.Model, r, m}, Tools: guardedTools{m.ports.Tools, r, m}, Defs: m.ports.Definitions,
		Memory: m.ports.Memory, Objects: m.ports.Objects, Tokens: m.ports.Tokens, Access: m.ports.Access, Live: m.ports.Live,
		Steps: m.ports.Records, Updates: m.ports.Updates, Hooks: hooks, Orders: orders{},
		Watch: r.watch, Scripts: r.runner, Procedure: r.procedure,
	})
	m.k = shard.New(rt, r.db.Connect(rt), core.CopyID{id}, shard.Config{Address: name, Zone: "zone-1"}, m.e)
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

// drain hands everything over, as the copy does when it is told to end.
func (m *member) drain() {
	m.rt.Go("drain keeper", func() { check(m.k.Drain(context.Background())) })
	m.rt.Go("drain engine", func() { check(m.e.Drain(context.Background())) })
}

func (r *rig) note(format string, args ...any) { r.log = append(r.log, fmt.Sprintf(format, args...)) }

// count returns how many entries of the log begin with a prefix.
func (r *rig) count(prefix string) int {
	n := 0
	for _, line := range r.log {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

// orders gives every order the same text.
type orders struct{}

func (orders) Message(context.Context, port.RunContext) ([]dialect.ContentPart, error) {
	return []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte("Tidy the records of the spring season.")}}, nil
}

// loggedJournal notes every entry that was written.
type loggedJournal struct {
	journal.Store
	r *rig
}

func (j loggedJournal) Append(ctx context.Context, ref journal.Ref, e journal.Entry) error {
	err := j.Store.Append(ctx, ref, e)
	if err == nil {
		j.r.note("journal %s", e.Kind)
	}
	return err
}

// loggedRows notes the change rows and the parks.
type loggedRows struct {
	runstate.Store
	r *rig
}

func (s loggedRows) PlanChanges(
	ctx context.Context, f core.Fence, org core.OrgID, plans []runstate.ChangePlan, flags runstate.Flags,
) ([]runstate.PlanOutcome, error) {
	out, err := s.Store.PlanChanges(ctx, f, org, plans, flags)
	if err == nil {
		for i, p := range plans {
			if out[i].Result == runstate.PlanWritten {
				s.r.note("row %s planned", p.Tool)
			}
		}
	}
	return out, err
}

func (s loggedRows) SettleChange(ctx context.Context, f core.Fence, org core.OrgID, key core.ToolKey, st core.ChangeState, ref string) error {
	err := s.Store.SettleChange(ctx, f, org, key, st, ref)
	if err == nil {
		s.r.note("row %d/%d %s", key.Turn, key.Call, st)
	}
	return err
}

func (s loggedRows) Park(ctx context.Context, f core.Fence, in runstate.ParkInput) error {
	err := s.Store.Park(ctx, f, in)
	if err == nil {
		s.r.parks = append(s.r.parks, in)
	}
	return err
}

// may breaks the rule that nothing starts without a proved lease (FG29).
func (r *rig) may(m *member, what string) {
	if !m.k.Valid() && r.broken == nil {
		r.broken = fmt.Errorf("%s starts %s without a lease", m.name, what)
	}
	// The tests with late answers have one call in an answer, so no other call may start beside a question; a test with calls
	// that run side by side says so (sideBySide).
	if !r.sideBySide && r.host.Access.Waiting() > 0 && r.broken == nil {
		r.broken = fmt.Errorf("%s starts %s before the answer about the rights", m.name, what)
	}
}

type guardedModel struct {
	port.ModelStepper
	r *rig
	m *member
}

func (g guardedModel) Step(ctx context.Context, req port.StepRequest) (port.StepStream, error) {
	g.r.may(g.m, "a model step")
	g.r.note("model %s try %d", req.Conn.Model, req.Try)
	g.r.sentAt = append(g.r.sentAt, g.m.rt.Steady())
	return g.ModelStepper.Step(ctx, req)
}

type guardedTools struct {
	port.ToolGateway
	r *rig
	m *member
}

func (g guardedTools) Execute(ctx context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	g.r.may(g.m, "a call")
	g.r.note("call %s", p.Tool)
	if g.r.deaf {
		ctx = context.WithoutCancel(ctx)
	}
	result, err := g.ToolGateway.Execute(ctx, rc, p, key)
	g.r.note("answer %s", p.Tool)
	return result, err
}

func (g guardedTools) CloseKey(ctx context.Context, rc port.RunContext, tool string, key core.ToolKey) (port.CloseOutcome, error) {
	out, err := g.ToolGateway.CloseKey(ctx, rc, tool, key)
	if err == nil {
		g.r.note("closed %s %d", tool, out.State)
	}
	return out, err
}

// proving is a life cycle with the proof step: it closes a run that did what was asked, and sends one back that did not.
type proving struct {
	r *rig
	m *member

	resumed func(Run)
	failed  func(Run)
}

func (l *proving) plain() plainLifecycle {
	return plainLifecycle{func(r Run) runstate.Store { return r.(*actor).state }}
}

func (l *proving) Park(ctx context.Context, r Run, why core.ParkReason, due time.Time, note string) error {
	l.r.note("park %s", why)
	return l.plain().Park(ctx, r, why, due, note)
}

func (l *proving) Settle(ctx context.Context, f core.Fence, row runstate.RunRow, entries []journal.Entry) (bool, error) {
	return l.plain().Settle(ctx, f, row, entries)
}

func (l *proving) Resume(_ context.Context, r Run) error {
	if l.resumed != nil {
		l.resumed(r)
	}
	return nil
}

func (l *proving) Fail(ctx context.Context, r Run, cause Cause) (Verdict, error) {
	l.r.note("fail %d %d %v", cause.Kind, cause.Limit, cause.Err)
	if l.failed != nil {
		l.failed(r)
	}
	return l.plain().Fail(ctx, r, cause)
}

func (l *proving) Finish(ctx context.Context, r Run) (Verdict, error) {
	rc := r.Context()
	proof, err := l.m.ports.Proof.Check(ctx, rc, port.DoneRule{Name: "done", Kind: core.ProofOutsideEvent})
	if err != nil {
		return Ended, err
	}
	if proof.State != port.ProofProved {
		return Continue, r.Inject(dialect.Block{Kind: dialect.BlockNotice, Text: []byte("Not done yet: " + strings.Join(proof.Points, ", "))})
	}
	at, err := appendBody(r, journal.KindClose, &journalv1.Close{Outcome: uint32(core.OutcomeFinished), Totals: r.Totals()})
	if err != nil {
		return Ended, err
	}
	evidence, err := json.Marshal(map[string]any{"kind": proof.Evidence.Kind, "id": proof.Evidence.ID})
	if err != nil {
		return Ended, err
	}
	if _, err := r.(*actor).state.EndRun(ctx, r.Fence(), runstate.EndInput{
		Org: rc.Org, Run: rc.Run, Order: rc.Order, Outcome: core.OutcomeFinished, OrderState: core.OrderDone, Evidence: evidence,
		LastEpoch: at.Epoch, LastNumber: at.Number,
	}); err != nil {
		return Ended, err
	}
	return Ended, l.r.kept.Close(ctx, journal.Ref{Org: rc.Org, Run: rc.Run}, l.m.rt.Now())
}

// recovering takes the runs of another copy over in the simplest way that is right: the lost time is taken out, the epoch
// is opened, and the engine looks after the calls that have no result.
type recovering struct{}

func (recovering) Adopt(ctx context.Context, e *Engine, g runstate.ShardGrant, previous *runstate.Lease) error {
	rows, err := e.LeftOver(ctx, g.Shard)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if e.Leaving(g.Shard) {
			return nil
		}
		s := e.shard(g.Shard)
		if s == nil {
			return ErrLost
		}
		a := newActor(e, s, row, e.fence(s))
		entries, last, err := a.read()
		if err != nil {
			return err
		}
		if previous != nil && previous.Copy != e.d.Copy {
			ended := previous.RenewedAt
			if n := len(entries); n > 0 && entries[n-1].At.After(ended) {
				ended = entries[n-1].At
			}
			if err := a.state.try(ctx, func(ctx context.Context) error {
				return e.d.State.CrashInterval(ctx, a.fence, runstate.CrashInput{Org: row.Org, Run: row.ID, DeadCopy: previous.Copy, EndedAt: ended})
			}); err != nil {
				return err
			}
		}
		if a.last = last; len(entries) > 0 && last.Epoch != a.fence.Epoch {
			if err := a.openEpoch(journalv1.OpenReason_OPEN_REASON_TAKEOVER, nil); err != nil {
				return err
			}
			if entries, last, err = a.read(); err != nil {
				return err
			}
		}
		if err := e.TakeOver(Taken{Row: row, Entries: entries, Last: last}); err != nil {
			return err
		}
	}
	return nil
}

// job is one order with its run.
type job struct {
	r   *rig
	rc  port.RunContext
	ref journal.Ref
}

// place takes an order in and gives it a place at once. change may set what a test needs to be different.
func (r *rig) place(change func(o *runstate.OrderRow), models ...port.ConnectionRef) *job {
	if len(models) == 0 {
		models = []port.ConnectionRef{fake.ModelOpenAI()}
	}
	m := must(r.host.Definitions.Manifest(r.org, fake.AgentGardener, fake.JobTidy, models...))
	if r.gap > 0 || r.pools != nil || r.set != nil {
		doc := *m.Doc
		doc.GapSeconds, doc.Pools, doc.Settings = r.gap, r.pools, r.set
		m = must(fake.Seal(r.org, &doc))
	}
	rc := must(r.host.Run(r.ids, r.org, m))
	if r.loop != 0 {
		rc.Loop = r.loop
	}
	o := runstate.OrderRow{
		Org: rc.Org, ID: rc.Order, Kind: rc.OrderKind, RunKind: rc.Kind, Priority: rc.Priority, AgentInstallation: rc.Installation,
		TaskID: rc.Task, StartedBy: rc.StartedBy, PrincipalRef: rc.Principal, ProofKind: core.ProofOutsideEvent,
		CapActiveSeconds: 7200, LongestRunSeconds: 7200, AttemptsAllowed: 2, State: core.OrderQueued,
	}
	if change != nil {
		change(&o)
	}
	check(r.db.AddOrder(o))
	check(r.db.PlaceRun(runstate.RunRow{
		Org: rc.Org, ID: rc.Run, Order: rc.Order, Loop: rc.Loop, Manifest: must(json.Marshal(m.Doc)), ManifestHash: m.Hash, JobHandle: rc.Handle,
	}))
	return &job{r: r, rc: rc, ref: journal.Ref{Org: rc.Org, Run: rc.Run}}
}

func (j *job) row() runstate.RunRow {
	row, ok := j.r.db.Run(j.rc.Org, j.rc.Run)
	if !ok {
		panic("the run is gone")
	}
	return row
}

// send stores a signal for the run and counts it, as the platform does.
func (j *job) send(kind uint8, id byte, text string) {
	body := []byte(nil)
	if text != "" {
		body = must(journal.SealSignal(j.r.sealer(), j.ref, []byte(text)))
	}
	check(j.r.kept.Put(context.Background(), j.ref, journal.Signal{ID: [16]byte{id}, Kind: kind, Body: body}))
	must(j.r.db.NoteSignal(j.rc.Org, j.rc.Run))
}

// wake tells every copy that something happened to the run.
func (j *job) wake(why WakeReason) {
	for _, m := range j.r.copies {
		if !j.r.w.Killed(m.name) {
			m.e.Wake(j.rc.Org, j.rc.Run, core.ShardOf(j.rc.Run, shards), why)
		}
	}
}

// resume gives the parked run a place again.
func (j *job) resume() {
	check(j.r.db.ResumeRun(j.rc.Org, j.rc.Run, j.rc.Handle))
	j.wake(WakeResume)
}

// sealer opens the journals for the test. It has no part in the schedule.
func (r *rig) sealer() journal.Sealer {
	rt := core.NewRuntime()
	return journal.NewSealer(rt, r.host.KeyRing.Connect(rt))
}

// entries returns the accepted entries of the run with open bodies.
func (j *job) entries() []journal.Entry {
	accepted, _, err := journal.Load(context.Background(), j.r.kept, j.r.sealer(), j.ref)
	if err != nil {
		j.r.t.Errorf("the journal of the run: %v", err)
	}
	return accepted
}

// kinds returns the kinds of the entries in order.
func (j *job) kinds() string {
	var out []string
	for _, e := range j.entries() {
		out = append(out, e.Kind.String())
	}
	return strings.Join(out, " ")
}

// past reads the journal of the run as the engine does.
func (j *job) past() *past {
	p, err := history(j.entries(), func(key string) ([]byte, error) {
		r, err := j.r.host.Objects.Connect(core.NewRuntime()).Get(context.Background(), j.rc.Org, key)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		var b bytes.Buffer
		_, err = b.ReadFrom(r)
		return b.Bytes(), err
	})
	if err != nil {
		j.r.t.Fatalf("the journal of the run: %v", err)
	}
	return p
}

// texts returns everything the model was told, one line per block.
func (j *job) texts() string {
	var out []string
	for _, b := range j.past().blocks {
		text := string(b.Text)
		for _, p := range b.Content {
			text += string(p.Text)
		}
		for _, p := range b.Parts {
			text += string(p.Text) + p.Tool
		}
		for _, r := range b.Results {
			text += "[" + string(r.Body) + "]"
		}
		out = append(out, text)
	}
	return strings.Join(out, "\n")
}

// sent returns the messages of every request of the run, each as one text.
func (j *job) sent() []string {
	var out []string
	for _, req := range j.r.script.Requests() {
		if req.Run != j.rc.Run {
			continue
		}
		for _, s := range req.Content.Sections {
			if s.Name == dialect.SectionMessages {
				out = append(out, string(bytes.Join(s.Data, nil)))
			}
		}
	}
	return out
}

// grows fails the test when a request of the run is not the one before it with more at its end (FG18). It holds for a model
// without cache marks.
func (j *job) grows() {
	sent := j.sent()
	for i := 1; i < len(sent); i++ {
		if !strings.HasPrefix(sent[i], strings.TrimSuffix(sent[i-1], "]")) {
			j.r.t.Errorf("request %d does not begin with request %d:\n%s\n%s", i+1, i, sent[i], sent[i-1])
			return
		}
	}
}

// ended fails the test when the run did not end this way, with a journal that is closed.
func (j *job) ended(o core.Outcome) {
	j.r.t.Helper()
	row := j.row()
	if row.State != core.RunEnded || row.Outcome != o {
		j.r.t.Errorf("the run is %s with the outcome %s, want %s", row.State, row.Outcome, o)
		return
	}
	entries := j.entries()
	if n := len(entries); n == 0 || entries[n-1].Kind != journal.KindClose {
		j.r.t.Errorf("the journal is %s", j.kinds())
	}
}

func (j *job) parked(why core.ParkReason) {
	j.r.t.Helper()
	if row := j.row(); row.State != core.RunParked || row.ParkReason != why {
		j.r.t.Errorf("the run is %s for %s, want it parked for %s", row.State, row.ParkReason, why)
	}
}

// tool returns a tool of a test. A changing one is of the core set as well, so that every model takes it.
func tool(name string, effect core.EffectKind, takes time.Duration) fake.Tool {
	return fake.Tool{
		Def: port.ToolDef{
			Name: name, Description: "The tool " + name,
			Schema: []byte(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
		},
		Effect: effect, Scope: core.ScopeInside, Core: true, Target: "id", Takes: takes,
	}
}

// says returns an answer. A part "tool>id" is a call with that id; any other part is text.
func (r *rig) says(parts ...string) fake.Answer {
	a := fake.Answer{Usage: port.Usage{Input: 100, Output: 10}}
	for _, p := range parts {
		name, id, isCall := strings.Cut(p, ">")
		if !isCall {
			a.Parts = append(a.Parts, fake.Text(p))
			continue
		}
		r.calls++
		a.Parts = append(a.Parts, fake.Call(fmt.Sprintf("call_%d", r.calls), name, arguments(id)))
	}
	return a
}

func arguments(id string) string { return fmt.Sprintf(`{"id":%q}`, id) }

func digest(name, id string) core.Digest { return core.DigestOf(name, []byte(arguments(id))) }

// when runs fn a while after something happened for the first time.
func (r *rig) when(prefix string, later time.Duration, fn func()) {
	rt := r.w.Runtime("test")
	rt.Go("when", func() {
		for r.count(prefix) == 0 {
			rt.Sleep(20 * time.Millisecond)
		}
		rt.Sleep(later)
		fn()
	})
}

// changes returns how often each target was changed.
func (r *rig) changes() map[string]int {
	out := map[string]int{}
	for _, c := range r.host.Owner.Changes() {
		out[c.Target]++
	}
	return out
}

// ordered fails the test when a tool began before the records of its answer, or a model step before the results of the last
// one (FG28). It is for a rig with one run.
func (r *rig) ordered() {
	written, planned, open := true, 0, 0
	for i, line := range r.log {
		what, about, _ := strings.Cut(line, " ")
		bad := false
		switch {
		case what == "model":
			bad = open > 0
			written, planned = false, 0
		case line == "journal answer":
			written = true
		case what == "row" && strings.HasSuffix(about, " planned"):
			planned++
		case what == "call":
			open++
			bad = !written
			if strings.HasPrefix(about, "set") {
				planned--
				bad = bad || planned < 0
			}
		case line == "journal results":
			open = 0
		}
		if bad {
			r.t.Errorf("%q came too early: %q", line, r.log[max(i-10, 0):i+1])
			return
		}
	}
}
