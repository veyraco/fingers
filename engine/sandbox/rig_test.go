package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	statemem "github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/sim/kernel"
)

func must[T any](v T, err error) T {
	check(err)
	return v
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

// noted is a run store whose change rows are those of the test: the sessions on the bench have no toolcall that plans them.
type noted struct {
	runstate.Store
	settled map[core.ToolKey]string // the state and the result that the sessions wrote
	open    []runstate.ChangeRow    // what ChangesOfOrder says
	fails   int                     // how often SettleChange still fails
}

func (n *noted) SettleChange(_ context.Context, _ core.Fence, _ core.OrgID, key core.ToolKey, st core.ChangeState, ref string) error {
	if n.fails > 0 {
		n.fails--
		return errors.New("the run store has no answer")
	}
	n.settled[key] = fmt.Sprint(st, " ", ref)
	return nil
}

func (n *noted) ChangesOfOrder(context.Context, core.OrgID, core.OrderID) ([]runstate.ChangeRow, error) {
	return n.open, nil
}

// watched is a sandbox broker that notes what it did, and that can be told to fail or to take its time.
type watched struct {
	port.SandboxBroker
	rt     core.Runtime
	log    []string
	fails  map[string]int                 // how often each method still fails before it does anything; -1 is always
	takes  map[string]time.Duration       // how long each method takes before it does anything
	hangs  string                         // once this tool has run no method gives an answer any more
	before func(sb port.SandboxRef) error // looked at in front of every command
	execs  func(context.Context) error    // called in front of every command; an error is the command's
	binds  func()                         // called in front of every Bind
	broken error
	drops  time.Duration // the stream of the next command breaks after this long, and the command goes on
	stays  bool          // every sandbox that is bound stays, though the run may start again
}

func (w *watched) did(what string) { w.log = append(w.log, what) }

// forEver is longer than any test.
const forEver = 1000 * time.Hour

// begin lets a call take its time and fail. A broker that hangs gives up with its caller, as every client does.
func (w *watched) begin(ctx context.Context, what string) error {
	for until := w.rt.Steady() + w.takes[what]; w.rt.Steady() < until; {
		w.rt.Sleep(min(until-w.rt.Steady(), 250*time.Millisecond))
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	n := w.fails[what]
	if n == 0 {
		return nil
	}
	if n > 0 {
		w.fails[what]--
	}
	return fmt.Errorf("%s has no answer", what)
}

func (w *watched) Find(ctx context.Context, rc port.RunContext) (port.SandboxState, error) {
	if err := w.begin(ctx, "find"); err != nil {
		return port.SandboxState{}, err
	}
	state, err := w.SandboxBroker.Find(ctx, rc)
	if err == nil {
		w.did("find")
	}
	return state, err
}

// MayGiveSpare passes on what the broker behind says.
func (w *watched) MayGiveSpare() bool {
	b, ok := w.SandboxBroker.(port.SpareSandboxBroker)
	return ok && b.MayGiveSpare()
}

func (w *watched) Bind(ctx context.Context, rc port.RunContext, from string, may bool) (port.SandboxRef, error) {
	if err := w.begin(ctx, "bind"); err != nil {
		return port.SandboxRef{}, err
	}
	if w.binds != nil {
		w.binds()
	}
	ref, err := w.SandboxBroker.Bind(ctx, rc, from, may && !w.stays)
	if err == nil {
		w.did("bind")
	}
	return ref, err
}

func (w *watched) Exec(ctx context.Context, sb port.SandboxRef, key core.ToolKey, p port.ToolPlan) (port.ToolResult, error) {
	if err := w.begin(ctx, "exec"); err != nil {
		return port.ToolResult{}, err
	}
	if w.before != nil && w.broken == nil {
		w.broken = w.before(sb)
	}
	if w.execs != nil {
		if err := w.execs(ctx); err != nil {
			return port.ToolResult{}, err
		}
	}
	w.did(p.Tool)
	if d := w.drops; d > 0 {
		w.drops = 0
		_ = bounded(w.rt, ctx, d, func(ctx context.Context) error {
			_, err := w.SandboxBroker.Exec(ctx, sb, key, p)
			return err
		})
		return port.ToolResult{}, errors.New("the stream broke")
	}
	result, err := w.SandboxBroker.Exec(ctx, sb, key, p)
	if p.Tool == w.hangs {
		w.hang()
	}
	return result, err
}

func (w *watched) hang() {
	for _, what := range []string{"find", "bind", "exec", "save", "save all", "flags", "release"} {
		w.takes[what] = forEver
	}
}

func (w *watched) Save(ctx context.Context, sb port.SandboxRef, all bool, position uint64) (string, error) {
	what := "save"
	if all {
		what = "save all"
	}
	if err := w.begin(ctx, what); err != nil {
		return "", err
	}
	name, err := w.SandboxBroker.Save(ctx, sb, all, position)
	if err == nil {
		w.did(what)
	}
	return name, err
}

func (w *watched) SetFlags(ctx context.Context, sb port.SandboxRef, private bool, hosts []string) error {
	if err := w.begin(ctx, "flags"); err != nil {
		return err
	}
	err := w.SandboxBroker.SetFlags(ctx, sb, private, hosts)
	if err == nil {
		w.did("flags")
	}
	return err
}

func (w *watched) Release(ctx context.Context, sb port.SandboxRef) (int32, error) {
	if err := w.begin(ctx, "release"); err != nil {
		return 0, err
	}
	seconds, err := w.SandboxBroker.Release(ctx, sb)
	if err == nil {
		w.did("release")
	}
	return seconds, err
}

// placed takes an order in and gives it a place. longest is the held time of the run in seconds.
func placed(host *fake.Host, ids *core.IDSource, db *statemem.Database, longest int32) port.RunContext {
	org := core.OrgID{1}
	m := must(host.Definitions.Manifest(org, fake.AgentGardener, fake.JobTidy, fake.ModelOpenAI()))
	rc := must(host.Run(ids, org, m))
	check(db.AddOrder(runstate.OrderRow{
		Org: rc.Org, ID: rc.Order, Kind: rc.OrderKind, RunKind: rc.Kind, Priority: rc.Priority, AgentInstallation: rc.Installation,
		TaskID: rc.Task, StartedBy: rc.StartedBy, PrincipalRef: rc.Principal, ProofKind: core.ProofOutsideEvent,
		CapActiveSeconds: 7200, LongestRunSeconds: longest, AttemptsAllowed: 2, State: core.OrderQueued, DoneCheck: "done",
	}))
	check(db.PlaceRun(runstate.RunRow{
		Org: rc.Org, ID: rc.Run, Order: rc.Order, Loop: rc.Loop, Manifest: must(json.Marshal(m.Doc)), ManifestHash: m.Hash, JobHandle: rc.Handle,
	}))
	return rc
}

// bench is the sessions of one copy without an engine around them.
type bench struct {
	t      *testing.T
	w      *kernel.World
	rt     core.Runtime
	host   *fake.Host
	ports  fake.Ports
	ids    *core.IDSource
	db     *statemem.Database
	state  runstate.Store
	rows   *noted
	broker *watched
	fence  core.Fence
	lost   bool // the copy does not hold the shard any more
	unsure bool // the copy cannot prove its lease
	s      *Sessions
}

// Valid and Fence implement engine.LeaseView.
func (b *bench) Valid() bool { return !b.unsure }

func (b *bench) Fence(core.RunShard) (core.Fence, bool) { return b.fence, !b.lost }

// onBench plays one task of an engine copy with a few seeds.
func onBench(t *testing.T, play func(b *bench)) {
	t.Helper()
	for seed := uint64(1); seed <= 5; seed++ {
		w := kernel.New(seed)
		b := &bench{t: t, w: w, rt: w.Runtime("copy")}
		b.db = statemem.New(w.Runtime("store"), 1)
		b.host = must(fake.NewHost(w.Runtime("host"), must(fake.NewScripted(nil))))
		b.ids, b.ports, b.state = core.NewIDs(w.Runtime("host")), b.host.Connect(b.rt), b.db.Connect(b.rt)
		b.rows = &noted{Store: b.state, settled: map[core.ToolKey]string{}}
		b.state = b.rows
		b.broker = &watched{SandboxBroker: b.ports.Sandbox, rt: b.rt, fails: map[string]int{}, takes: map[string]time.Duration{}}
		b.s = New(Deps{RT: b.rt, Broker: b.broker, State: b.state, Lease: b})
		done := false
		b.rt.Go("test", func() {
			ctx := context.Background()
			_, _, err := b.state.RenewLease(ctx, runstate.LeaseInput{Copy: core.CopyID{1}, Address: "copy", Zone: "zone-1", Length: 24 * time.Hour})
			check(err)
			grant := must(b.state.ClaimShards(ctx, core.CopyID{1}, 1))[0]
			b.fence = core.Fence{Shard: grant.Shard, Copy: core.CopyID{1}, Epoch: grant.Epoch}
			play(b)
			done = true
		})
		w.Check("the broker is asked in the right order", func() error { return b.broker.broken })
		w.Check("nothing panics", func() error {
			if b.s.stats.Panics > 0 {
				return fmt.Errorf("a panic: %s", b.s.stats.LastPanic)
			}
			return nil
		})
		if err := w.Run(3 * time.Hour); err != nil {
			t.Fatal(err)
		}
		if !done {
			t.Errorf("the task waits for something that never happens")
		}
		if t.Failed() {
			t.Fatalf("this was seed %d; the broker did %q", seed, b.broker.log)
		}
	}
}

// working is a run as the sessions see it.
type working struct {
	engine.Run // what the sessions do not use is nil

	b      *bench
	rc     port.RunContext
	fence  core.Fence
	row    runstate.RunRow
	left   time.Duration
	turn   core.Turn
	told   []string
	away   bool // the run is not run here, as one that recovery holds: it has no conversation
	unsent bool // its commands of older epochs were only planned when it parked
}

func (r *working) Context() port.RunContext { return r.rc }
func (r *working) Fence() core.Fence        { return r.fence }
func (r *working) Row() runstate.RunRow     { return r.row }
func (r *working) Left() time.Duration      { return r.left }

func (r *working) Earlier() runstate.EarlierChanges { return runstate.EarlierChanges{} }

func (r *working) SentBefore(core.ToolKey) bool { return !r.unsent }

func (r *working) Pieces() *prompt.Pieces {
	if r.away {
		return nil
	}
	return &prompt.Pieces{} // the sessions only look whether there is one
}

func (r *working) Inject(b dialect.Block) error {
	r.told = append(r.told, string(b.Text))
	return nil
}

func (b *bench) run() *working {
	rc := placed(b.host, b.ids, b.db, 7200)
	row := must(b.state.BeginRun(context.Background(), b.fence, rc.Org, rc.Run))
	return &working{b: b, rc: rc, fence: b.fence, row: row, left: 2 * time.Hour}
}

// call makes one call in a turn of its own.
func (r *working) call(ctx context.Context, tool, arguments string) (port.ToolResult, error) {
	r.turn++
	return r.send(ctx, r.key(), tool, arguments)
}

// key is the key of the call of the turn that the run is in.
func (r *working) key() core.ToolKey {
	return core.ToolKey{Org: r.rc.Org, Run: r.rc.Run, Epoch: r.fence.Epoch, Turn: r.turn, Call: 1}
}

// send makes a call under a key, also under that of an older holder.
func (r *working) send(ctx context.Context, key core.ToolKey, tool, arguments string) (port.ToolResult, error) {
	p := must(r.b.ports.Tools.Plan(context.Background(), r.rc, port.ToolCall{
		Number: 1, ProviderID: "call_1", Tool: tool, Arguments: []byte(arguments), Origin: port.OriginEngineLoop,
	}))
	return r.b.s.Exec(ctx, r, p, key)
}

// gives makes a call and wants a text from it.
func (r *working) gives(want, tool, arguments string) {
	r.b.t.Helper()
	got, err := r.call(context.Background(), tool, arguments)
	if err != nil || string(got.Body) != want {
		r.b.t.Errorf("%s %s gives %q and the error %v, want %q", tool, arguments, got.Body, err, want)
	}
}

func (r *working) write(path, content string) {
	r.b.t.Helper()
	r.gives("ok", "write", fmt.Sprintf(`{"path":%q,"content":%q}`, path, content))
}

func (r *working) reads(path, want string) {
	r.b.t.Helper()
	r.gives(want, "read", fmt.Sprintf(`{"path":%q}`, path))
}

func (r *working) endTurn() { check(r.b.s.EndOfTurn(context.Background(), r)) }
func (r *working) release() { must(r.b.s.Release(context.Background(), r)) }

// saved returns the name of the newest saved files of the run.
func (r *working) saved() string {
	b := r.b.s.known(r)
	if b == nil {
		return r.row.CheckpointRef
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checkpoint
}

func (r *working) boxes() []fake.SandboxState { return r.b.host.Sandboxes.Of(r.rc.Run) }

// noted returns the seconds of sandboxes that the run store knows of.
func (r *working) noted() (seconds int64) {
	for _, held := range r.b.db.Intervals(r.rc.Org, r.rc.Run) {
		seconds += held.SandboxSeconds
	}
	return seconds
}

// has fails the test when the run did not have this many sandboxes, the last one of them open or given back.
func (r *working) has(n int, open bool) {
	r.b.t.Helper()
	all := r.boxes()
	if len(all) != n || n > 0 && (all[n-1].Open != open || !open && !all[n-1].Released) {
		r.b.t.Errorf("the run had %d sandboxes, want %d: %+v", len(all), n, all)
	}
}

// did returns how often the broker did something.
func (b *bench) did(what string) int {
	n := 0
	for _, line := range b.broker.log {
		if line == what {
			n++
		}
	}
	return n
}

// slow makes every call with this word in its arguments take a time.
func slow(host *fake.Host, word string, takes time.Duration) {
	host.Sandboxes.Use(nil, func(p port.ToolPlan) time.Duration {
		if slices.Contains(words(p.Canonical), word) {
			return takes
		}
		return 0
	})
}

func words(arguments []byte) []string {
	var in map[string]string
	check(json.Unmarshal(arguments, &in))
	var out []string
	for _, text := range in {
		out = append(out, text)
	}
	return out
}
