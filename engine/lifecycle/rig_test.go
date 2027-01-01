package lifecycle

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact/control"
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

const (
	shards  = 4
	allDone = "Everything agrees now."
)

// rig is one installation in the simulator: the stores, the fake host, and engine copies with the real engine and the real
// life cycle.
type rig struct {
	t      *testing.T
	w      *kernel.World
	db     *statemem.Database
	kept   *journalmem.Store
	host   *fake.Host
	script *fake.Scripted
	ids    *core.IDSource
	org    core.OrgID

	// What a test may set before it adds a copy.
	proof     port.ProofChecker // in place of the one of the host
	journal   journal.Store     // in place of kept, for the life cycle
	approvals Approvals
	sandbox   Sandbox
	doubt     []runstate.ChangeRow                           // changes of earlier attempts
	ends      []runstate.EndInput                            // what every end handed to the store
	sweeps    time.Duration                                  // how often a copy sweeps; 0 is every second
	wrap      func(engine.Lifecycle) engine.Lifecycle        // what the engine gets in place of the life cycle
	history   func(context.Context, core.OrgID) (int, error) // the history days of the host; nil: none

	written journal.Store     // in place of kept, for the entries of the engine
	scripts port.ScriptRunner // runs the scripts of script__run; nil: there is none
	turns   int               // the turns of a run in the configuration; 0 is the default
	unsure  bool              // the owner of a tool cannot say what became of any key
	opening port.Opening      // what stands before the order; nil: nothing
	compact int               // the context is compacted above this many tokens; 0: never

	rowsAway bool // the rows of ended runs cannot be read just now; a test may change it at any time
	runsAway bool // no run can be read alone; a test may change it at any time

	copies []*member
	calls  int
	parks  []runstate.ParkInput // that the store of the rows took
}

// member is one engine copy.
type member struct {
	name  string
	rt    core.Runtime
	id    core.CopyID
	e     *engine.Engine
	k     *shard.Keeper
	life  *Lifecycle
	ports fake.Ports
}

// play runs one scenario with several seeds. build sets the rig up and returns what is looked at when the time is over.
func play(t *testing.T, seeds int, until time.Duration, tools []fake.Tool, build func(r *rig) (after func())) {
	t.Helper()
	for seed := 1; seed <= seeds; seed++ {
		w := kernel.New(uint64(seed))
		r := newRig(t, w, tools...)
		after := build(r)
		w.Check("nothing panics", func() error {
			for _, m := range r.copies {
				if s := m.e.Stats(); s.Panics > 0 {
					return errors.New(s.LastPanic)
				}
			}
			return nil
		})
		if err := w.Run(until); err != nil {
			t.Fatal(err)
		}
		after()
		if t.Failed() {
			t.Fatalf("this was seed %d", seed)
		}
	}
}

func newRig(t *testing.T, w *kernel.World, tools ...fake.Tool) *rig {
	if len(tools) == 0 {
		tools = []fake.Tool{sets()}
	}
	clock := w.Runtime("host")
	r := &rig{t: t, w: w, org: core.OrgID{1}}
	r.db, r.kept, r.ids = statemem.New(w.Runtime("store"), shards), journalmem.New(w.Runtime("store")), core.NewIDs(clock)
	r.script = must(fake.NewScripted(nil))
	r.host = must(fake.NewHost(clock, r.script, tools...))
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

// lease lets the engine and the life cycle ask a keeper that can only be made after them.
type lease struct{ *shard.Keeper }

// add starts an engine copy.
func (r *rig) add(name string, id byte) *member {
	rt := r.w.Runtime(name)
	m := &member{name: name, rt: rt, id: core.CopyID{id}, ports: r.host.Connect(rt)}
	r.copies = append(r.copies, m)
	held, state := &lease{}, doubted{r.db.Connect(rt), r}
	sealer := journal.NewSealer(rt, m.ports.KeyRing)
	proof := m.ports.Proof
	if r.proof != nil {
		proof = r.proof
	}
	kept := journal.Store(r.kept)
	if r.journal != nil {
		kept = r.journal
	}
	m.life = New(Deps{
		RT: rt, Lease: held, State: state, Journal: kept, Sealer: sealer, Objects: m.ports.Objects, Proof: proof,
		Approvals: r.approvals, Sandbox: r.sandbox, HistoryDays: r.history,
	})
	written := journal.Store(r.kept)
	if r.written != nil {
		written = r.written
	}
	families := map[string]dialect.Family{dialect.OpenAIChat: openaichat.Family{}}
	var life engine.Lifecycle = m.life
	if r.wrap != nil {
		life = r.wrap(life)
	}
	gateway := m.ports.Tools
	if r.unsure {
		gateway = unsure{gateway}
	}
	hooks := engine.Hooks{Lifecycle: life, Recovery: recovering{r, m, sealer}}
	defs := port.Definitions(m.ports.Definitions)
	if r.compact > 0 { // the engine reads the threshold from the record of the run's model
		defs = compactedAt{defs, r.compact}
		hooks.Context = control.New(control.Deps{RT: rt, Model: m.ports.Model, Defs: defs, Families: families})
	}
	m.e = engine.New(engine.Deps{
		RT: rt, Copy: m.id, Config: engine.Config{Turns: r.turns}, Lease: held, Journal: written, Signals: r.kept,
		Sealer: sealer, State: state, Prompt: prompt.New(m.ports.Definitions, m.ports.Tools, families, 1<<20), Families: families,
		Model: m.ports.Model, Tools: gateway, Defs: defs, Memory: m.ports.Memory, Objects: m.ports.Objects,
		Opening: r.opening,
		Tokens:  m.ports.Tokens, Access: m.ports.Access, Live: m.ports.Live, Steps: m.ports.Records, Updates: m.ports.Updates,
		Hooks:  hooks,
		Orders: orders{}, Scripts: r.scripts,
	})
	m.k = shard.New(rt, r.db.Connect(rt), m.id, shard.Config{Address: name, Zone: "zone-1"}, m.e)
	held.Keeper = m.k
	m.k.Start()
	rt.Go("sweep", func() {
		for {
			rt.Sleep(cmp.Or(r.sweeps, time.Second))
			_ = m.e.Sweep(context.Background()) // the next one does what this one could not
		}
	})
	return m
}

// compactedAt gives every model record a size above which the context is compacted.
type compactedAt struct {
	port.Definitions
	tokens int
}

func (d compactedAt) Model(ctx context.Context, ref port.ManifestRef, c port.ConnectionRef) (port.ModelRecord, error) {
	m, err := d.Definitions.Model(ctx, ref, c)
	m.CompactAt = uint32(d.tokens)
	return m, err
}

// unsure is a gateway whose owners cannot say what became of a key (port.CloseUnknown).
type unsure struct{ port.ToolGateway }

func (unsure) CloseKey(context.Context, port.RunContext, string, core.ToolKey) (port.CloseOutcome, error) {
	return port.CloseOutcome{State: port.CloseUnknown}, nil
}

// addAfterDeath starts another copy a moment after the first one died.
func (r *rig) addAfterDeath(name string, id byte) {
	r.when(func() bool { return r.w.Killed("a") }, 0, func() { r.add(name, id) })
}

// when runs fn some time after ready reported true.
func (r *rig) when(ready func() bool, later time.Duration, fn func()) {
	rt := r.w.Runtime("test")
	rt.Go("when", func() {
		for !ready() {
			rt.Sleep(20 * time.Millisecond)
		}
		rt.Sleep(later)
		fn()
	})
}

// doubted adds changes to those that the store has, keeps back the rows of ended runs while they are away, and notes the parks
// and the ends.
type doubted struct {
	runstate.Store
	r *rig
}

func (s doubted) EndRun(ctx context.Context, f core.Fence, in runstate.EndInput) (runstate.EndResult, error) {
	s.r.ends = append(s.r.ends, in)
	return s.Store.EndRun(ctx, f, in)
}

// ChangesOfOrder implements runstate.Store.
func (s doubted) ChangesOfOrder(ctx context.Context, org core.OrgID, id core.OrderID) ([]runstate.ChangeRow, error) {
	rows, err := s.Store.ChangesOfOrder(ctx, org, id)
	return append(rows, s.r.doubt...), err
}

func (s doubted) Park(ctx context.Context, f core.Fence, in runstate.ParkInput) error {
	err := s.Store.Park(ctx, f, in)
	if err == nil {
		s.r.parks = append(s.r.parks, in)
	}
	return err
}

func (s doubted) Run(ctx context.Context, org core.OrgID, id core.RunID) (runstate.RunRow, error) {
	if s.r.runsAway {
		return runstate.RunRow{}, errors.New("the run cannot be read")
	}
	row, err := s.Store.Run(ctx, org, id)
	if err == nil && s.r.rowsAway && row.State == core.RunEnded {
		return runstate.RunRow{}, errors.New("the row cannot be read")
	}
	return row, err
}

type orders struct{}

func (orders) Message(context.Context, port.RunContext) ([]dialect.ContentPart, error) {
	return []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte("Tidy the records of the spring season.")}}, nil
}

// driven takes the place of the proof step of the life cycle: the engine asks for it when the model says that it is done,
// and the run is ended, parked or failed there as the test says, with the life cycle itself.
type driven struct {
	*Lifecycle
	finish func(l *Lifecycle, r engine.Run) (engine.Verdict, error)
}

// Finish implements engine.Lifecycle.
func (d driven) Finish(_ context.Context, r engine.Run) (engine.Verdict, error) {
	return d.finish(d.Lifecycle, r)
}

// atFinish sets what the copies that are added later do in place of the proof step.
func (r *rig) atFinish(finish func(l *Lifecycle, r engine.Run) (engine.Verdict, error)) {
	r.wrap = func(life engine.Lifecycle) engine.Lifecycle { return driven{life.(*Lifecycle), finish} }
}

// recovering is a small stand-in for the takeover: the lost time is taken out, the state write that the dead copy left out
// is made, and every other run goes on.
type recovering struct {
	r      *rig
	m      *member
	sealer journal.Sealer
}

func (x recovering) Adopt(ctx context.Context, e *engine.Engine, g runstate.ShardGrant, previous *runstate.Lease) error {
	rows, err := e.LeftOver(ctx, g.Shard)
	if err != nil {
		return err
	}
	state := x.r.db.Connect(x.m.rt)
	for _, row := range rows {
		f, ok := x.m.k.Fence(g.Shard)
		if !ok {
			return engine.ErrLost
		}
		ref := journal.Ref{Org: row.Org, Run: row.ID}
		entries, last, err := journal.Load(ctx, x.r.kept, x.sealer, ref)
		if err != nil {
			return err
		}
		if previous != nil && previous.Copy != x.m.id {
			in := runstate.CrashInput{Org: row.Org, Run: row.ID, DeadCopy: previous.Copy, EndedAt: previous.RenewedAt}
			if n := len(entries); n > 0 && entries[n-1].At.After(in.EndedAt) {
				in.EndedAt = entries[n-1].At
			}
			if err := state.CrashInterval(ctx, f, in); err != nil {
				return err
			}
		}
		settled, err := x.m.life.Settle(ctx, f, row, entries)
		if err != nil {
			return err
		}
		if settled {
			continue
		}
		if len(entries) > 0 && last.Epoch != f.Epoch {
			open := journal.Entry{Pos: journal.Pos{Epoch: f.Epoch, Number: last.Number + 1}, Kind: journal.KindOpen, At: x.m.rt.Now()}
			if open.Body, err = journal.EncodeBody(open.Kind, &journalv1.Open{
				CopyId: x.m.id[:], Reason: journalv1.OpenReason_OPEN_REASON_TAKEOVER, Attempt: uint32(row.Attempt),
				ManifestHash: row.ManifestHash[:],
				LastAccepted: &journalv1.Position{Epoch: uint32(last.Epoch), Number: uint32(last.Number)},
			}); err != nil {
				return err
			}
			sealed := open
			if sealed.Body, err = x.sealer.Seal(row.Org, ref, open.Pos, open.Kind, open.Body); err != nil {
				return err
			}
			if err := x.r.kept.Append(ctx, ref, sealed); err != nil {
				return err
			}
			entries, last = append(entries, open), open.Pos
		}
		if err := e.TakeOver(engine.Taken{Row: row, Entries: entries, Last: last}); err != nil {
			return err
		}
	}
	return nil
}

// job is one order with its newest run.
type job struct {
	r   *rig
	m   port.ManifestRef
	rc  port.RunContext
	ref journal.Ref
}

// place takes an order in and gives it a place at once. change may set what a test needs to be different.
func (r *rig) place(loop core.LoopKind, change func(o *runstate.OrderRow)) *job {
	m := must(r.host.Definitions.Manifest(r.org, fake.AgentGardener, fake.JobTidy, fake.ModelOpenAI()))
	j := &job{r: r, m: m, rc: must(r.host.Run(r.ids, r.org, m))}
	j.rc.Loop = loop
	o := runstate.OrderRow{
		Org: j.rc.Org, ID: j.rc.Order, Kind: j.rc.OrderKind, RunKind: j.rc.Kind, Priority: j.rc.Priority,
		AgentInstallation: j.rc.Installation, TaskID: j.rc.Task, StartedBy: j.rc.StartedBy, PrincipalRef: j.rc.Principal,
		ProofKind: core.ProofOutsideEvent, CapActiveSeconds: 7200, LongestRunSeconds: 7200, State: core.OrderQueued,
		DoneCheck: "done",
	}
	if change != nil {
		change(&o)
	}
	check(r.db.AddOrder(o))
	j.attempt(j.rc.Run)
	return j
}

// attempt gives the order a place for its next attempt.
func (j *job) attempt(id core.RunID) {
	j.rc.Run, j.ref = id, journal.Ref{Org: j.rc.Org, Run: id}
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

func (j *job) row() runstate.RunRow {
	row, ok := j.r.db.Run(j.rc.Org, j.rc.Run)
	if !ok {
		panic("the run is gone")
	}
	return row
}

func (j *job) order() runstate.OrderRow {
	return must(j.r.db.Connect(core.NewRuntime()).Order(context.Background(), j.rc.Org, j.rc.Order))
}

func (j *job) is(s core.RunState) func() bool { return func() bool { return j.row().State == s } }

// resume gives the parked run a place again.
func (j *job) resume() {
	check(j.r.db.ResumeRun(j.rc.Org, j.rc.Run, j.rc.Handle))
	j.wakeResumed()
}

// goOn is the answer "go on" of a person about a run that was taken over too often.
func (j *job) goOn() {
	check(j.r.db.GoOn(j.rc.Org, j.rc.Run, j.rc.Handle))
	j.wakeResumed()
}

func (j *job) wakeResumed() {
	for _, m := range j.r.copies {
		if !j.r.w.Killed(m.name) {
			m.e.Wake(j.rc.Org, j.rc.Run, core.ShardOf(j.rc.Run, shards), engine.WakeResume)
		}
	}
}

// send stores a signal for the run and counts it, as the platform does. A sweep finds it.
func (j *job) send(kind uint8, id byte, text string) {
	var body []byte
	if text != "" {
		body = must(journal.SealSignal(j.r.sealer(), j.ref, []byte(text)))
	}
	check(j.r.kept.Put(context.Background(), j.ref, journal.Signal{ID: [16]byte{id}, Kind: kind, Body: body}))
	must(j.r.db.NoteSignal(j.rc.Org, j.rc.Run))
}

// sealer opens the journals for the test. It has no part in the schedule.
func (r *rig) sealer() journal.Sealer {
	rt := core.NewRuntime()
	return journal.NewSealer(rt, r.host.KeyRing.Connect(rt))
}

func (j *job) entries() []journal.Entry {
	accepted, _, err := journal.Load(context.Background(), j.r.kept, j.r.sealer(), j.ref)
	if err != nil {
		j.r.t.Errorf("the journal of the run: %v", err)
	}
	return accepted
}

// stored returns the entries as the store has them, also when they do not form one chain.
func (j *job) stored() (all []journal.Entry) {
	check(j.r.kept.Read(context.Background(), j.ref, journal.Pos{}, func(e journal.Entry) error {
		all = append(all, e)
		return nil
	}))
	return all
}

// kinds returns the kinds of the entries in order.
func (j *job) kinds() string {
	var out []string
	for _, e := range j.entries() {
		out = append(out, e.Kind.String())
	}
	return strings.Join(out, " ")
}

// record returns the packed record of the run as text, or nothing.
func (j *job) record() string {
	r, err := j.r.host.Objects.Connect(core.NewRuntime()).Get(context.Background(), j.rc.Org, RecordKey(j.ref))
	if err != nil {
		return ""
	}
	defer r.Close()
	return string(must(io.ReadAll(journal.NewRecordReader(r))))
}

// recorded returns the kinds of the entries that the packed record of the run holds.
func (j *job) recorded() string {
	var out []string
	if text := j.record(); text != "" {
		check(journal.Unpack(context.Background(), j.r.sealer(), j.ref, strings.NewReader(text), func(e journal.Entry) error {
			out = append(out, e.Kind.String())
			return nil
		}))
	}
	return strings.Join(out, " ")
}

// unread returns the lines of the object beside the record, or none.
func (j *job) unread() []string {
	r, err := j.r.host.Objects.Connect(core.NewRuntime()).Get(context.Background(), j.rc.Org, UnreadableKey(j.ref))
	if err != nil {
		return nil
	}
	defer r.Close()
	return strings.Split(strings.TrimSpace(string(must(io.ReadAll(r)))), "\n")
}

// listed reports whether the sweeper may drop the journal of the run.
func (j *job) listed() bool {
	found := false
	check(j.r.kept.Closed(context.Background(), j.r.w.Runtime("host").Now().Add(time.Hour), func(ref journal.Ref) error {
		found = found || ref == j.ref
		return nil
	}))
	return found
}

// held returns the lengths of the stretches in which the run had its place. It fails the test while one is open.
func (j *job) held() []time.Duration {
	var out []time.Duration
	for _, iv := range j.r.db.Intervals(j.rc.Org, j.rc.Run) {
		if iv.Open() {
			j.r.t.Errorf("the run still holds its place")
		}
		out = append(out, iv.Held())
	}
	return out
}

// ended fails the test when the run and its order did not end this way.
func (j *job) ended(o core.Outcome, s core.OrderState, kinds string) {
	j.r.t.Helper()
	if row := j.row(); row.State != core.RunEnded || row.Outcome != o {
		j.r.t.Errorf("the run is %s with the outcome %s, want %s", row.State, row.Outcome, o)
	}
	if order := j.order(); order.State != s {
		j.r.t.Errorf("the order is %s, want %s", order.State, s)
	}
	if got := j.kinds(); kinds != "" && got != kinds {
		j.r.t.Errorf("the journal is %s, want %s", got, kinds)
	}
	j.held()
}

func sets() fake.Tool { return tool("set", core.EffectRepeatableWithKey) }

// asks returns a changing tool that needs the yes of a person.
func asks() fake.Tool {
	t := tool("setprice", core.EffectRepeatableWithKey)
	t.AskPerson = true
	return t
}

func tool(name string, effect core.EffectKind) fake.Tool {
	return fake.Tool{
		Def: port.ToolDef{
			Name: name, Description: "The tool " + name,
			Schema: []byte(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
		},
		Effect: effect, Scope: core.ScopeInside, Core: true, Target: "id",
	}
}

func arguments(id string) string { return fmt.Sprintf(`{"id":%q}`, id) }

func digest(name, id string) core.Digest { return core.DigestOf(name, []byte(arguments(id))) }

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

// proved, missing and later are answers of the check.
func proved(kind core.ProofKind, id string) port.ProofResult {
	return port.ProofResult{State: port.ProofProved, Evidence: port.Evidence{Kind: kind, ID: id, Digest: [32]byte{1, 2}}}
}

func missing(points ...string) port.ProofResult {
	return port.ProofResult{State: port.ProofMissing, Points: points}
}

func later(kind core.ProofKind, deadline time.Time) port.ProofResult {
	return port.ProofResult{State: port.ProofLater, Later: kind, Deadline: deadline}
}
