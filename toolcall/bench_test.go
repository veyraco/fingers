package toolcall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
)

// stub is one tool of a bench.
type stub struct {
	schema  string
	effect  core.EffectKind // EffectReads when it is zero
	outside bool
	target  string // the argument that names what a call changes
	ask     bool
	holds   bool // the host holds its calls
	sandbox bool
	money   core.Money
	takes   time.Duration
	max     int
	do      func(args string) (port.ToolResult, error) // "ok" when it is nil
}

// bench is a run with stubs for everything around package toolcall. Its log has what happened, in order. The simulator
// runs one task at a time, so nothing here needs a lock.
type bench struct {
	t     *testing.T
	w     *kernel.World
	deps  Deps
	rc    port.RunContext
	fence core.Fence
	tools map[string]stub
	log   []string

	running, most int // reading calls at the same time

	stopAfter string // Stopped reports true once this is in the log
	refuse    map[string]string
	endRun    bool
	checkErr  map[string]error
	planErr   error // of PlanChanges
	settleErr error
	rows      map[core.ToolKey]runstate.ChangeRow // rows that are there already
	settled   map[core.ToolKey]core.ChangeState   // what SettleChange wrote
	refs      []string                            // the result references of SettleChange
	keys      []core.ToolKey                      // the keys under which calls were sent
	flags     []runstate.Flags                    // what came with the rows
	closed    func(key core.ToolKey) (port.CloseOutcome, error)

	tree     []runstate.TreePayment // what PaymentsOfTree says
	treeErr  error
	treeRead []string // what had happened before, for each read of the tree

	orders   map[core.OrderID]runstate.OrderRow // what Order says
	orderErr error
}

func newBench(t *testing.T, tools map[string]stub) *bench {
	b := &bench{
		t: t, w: kernel.New(1), tools: tools, refuse: map[string]string{}, checkErr: map[string]error{},
		rows: map[core.ToolKey]runstate.ChangeRow{}, settled: map[core.ToolKey]core.ChangeState{},
		rc: port.RunContext{Org: core.OrgID{1}, Run: core.RunID{2}, Order: core.OrderID{3}, RootOrder: core.OrderID{3}, Attempt: 2,
			Line: core.RunLine{{Order: core.OrderID{3}, Run: core.RunID{2}}}},
		fence: core.Fence{Copy: core.CopyID{4}, Epoch: 5},
	}
	b.deps = Deps{
		RT: b.w.Runtime("engine"), Tools: gateway{b}, State: store{b: b},
		WriteAnswer: func(_ context.Context, keyed []Planned) error {
			names := []string{"write"}
			for _, p := range keyed {
				names = append(names, p.Call.ProviderID)
			}
			b.deps.RT.Sleep(time.Second)
			b.note(strings.Join(names, " "))
			return nil
		},
		SandboxExec: func(ctx context.Context, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
			b.note("sandbox")
			return b.run(ctx, p, key)
		},
		Stopped: func() bool { return b.stopAfter != "" && slices.Contains(b.log, b.stopAfter) },
		Check: func(_ context.Context, p Planned) (string, bool, error) {
			b.note("check " + p.Call.ProviderID)
			return b.refuse[p.Call.ProviderID], b.endRun, b.checkErr[p.Call.ProviderID]
		},
	}
	return b
}

func (b *bench) note(what string) { b.log = append(b.log, what) }

// play runs f as a task of the engine.
func (b *bench) play(f func()) {
	b.t.Helper()
	done := false
	b.deps.RT.Go("test", func() { f(); done = true })
	if err := b.w.Run(time.Hour); err != nil {
		b.t.Fatal(err)
	}
	if !done {
		b.t.Fatal("the run waits for something that never happens; so far: " + b.trace())
	}
}

// run1 is one answer of a run.
func (b *bench) run1(earlier []runstate.ChangeRow, calls ...port.ToolCall) (out Outcome, err error) {
	b.t.Helper()
	b.play(func() { out, err = b.answer(earlier, calls...) })
	return out, err
}

func (b *bench) answer(earlier []runstate.ChangeRow, calls ...port.ToolCall) (Outcome, error) {
	return b.deps.Run(context.Background(), b.rc, b.fence, 1, calls, earlier)
}

func (b *bench) trace() string { return strings.Join(b.log, ", ") }

func (b *bench) count(prefix string) int {
	n := 0
	for _, line := range b.log {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

func (b *bench) wantTrace(want string) {
	b.t.Helper()
	if got := b.trace(); got != want {
		b.t.Errorf("what happened:\n  %s\nwant:\n  %s", got, want)
	}
}

// call returns call number n, with the id "c<n>".
func call(n int, tool, args string) port.ToolCall {
	return port.ToolCall{
		Number: uint16(n), ProviderID: fmt.Sprint("c", n), Tool: tool, Arguments: []byte(args), Origin: port.OriginEngineLoop,
	}
}

// bodies returns the results as "c1:text", with "!" for an error and "=" for a reused one.
func bodies(out Outcome) string {
	var all []string
	for _, r := range out.Results {
		mark := ""
		if r.Result.Status == port.ToolError {
			mark = "!"
		}
		if r.Reused {
			mark += "="
		}
		all = append(all, r.Call.ProviderID+":"+mark+string(r.Result.Body))
	}
	return strings.Join(all, " | ")
}

func wantOutcome(t *testing.T, out Outcome, err error, verdict Verdict, at int, results string) {
	t.Helper()
	if err != nil {
		t.Errorf("the error %v", err)
	}
	if out.Verdict != verdict || out.At != at {
		t.Errorf("the verdict %s at %d, want %s at %d", out.Verdict, out.At, verdict, at)
	}
	if got := bodies(out); got != results {
		t.Errorf("the results\n  %s\nwant\n  %s", got, results)
	}
}

type gateway struct{ b *bench }

func (g gateway) Catalogue(context.Context, port.ManifestRef) (port.ToolCatalogue, error) {
	out := port.ToolCatalogue{Limits: map[string]port.ToolLimit{}}
	for name, s := range g.b.tools {
		out.Limits[name] = port.ToolLimit{MaxResultBytes: 1 << 10}
		if s.schema != "" {
			out.Core = append(out.Core, port.ToolDef{Name: name, Schema: []byte(s.schema)})
		}
	}
	out.Run = port.ToolDef{Name: "tools__run", Schema: []byte(
		`{"type":"object","properties":{"name":{"type":"string"},"arguments":{"type":"object"}},"required":["name"]}`)}
	return out, nil
}

func (g gateway) Plan(_ context.Context, _ port.RunContext, c port.ToolCall) (port.ToolPlan, error) {
	g.b.note("plan " + c.ProviderID)
	s, ok := g.b.tools[c.Tool]
	if !ok {
		return port.ToolPlan{}, errors.New("no such tool")
	}
	p := port.ToolPlan{
		Tool: c.Tool, Effect: s.effect, Scope: core.ScopeInside, Canonical: c.Arguments, Digest: core.DigestOf(c.Tool, c.Arguments),
		Approval: port.ApprovalNone, Sandbox: s.sandbox, MaxBytes: s.max, Money: s.money,
	}
	if p.Effect == 0 {
		p.Effect = core.EffectReads
	}
	if s.outside {
		p.Scope = core.ScopeOutside
	}
	switch {
	case s.holds && s.ask:
		p.Approval = port.ApprovalHostHoldsAndAskPerson
	case s.holds:
		p.Approval = port.ApprovalHostHolds
	case s.ask:
		p.Approval = port.ApprovalAskPerson
	}
	if s.target != "" {
		var args map[string]any
		if err := json.Unmarshal(c.Arguments, &args); err != nil {
			return port.ToolPlan{}, err
		}
		p.Target = fmt.Sprint(args[s.target])
	}
	return p, nil
}

func (g gateway) Execute(ctx context.Context, _ port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	return g.b.run(ctx, p, key)
}

func (g gateway) CloseKey(_ context.Context, rc port.RunContext, _ string, key core.ToolKey) (port.CloseOutcome, error) {
	g.b.note(fmt.Sprint("close c", key.Call))
	if rc.Run != key.Run {
		return port.CloseOutcome{}, errors.New("the key is of another run")
	}
	return g.b.closed(key)
}

func (b *bench) run(ctx context.Context, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	s := b.tools[p.Tool]
	id := fmt.Sprint("c", key.Call)
	b.note("start " + id)
	b.keys = append(b.keys, key)
	b.running++
	b.most = max(b.most, b.running)
	b.deps.RT.Sleep(s.takes)
	b.running--
	b.note("end " + id)
	if err := ctx.Err(); err != nil {
		return port.ToolResult{}, err
	}
	if s.do != nil {
		return s.do(string(p.Canonical))
	}
	return ok("ok"), nil
}

func ok(text string) port.ToolResult {
	return port.ToolResult{Status: port.ToolOK, Body: []byte(text), Label: port.LabelInside}
}

// store has the four methods that package toolcall may use; any other one panics.
type store struct {
	runstate.Store
	b *bench
}

func (s store) PlanChanges(
	_ context.Context, _ core.Fence, _ core.OrgID, plans []runstate.ChangePlan, flags runstate.Flags,
) ([]runstate.PlanOutcome, error) {
	s.b.deps.RT.Sleep(2 * time.Second)
	s.b.flags = append(s.b.flags, flags)
	line := "rows"
	out := make([]runstate.PlanOutcome, len(plans))
	for i, p := range plans {
		if p.Sandbox != s.b.tools[p.Tool].sandbox {
			s.b.t.Errorf("the row of call %d says that it works in the sandbox: %v", p.Key.Call, p.Sandbox)
		}
		line += fmt.Sprint(" c", p.Key.Call)
		out[i] = runstate.PlanOutcome{Key: p.Key, Result: runstate.PlanWritten}
		if row, exists := s.b.rows[p.Key]; exists {
			out[i].Result, out[i].Row = runstate.PlanExists, row
		}
	}
	s.b.note(line)
	return out, s.b.planErr
}

func (s store) PaymentsOfTree(_ context.Context, org core.OrgID, root core.OrderID) ([]runstate.TreePayment, error) {
	if org != s.b.rc.Org || root != s.b.rc.RootOrder {
		s.b.t.Errorf("the tree of order %s of %s was read", root, org)
	}
	s.b.treeRead = append(s.b.treeRead, s.b.trace())
	return s.b.tree, s.b.treeErr
}

func (s store) Order(_ context.Context, org core.OrgID, id core.OrderID) (runstate.OrderRow, error) {
	if s.b.orderErr != nil {
		return runstate.OrderRow{}, s.b.orderErr
	}
	row, ok := s.b.orders[id]
	if !ok || org != s.b.rc.Org {
		return runstate.OrderRow{}, runstate.ErrNotFound
	}
	return row, nil
}

func (s store) SettleChange(_ context.Context, _ core.Fence, _ core.OrgID, key core.ToolKey, st core.ChangeState, ref string) error {
	s.b.note(fmt.Sprintf("settle c%d %s", key.Call, st))
	s.b.refs = append(s.b.refs, ref)
	if s.b.settleErr != nil {
		return s.b.settleErr
	}
	if from := s.b.state(key); from != st && !runstate.ChangeMayMove(from, st) {
		return fmt.Errorf("%w: a change goes from %s to %s", runstate.ErrState, from, st)
	}
	s.b.settled[key] = st
	return nil
}

// state is what the row of a key says now.
func (b *bench) state(key core.ToolKey) core.ChangeState {
	if st := b.settled[key]; st != 0 {
		return st
	}
	if row, exists := b.rows[key]; exists {
		return row.State
	}
	return core.ChangePlanned
}
