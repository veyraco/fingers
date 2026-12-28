package external

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/engine"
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
	"github.com/veyraco/fingers/toolcall"
)

const (
	shards    = 4
	orderText = "Tidy the records of the spring season."
)

// rig is one installation in the simulator: the stores, the fake host, the worker of the external loops on a machine of
// its own, and the engine copies.
type rig struct {
	t      *testing.T
	w      *kernel.World
	db     *statemem.Database
	kept   *journalmem.Store
	host   *fake.Host
	worker port.ExternalLoop // as every copy sees it
	fake   *fake.External    // the worker, when a script plays it
	ids    *core.IDSource
	org    core.OrgID
	config engine.Config
	times  Config
	copies []*member
	models port.ManifestRef

	approve []core.Digest   // the yeses that a resumed run gets
	resumed string          // a notice that a resumed run gets
	calls   engine.CallHook // what stands around the calls of the run, if anything
	box     *int            // counts what a sandbox carries out; without it there is no sandbox
	takes   takes           // what a copy takes runs over with; without it the recovery below does it
	next    func(core.RunID)
	closes  func(core.RunID) error // comes before the end of a run is written; its error keeps it from being written
	runs    []journal.Ref          // every attempt, in order
	stops   int                    // how often the worker was told to stop a loop
	asked   int                    // how often it was asked whether one runs
}

type member struct {
	name  string
	rt    core.Runtime
	e     *engine.Engine
	k     *shard.Keeper
	ports fake.Ports
}

type lease struct{ *shard.Keeper }

// play runs one scenario with several seeds.
func play(t *testing.T, seeds int, until time.Duration, tools []fake.Tool, build func(r *rig) (after func())) {
	t.Helper()
	for seed := 1; seed <= seeds; seed++ {
		w := kernel.New(uint64(seed))
		clock := w.Runtime("host")
		script, err := fake.NewScripted(fake.NewLimits())
		check(err)
		r := &rig{t: t, w: w, org: core.OrgID{1}, ids: core.NewIDs(clock)}
		r.db, r.kept = statemem.New(w.Runtime("store"), shards), journalmem.New(w.Runtime("store"))
		r.host = must(fake.NewHost(clock, script, tools...))
		check(r.host.Proofs.Set("done", proved()))
		r.newWorker("worker")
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

func must[T any](v T, err error) T {
	check(err)
	return v
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func proved() port.ProofResult {
	return port.ProofResult{State: port.ProofProved, Evidence: port.Evidence{Kind: core.ProofOutsideEvent, ID: "the records agree"}}
}

// newWorker puts a new machine in the place of the worker.
func (r *rig) newWorker(name string) {
	r.fake = fake.NewExternal(r.w.Runtime(name))
	r.fake.Serve(wire{r, r.w.Runtime(name)})
}

// add starts an engine copy.
func (r *rig) add(name string, id byte) *member {
	rt := r.w.Runtime(name)
	m := &member{name: name, rt: rt, ports: r.host.Connect(rt)}
	r.copies = append(r.copies, m)
	c, held := r.config, &lease{}
	c.Shards = 2 * shards
	families := map[string]dialect.Family{dialect.OpenAIChat: openaichat.Family{}}
	sealer := journal.NewSealer(rt, m.ports.KeyRing)
	var sandbox engine.SandboxSession
	if r.box != nil {
		sandbox = box{rt, r.box}
	}
	var over engine.Recovery = recovery{copy: core.CopyID{id}, state: r.db.Connect(rt), kept: r.kept, sealer: sealer, rt: rt}
	if r.takes != nil {
		over = r.takes(r, m, core.CopyID{id}, held, sealer)
	}
	m.e = engine.New(engine.Deps{
		RT: rt, Copy: core.CopyID{id}, Config: c, Lease: held, Journal: r.kept, Signals: r.kept, Sealer: sealer,
		State: r.db.Connect(rt), Prompt: prompt.New(m.ports.Definitions, m.ports.Tools, families, 1<<20), Families: families,
		Model: m.ports.Model, Tools: strict{m.ports.Tools}, Defs: m.ports.Definitions, Memory: m.ports.Memory, Objects: m.ports.Objects,
		Tokens: m.ports.Tokens, Access: m.ports.Access, Live: m.ports.Live, Steps: m.ports.Records, Updates: m.ports.Updates,
		Hooks: engine.Hooks{
			Lifecycle: life{r, m}, External: New(rt, seen{r, rt}, r.times),
			Calls: r.calls, Sandbox: sandbox, Recovery: over,
		},
		Orders: orders{},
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

type orders struct{}

func (orders) Message(context.Context, port.RunContext) ([]dialect.ContentPart, error) {
	return []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte(orderText)}}, nil
}

// strict is a gateway that knows whose loop makes a call. Every call here is one of an external loop.
type strict struct{ port.ToolGateway }

func (g strict) Plan(ctx context.Context, rc port.RunContext, call port.ToolCall) (port.ToolPlan, error) {
	if call.Origin != port.OriginSDKLoop || call.ExternalID == "" {
		return port.ToolPlan{}, fmt.Errorf("a call of an external loop has the origin %d and the id %q", call.Origin, call.ExternalID)
	}
	return g.ToolGateway.Plan(ctx, rc, call)
}

// seen is the worker as one copy sees it, whichever machine it is on.
type seen struct {
	r  *rig
	rt core.Runtime
}

func (s seen) at() port.ExternalLoop {
	if s.r.worker != nil {
		return s.r.worker
	}
	return s.r.fake.Connect(s.rt)
}

func (s seen) Start(ctx context.Context, rc port.RunContext, in port.ExternalStart) error {
	return s.at().Start(ctx, rc, in)
}

func (s seen) Stop(ctx context.Context, rc port.RunContext, id string) error {
	s.r.stops++
	return s.at().Stop(ctx, rc, id)
}

func (s seen) Running(ctx context.Context, rc port.RunContext) (string, error) {
	s.r.asked++
	return s.at().Running(ctx, rc)
}

// wire carries the requests of the worker to the copy that holds the run. rt is the runtime of the worker's machine.
type wire struct {
	r  *rig
	rt core.Runtime
}

var errNoAnswer = errors.New("no answer")

type said struct {
	v   any
	err error
}

// send asks one copy after the other. A copy that dies in the middle gives no answer. The one that knows the start as an old one
// holds the run.
func (w wire) send(ctx context.Context, fn func(e *engine.Engine) (any, error)) (any, error) {
	err := errNoAnswer
	for _, m := range w.r.copies {
		q := w.rt.NewQueue(1)
		m.rt.Go("rpc", func() {
			v, err := fn(m.e)
			q.Put(said{v, err})
		})
		for {
			if v, ok := q.Take(100 * time.Millisecond); ok {
				s := v.(said)
				if errors.Is(s.err, engine.ErrOldStart) {
					return nil, port.ErrOldStart
				}
				if s.err == nil {
					return s.v, nil
				}
				err = s.err
				break
			}
			if w.r.w.Killed(m.name) {
				break
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
	}
	return nil, err
}

func (w wire) call(ctx context.Context, rc port.RunContext, in engine.ExternalCall) (engine.ExternalResult, error) {
	v, err := w.send(ctx, func(e *engine.Engine) (any, error) { return e.ExternalToolCall(ctx, rc.Org, rc.Run, in) })
	if err != nil {
		return engine.ExternalResult{}, err
	}
	return v.(engine.ExternalResult), nil
}

// ToolCall implements fake.EngineDoor.
func (w wire) ToolCall(ctx context.Context, rc port.RunContext, start string, c port.ToolCall) (fake.ExternalReply, error) {
	r, err := w.call(ctx, rc, engine.ExternalCall{
		Origin: c.Origin, StartID: start, ID: c.ExternalID, Tool: c.Tool, Arguments: c.Arguments,
	})
	return fake.ExternalReply{Result: r.Result, Stop: r.Stop}, err
}

// Mirror implements fake.EngineDoor.
func (w wire) Mirror(ctx context.Context, rc port.RunContext, b fake.MirrorBatch) (uint64, error) {
	v, err := w.send(ctx, func(e *engine.Engine) (any, error) {
		return e.MirrorSession(ctx, rc.Org, rc.Run, engine.ExternalBatch{
			StartID: b.Start, Sequence: b.Sequence, Entries: b.Entries, DroppedBefore: b.DroppedBefore, OpenCallIDs: b.OpenCalls,
		})
	})
	if err != nil {
		return 0, err
	}
	return v.(uint64), nil
}

// End implements fake.EngineDoor.
func (w wire) End(ctx context.Context, rc port.RunContext, end fake.ExternalEnd) error {
	_, err := w.send(ctx, func(e *engine.Engine) (any, error) {
		return nil, e.EndExternalLoop(ctx, rc.Org, rc.Run, engine.ExternalOutcome{
			StartID: end.Start, Kind: uint8(end.Outcome), FinalText: end.FinalText, Turns: end.Turns,
		})
	})
	return err
}

func appendBody(r engine.Run, kind journal.Kind, m proto.Message) (journal.Pos, error) {
	plain, err := journal.EncodeBody(kind, m)
	if err != nil {
		return journal.Pos{}, err
	}
	return r.Append(kind, plain)
}

// life is a life cycle with a proof step. An attempt that fails is followed by another one, when the test has one.
type life struct {
	r *rig
	m *member
}

func (l life) Park(ctx context.Context, r engine.Run, why core.ParkReason, due time.Time, note string) error {
	var at journal.Pos
	if why != core.ParkJournalUnavailable {
		var err error
		if at, err = appendBody(r, journal.KindPark, &journalv1.Park{Reason: uint32(why), Note: note}); err != nil {
			return err
		}
	}
	rc := r.Context()
	return l.r.db.Connect(l.m.rt).Park(ctx, r.Fence(), runstate.ParkInput{
		Org: rc.Org, Run: rc.Run, Order: rc.Order, Reason: why, OrderState: core.OrderParked, DueAt: due,
		LastEpoch: at.Epoch, LastNumber: at.Number,
	})
}

// Settle settles nothing: no copy dies in these tests between the entry of a park or an end and its row.
func (life) Settle(context.Context, core.Fence, runstate.RunRow, []journal.Entry) (bool, error) {
	return false, nil
}

func (l life) Resume(_ context.Context, r engine.Run) error {
	r.Approve(l.r.approve...)
	if l.r.resumed == "" {
		return nil
	}
	return r.Inject(dialect.Block{Kind: dialect.BlockNotice, Text: []byte(l.r.resumed)})
}

func (l life) Finish(ctx context.Context, r engine.Run) (engine.Verdict, error) {
	proof, err := l.m.ports.Proof.Check(ctx, r.Context(), port.DoneRule{Name: "done", Kind: core.ProofOutsideEvent})
	if err != nil {
		return engine.Ended, err
	}
	if proof.State != port.ProofProved {
		return engine.Continue, r.Inject(dialect.Block{Kind: dialect.BlockNotice, Text: []byte("Not done yet: " + strings.Join(proof.Points, ", "))})
	}
	evidence := must(json.Marshal(map[string]any{"kind": proof.Evidence.Kind, "id": proof.Evidence.ID}))
	return engine.Ended, l.close(ctx, r, core.OutcomeFinished, core.OrderDone, evidence)
}

func (l life) Fail(ctx context.Context, r engine.Run, cause engine.Cause) (engine.Verdict, error) {
	switch {
	case cause.Kind == engine.CauseStop:
		return engine.Ended, l.close(ctx, r, core.OutcomeStopped, core.OrderNotFinished, nil)
	case cause.Kind == engine.CauseLimit:
		return engine.Ended, l.close(ctx, r, core.OutcomeLimit, core.OrderNotFinished, nil)
	case l.r.next == nil:
		l.r.t.Logf("the attempt failed: %v", cause.Err)
		return engine.Ended, l.close(ctx, r, core.OutcomeFailed, core.OrderNotFinished, nil)
	}
	if err := l.close(ctx, r, core.OutcomeFailed, core.OrderQueued, nil); err != nil {
		return engine.Ended, err
	}
	next := l.r.next
	l.r.next = nil
	id := core.RunID(must(l.r.ids.New()))
	next(id)
	l.r.placeRun(id, r.Context().Order)
	return engine.Ended, nil
}

func (l life) close(ctx context.Context, r engine.Run, o core.Outcome, order core.OrderState, evidence []byte) error {
	if l.r.closes != nil {
		if err := l.r.closes(r.Context().Run); err != nil {
			return err
		}
	}
	at, err := appendBody(r, journal.KindClose, &journalv1.Close{Outcome: uint32(o), Totals: r.Totals()})
	if err != nil {
		return err
	}
	rc := r.Context()
	_, err = l.r.db.Connect(l.m.rt).EndRun(ctx, r.Fence(), runstate.EndInput{
		Org: rc.Org, Run: rc.Run, Order: rc.Order, Outcome: o, OrderState: order, Evidence: evidence,
		LastEpoch: at.Epoch, LastNumber: at.Number,
	})
	return err
}

// gives is a hook that has a notice for the model after each call.
type gives struct{ notice string }

func (gives) Before(context.Context, engine.Run, toolcall.Planned) (*engine.Refusal, error) {
	return nil, nil
}

func (g gives) After(_ context.Context, r engine.Run, _ toolcall.Planned, result port.ToolResult) (port.ToolResult, error) {
	return result, r.Inject(dialect.Block{Kind: dialect.BlockNotice, Text: []byte(g.notice)})
}

// recovery takes runs over with what the engine shows to everybody.
type recovery struct {
	copy   core.CopyID
	state  runstate.Store
	kept   journal.Store
	sealer journal.Sealer
	rt     core.Runtime
}

func (v recovery) Adopt(ctx context.Context, e *engine.Engine, g runstate.ShardGrant, previous *runstate.Lease) error {
	rows, err := e.LeftOver(ctx, g.Shard)
	if err != nil {
		return err
	}
	fence := core.Fence{Shard: g.Shard, Copy: v.copy, Epoch: g.Epoch}
	for _, row := range rows {
		ref := journal.Ref{Org: row.Org, Run: row.ID}
		entries, last, err := journal.Load(ctx, v.kept, v.sealer, ref)
		if err != nil {
			return err
		}
		if previous != nil && previous.Copy != v.copy {
			ended := previous.RenewedAt
			if n := len(entries); n > 0 && entries[n-1].At.After(ended) {
				ended = entries[n-1].At
			}
			if err := v.state.CrashInterval(ctx, fence, runstate.CrashInput{Org: row.Org, Run: row.ID, DeadCopy: previous.Copy, EndedAt: ended}); err != nil {
				return err
			}
		}
		if len(entries) > 0 && last.Epoch != g.Epoch {
			at := journal.Pos{Epoch: g.Epoch, Number: last.Number + 1}
			plain := must(journal.EncodeBody(journal.KindOpen, &journalv1.Open{
				CopyId: v.copy[:], Reason: journalv1.OpenReason_OPEN_REASON_TAKEOVER, Attempt: uint32(row.Attempt), ManifestHash: row.ManifestHash[:],
				LastAccepted: &journalv1.Position{Epoch: uint32(last.Epoch), Number: uint32(last.Number)},
			}))
			body, err := v.sealer.Seal(row.Org, ref, at, journal.KindOpen, plain)
			if err != nil {
				return err
			}
			if err := v.kept.Append(ctx, ref, journal.Entry{Pos: at, Kind: journal.KindOpen, At: v.rt.Now(), Body: body}); err != nil {
				return err
			}
			if entries, last, err = journal.Load(ctx, v.kept, v.sealer, ref); err != nil {
				return err
			}
		}
		if err := e.TakeOver(engine.Taken{Row: row, Entries: entries, Last: last}); err != nil {
			return err
		}
	}
	return nil
}

// place takes an order in and gives it a place. script is what the loop of its first attempt does.
func (r *rig) place(script ...fake.ExternalTurn) port.RunContext {
	r.models = must(r.host.Definitions.Manifest(r.org, fake.AgentGardener, fake.JobTidy, fake.ModelOpenAI()))
	rc := must(r.host.Run(r.ids, r.org, r.models))
	rc.Loop = core.LoopSDK
	check(r.db.AddOrder(runstate.OrderRow{
		Org: rc.Org, ID: rc.Order, Kind: rc.OrderKind, RunKind: rc.Kind, Priority: rc.Priority, AgentInstallation: rc.Installation,
		TaskID: rc.Task, StartedBy: rc.StartedBy, PrincipalRef: rc.Principal, ProofKind: core.ProofOutsideEvent,
		CapActiveSeconds: 7200, LongestRunSeconds: 7200, AttemptsAllowed: 2, State: core.OrderQueued,
	}))
	r.fake.Script(rc.Run, script...)
	r.placeRun(rc.Run, rc.Order)
	return rc
}

func (r *rig) placeRun(run core.RunID, order core.OrderID) {
	r.runs = append(r.runs, journal.Ref{Org: r.org, Run: run})
	check(r.db.PlaceRun(runstate.RunRow{
		Org: r.org, ID: run, Order: order, Loop: core.LoopSDK, Manifest: must(json.Marshal(r.models.Doc)), ManifestHash: r.models.Hash,
		JobHandle: []byte("handle"),
	}))
}

func (r *rig) sealer() journal.Sealer {
	rt := core.NewRuntime()
	return journal.NewSealer(rt, r.host.KeyRing.Connect(rt))
}

// signal stores a stop or a message for the run; a sweep finds it.
func (r *rig) signal(ref journal.Ref, kind uint8, text string) {
	body := []byte(nil)
	if text != "" {
		body = must(journal.SealSignal(r.sealer(), ref, []byte(text)))
	}
	check(r.kept.Put(context.Background(), ref, journal.Signal{ID: [16]byte{kind}, Kind: kind, Body: body}))
	must(r.db.NoteSignal(ref.Org, ref.Run))
}

// bodies returns the accepted entries of a run, decoded.
func (r *rig) bodies(ref journal.Ref) []any {
	r.t.Helper()
	entries, _, err := journal.Load(context.Background(), r.kept, r.sealer(), ref)
	if err != nil {
		r.t.Fatalf("the journal: %v", err)
	}
	var out []any
	for _, e := range entries {
		out = append(out, must(journal.DecodeBody(e.Kind, e.Body)))
	}
	return out
}

// mirrored returns the session entries of a run, and fails the test when a batch is missing, twice or out of order.
func (r *rig) mirrored(ref journal.Ref) [][]byte {
	r.t.Helper()
	var out [][]byte
	next := uint64(1)
	for _, b := range r.bodies(ref) {
		if m, ok := b.(*journalv1.SdkEntries); ok {
			if m.GetSequence() != next {
				r.t.Errorf("batch %d stands where batch %d belongs", m.GetSequence(), next)
			}
			next = m.GetSequence() + 1
			out = append(out, m.GetEntries()...)
		}
	}
	return out
}

// notices returns the notices that the journal of a run has.
func (r *rig) notices(ref journal.Ref) []string {
	r.t.Helper()
	var out []string
	for _, b := range r.bodies(ref) {
		if m, ok := b.(interface{ GetNotices() []*journalv1.Notice }); ok {
			for _, n := range m.GetNotices() {
				out = append(out, string(n.GetText()))
			}
		}
	}
	return out
}

// answers returns how many calls each answer entry of a run has; the last words of a loop have none.
func (r *rig) answers(ref journal.Ref) []int {
	r.t.Helper()
	var out []int
	for _, b := range r.bodies(ref) {
		if m, ok := b.(*journalv1.Answer); ok {
			n := 0
			for _, p := range m.GetParts() {
				if p.GetToolCall() != nil {
					n++
				}
			}
			out = append(out, n)
		}
	}
	return out
}

func (r *rig) ended(ref journal.Ref, o core.Outcome) {
	r.t.Helper()
	row, ok := r.db.Run(ref.Org, ref.Run)
	if !ok || row.State != core.RunEnded || row.Outcome != o {
		r.t.Errorf("run %d of %d is %s with the outcome %s, want %s", r.number(ref), len(r.runs), row.State, row.Outcome, o)
	}
}

func (r *rig) number(ref journal.Ref) int {
	for i, have := range r.runs {
		if have == ref {
			return i + 1
		}
	}
	return 0
}

// changedOnce fails the test when not exactly these targets were changed, each once.
func (r *rig) changedOnce(targets ...string) {
	r.t.Helper()
	got := map[string]int{}
	for _, c := range r.host.Owner.Changes() {
		got[c.Target]++
	}
	for _, target := range targets {
		if got[target] != 1 {
			r.t.Errorf("%s was changed %d times", target, got[target])
		}
	}
	if len(got) != len(targets) {
		r.t.Errorf("the changes are %v, want one of each of %v", got, targets)
	}
}

// tool returns a tool of the core set that takes an id.
func tool(name string, effect core.EffectKind, takes time.Duration) fake.Tool {
	return fake.Tool{
		Def: port.ToolDef{
			Name: name, Description: "The tool " + name,
			Schema: []byte(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
		},
		Effect: effect, Scope: core.ScopeInside, Core: true, Target: "id", Takes: takes,
	}
}

func tools() []fake.Tool {
	return []fake.Tool{
		tool("look", core.EffectReads, 300*time.Millisecond), tool("set", core.EffectRepeatableWithKey, 400*time.Millisecond),
	}
}

func arguments(id string) string { return fmt.Sprintf(`{"id":%q}`, id) }

// turn returns a turn of the script. A call is "tool>id"; its external id is prefix, tool and id.
func turn(prefix string, calls ...string) fake.ExternalTurn {
	out := fake.ExternalTurn{Text: "I go on.", Takes: time.Second}
	for _, c := range calls {
		name, id, _ := strings.Cut(c, ">")
		out.Calls = append(out.Calls, fake.ExternalCall{ID: prefix + c, Tool: name, Arguments: arguments(id)})
	}
	return out
}

func done() fake.ExternalTurn {
	return fake.ExternalTurn{Text: "All records agree.", Takes: time.Second}
}

// later runs fn at a time of the scenario.
func (r *rig) later(at time.Duration, fn func()) {
	rt := r.w.Runtime("test")
	rt.Go("later", func() {
		rt.Sleep(at)
		fn()
	})
}

// ten is a loop of ten tool calls, five of which change something.
func ten(prefix string) []fake.ExternalTurn {
	var out []fake.ExternalTurn
	for i := range 5 {
		out = append(out, turn(prefix, fmt.Sprintf("look>%d", i)), turn(prefix, fmt.Sprintf("set>%d", i)))
	}
	return append(out, done())
}

func targets() []string { return []string{"0", "1", "2", "3", "4"} }

// hand is a worker that the test plays itself. What it sends is of the last start.
type hand struct {
	wire
	starts []port.ExternalStart
	runs   bool
	lost   int // so many starts do not reach the worker
	deaf   int // so many stops do not reach it
	mute   int // so many times it does not say whether a loop runs
}

func (r *rig) hand() *hand {
	h := &hand{wire: wire{r, r.w.Runtime("worker")}}
	r.worker = h
	return h
}

// id returns the id of the last start.
func (h *hand) id() string {
	if len(h.starts) == 0 {
		return ""
	}
	return h.starts[len(h.starts)-1].ID
}

func (h *hand) Start(_ context.Context, _ port.RunContext, in port.ExternalStart) error {
	switch {
	case h.lost > 0:
		h.lost--
		return errNoAnswer
	case h.runs && in.ID == h.id():
		return nil
	case !port.LaterStart(in.ID, h.id()):
		return port.ErrOldStart
	}
	h.starts, h.runs = append(h.starts, in), true
	return nil
}

func (h *hand) Stop(_ context.Context, _ port.RunContext, id string) error {
	if h.deaf > 0 {
		h.deaf--
		return errNoAnswer
	}
	h.runs = h.runs && id != h.id()
	return nil
}

func (h *hand) Running(context.Context, port.RunContext) (string, error) {
	switch {
	case h.mute > 0:
		h.mute--
		return "", errNoAnswer
	case h.runs:
		return h.id(), nil
	}
	return "", nil
}

// ask sends one call; its id is its text.
func (h *hand) ask(rc port.RunContext, c string) (engine.ExternalResult, error) {
	name, id, _ := strings.Cut(c, ">")
	return h.call(context.Background(), rc, engine.ExternalCall{
		Origin: port.OriginSDKLoop, StartID: h.id(), ID: c, Tool: name, Arguments: []byte(arguments(id)),
	})
}

// sends sends a call that may get no answer.
func (h *hand) sends(rc port.RunContext, c string) { _, _ = h.ask(rc, c) }

// asks sends calls at the same moment and returns their answers in order.
func (h *hand) asks(rc port.RunContext, calls ...string) []engine.ExternalResult {
	answers := h.rt.NewQueue(len(calls))
	out := make([]engine.ExternalResult, len(calls))
	for i, c := range calls {
		h.rt.Go("call", func() {
			r, err := h.ask(rc, c)
			out[i] = r
			answers.Put(cmp.Or(err, errors.New("")))
		})
	}
	for range calls {
		if v, _ := answers.Take(-1); v.(error).Error() != "" {
			h.r.t.Errorf("a call got the answer %v", v)
		}
	}
	return out
}

func (h *hand) mirrors(rc port.RunContext, sequence uint64, dropped bool, entries ...string) (uint64, error) {
	b := fake.MirrorBatch{Start: h.id(), Sequence: sequence, DroppedBefore: dropped}
	for _, e := range entries {
		b.Entries = append(b.Entries, []byte(e))
	}
	return h.Mirror(context.Background(), rc, b)
}

// ends reports the end of the last start. Its loop runs until the report is answered, and the next one may run by then.
func (h *hand) ends(rc port.RunContext, outcome fake.ExternalOutcome, text string) {
	id := h.id()
	if err := h.End(context.Background(), rc, fake.ExternalEnd{Start: id, Outcome: outcome, FinalText: text}); err != nil {
		h.r.t.Errorf("the report of the end: %v", err)
	}
	h.runs = h.runs && h.id() != id
}
