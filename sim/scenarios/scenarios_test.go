package scenarios

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/shard"
	"github.com/veyraco/fingers/sim/kernel"
)

// many is the number of seeds of a scenario. The race detector looks at the memory, and for that a part of them is enough.
func many() int {
	switch {
	case raceEnabled:
		return 40
	case testing.Short():
		return 200
	}
	return 2000
}

// Every scenario keeps every rule over 2,000 seeds (FG30, GT6, GT8 to GT11, GT19), and its seeds lead to what it is about.
func TestScenarios(t *testing.T) {
	for _, s := range situations() {
		t.Run(s.name, func(t *testing.T) {
			seeds, led := many(), newTally()
			report := kernel.Explore(s.scenario(setup{}, led), kernel.Seeds(1, seeds), 0)
			t.Log(report, led.of, led.top)
			if !report.OK() {
				t.Fatal(report.Failures[0])
			}
			if raceEnabled {
				return
			}
			for what, oneIn := range s.reaches {
				if led.of[what] < seeds/oneIn {
					t.Errorf("%q happened in %d of %d seeds, want one in %d at least", what, led.of[what], seeds, oneIn)
				}
			}
		})
	}
}

// planting is a fault that is planted under a scenario.
type planting struct {
	name string
	in   setup
	says string // one of the first failures has this text
	// event: the fault shows only when the event of the scenario happens. The same fault under calm breaks nothing.
	event bool
}

// plantings are the faults by scenario.
//
// Two faults show nothing in some scenarios, so they are not planted there. A copy that renews its lease late stops 3 s before the
// lease is over, and its calls end within that time: nobody has to ask the owner in leases, and no write is too late, until the
// store ends a lease too early. And in primary the old holder is dead, so it needs no fence.
func plantings() map[string][]planting {
	lies := planting{name: "an owner that forgets", event: true, in: setup{faults: faults{
		tools: func(g port.ToolGateway, _ core.Runtime) port.ToolGateway { return forgetful{g} },
	}}}
	noFence := planting{name: "no fence", event: true, in: setup{planted: true, crosses: true}}
	return map[string][]planting{
		"kill":    {lies},
		"freeze":  {noFence},
		"sleep":   {lies},
		"primary": {lies},
		"leases": {{name: "leases that end too early, and no fence", event: true, in: setup{planted: true, crosses: true, faults: faults{
			state: func(s runstate.Store) runstate.Store { return brief{s} },
		}}}},
		"journal-lost": {
			{name: "a store that hides earlier attempts", event: true, in: setup{faults: faults{
				state: func(s runstate.Store) runstate.Store { return hiding{s, map[core.OrderID]core.RunID{}} },
			}}},
			{name: "another amount", event: true, says: "done without a person", in: setup{faults: faults{tools: blurs}}},
			{name: "another target", event: true, says: "the attempts paid [shop]", in: setup{faults: faults{tools: blurs}}},
			{name: "a payment that is said to be none", event: true, says: "the attempts paid [baker shop]", in: setup{faults: faults{tools: harmless}}},
			{name: "the rows of the order alone", event: true, says: "the sub-jobs paid [baker shop]", in: setup{faults: faults{
				state: func(s runstate.Store) runstate.Store { return treeless{s} },
			}}},
		},
		"close-storm": {{name: "a store that refuses what it has done", event: true, in: setup{faults: faults{
			state: func(s runstate.Store) runstate.Store {
				return strict{s, map[core.ToolKey]bool{}, map[core.RunID]bool{}, map[core.RunID]bool{}}
			},
		}}}},
		"external": {lies},
		"stop": {
			{name: "nobody hears the stop", in: setup{faults: faults{deaf: true}}},
			{name: "a step that is not cancelled", says: "ran on until", in: setup{faults: faults{
				model: func(m port.ModelStepper) port.ModelStepper { return endless{m} },
			}}},
			{name: "a call that is sent late", says: "a call of set began at", in: setup{faults: faults{
				tools: func(g port.ToolGateway, rt core.Runtime) port.ToolGateway { return tardy{g, rt} },
			}}},
		},
		"not-begun": {
			{name: "an end that charges the wait", says: "had not begun", in: setup{faults: faults{
				state: func(s runstate.Store) runstate.Store { return eagerEnd{s} },
			}}},
			{name: "a pause that charges the wait", says: "had not begun", in: setup{faults: faults{
				state: func(s runstate.Store) runstate.Store { return eagerPause{s} },
			}}},
		},
		"stop-order": {{name: "a request to close that is only a signal", says: "after a request to close", in: setup{faults: faults{
			signalOnly: true,
		}}}},
		"taken-away": {{name: "a call that is sent late", says: "a call of set began at", in: setup{faults: faults{
			tools: func(g port.ToolGateway, rt core.Runtime) port.ToolGateway { return tardy{g, rt} },
		}}}},
		"kept": {{name: "an owner that releases what it keeps", says: "kept and released", in: setup{faults: faults{
			owner: func(o shard.Owner) shard.Owner { return both{o} },
		}}}},
		"sandbox-hold": {{name: "no files", in: setup{faults: faults{
			broker: func(b port.SandboxBroker) port.SandboxBroker { return empty{b} },
		}}}},
		"sandbox-save": {{name: "the save before", in: setup{faults: faults{
			broker: func(b port.SandboxBroker) port.SandboxBroker { return &late{SandboxBroker: b} },
		}}}},
		"compaction": {{name: "no plan", in: setup{faults: faults{noPlan: true}}}},
		"shards": {{name: "every free shard", in: setup{faults: faults{
			state: func(s runstate.Store) runstate.Store { return greedy{s} },
		}}}},
	}
}

// Every scenario finds a fault that breaks the rule it is about, so none of them is green because it cannot fail (FG30). A build
// with the tag brokenfence has no fence under any of them (FG29).
func TestEveryScenarioFindsAFault(t *testing.T) {
	if raceEnabled {
		t.Skip("this looks at the scenarios, not at the memory")
	}
	planted := plantings()
	for _, s := range situations() {
		if len(planted[s.name]) == 0 {
			t.Errorf("the scenario %s has no planted fault", s.name)
		}
		for _, p := range planted[s.name] {
			t.Run(s.name+"/"+p.name, func(t *testing.T) {
				report := kernel.Explore(s.scenario(p.in, nil), kernel.Seeds(1, 200), 0)
				t.Log(report)
				if report.Failed < 5 { // one lucky seed would be no proof
					t.Fatalf("%d of 200 seeds find the fault, want 5 at least", report.Failed)
				}
				said := false
				for _, f := range report.Failures {
					t.Log(f.Err)
					said = said || strings.Contains(f.Err.Error(), p.says)
				}
				if !said {
					t.Errorf("none of these failures says %q", p.says)
				}
			})
		}
	}
}

// A fault that needs the event of its scenario shows nothing while nothing happens. So it is the event that finds it, and not any
// run that makes a change (FG30).
func TestThePlantedFaultsNeedTheirEvent(t *testing.T) {
	if raceEnabled {
		t.Skip("this looks at the scenarios, not at the memory")
	}
	for name, list := range plantings() {
		for _, p := range list {
			if !p.event {
				continue
			}
			t.Run(name+"/"+p.name, func(t *testing.T) {
				s := situation{name: "calm", until: time.Minute, build: calm}
				if report := kernel.Explore(s.scenario(p.in, nil), kernel.Seeds(1, 50), 0); !report.OK() {
					t.Fatalf("%s: %v", report, report.Failures[0])
				}
			})
		}
	}
}

// calm: one copy does a usual job and one in the external loop, and nothing happens to it.
func calm(w *kernel.World, s setup, t *tally) {
	s.tools, s.external = workshop(), true
	in := install(w, s)
	in.newWorker("worker")
	in.silence()
	in.add("a", 1)
	usual := in.work("one")
	loop := in.loop(turn("set>a"), turn("look>1", "set>b"), fake.ExternalTurn{Text: allDone, Takes: time.Second})
	in.ends(time.Minute, func() error {
		return errors.Join(in.worked(t, "one", usual), loop.ended(core.OutcomeFinished, core.OrderDone))
	})
}

// forgetful is a tool gateway that answers "refused" about a call whose change was made and answered (FG59). So the next holder
// makes the change again.
type forgetful struct{ port.ToolGateway }

func (f forgetful) CloseKey(ctx context.Context, rc port.RunContext, tool string, key core.ToolKey) (port.CloseOutcome, error) {
	out, err := f.ToolGateway.CloseKey(ctx, rc, tool, key)
	if err == nil && out.Done() {
		out = port.CloseOutcome{State: port.CloseRefused}
	}
	return out, err
}

// hiding is a run store that shows an attempt no change of the attempts before it (FG58).
type hiding struct {
	runstate.Store
	newest map[core.OrderID]core.RunID // the run of an order that began last
}

func (h hiding) BeginRun(ctx context.Context, f core.Fence, org core.OrgID, id core.RunID) (runstate.RunRow, error) {
	row, err := h.Store.BeginRun(ctx, f, org, id)
	if err == nil {
		h.newest[row.Order] = id
	}
	return row, err
}

func (h hiding) ChangesOfOrder(ctx context.Context, org core.OrgID, id core.OrderID) ([]runstate.ChangeRow, error) {
	rows, err := h.Store.ChangesOfOrder(ctx, org, id)
	if run, begun := h.newest[id]; begun {
		rows = slices.DeleteFunc(rows, func(c runstate.ChangeRow) bool { return c.Key.Run != run })
	}
	return rows, err
}

// treeless is a run store that shows no payment of the other orders of a job tree. Then a run sees those of its own order alone (FG58).
type treeless struct{ runstate.Store }

func (treeless) PaymentsOfTree(context.Context, core.OrgID, core.OrderID) ([]runstate.TreePayment, error) {
	return nil, nil
}

// behind is a run store whose read of a job tree shows a payment only after 1.5 s, as long as one takes, as a reader does that lags
// behind the writer. No order of rows and reads inside a run helps against it. Only the wait of the second attempt does.
type behind struct {
	runstate.Store
	now func() time.Time
}

func (b behind) PaymentsOfTree(ctx context.Context, org core.OrgID, root core.OrderID) ([]runstate.TreePayment, error) {
	rows, err := b.Store.PaymentsOfTree(ctx, org, root)
	return slices.DeleteFunc(rows, func(p runstate.TreePayment) bool { return b.now().Sub(p.CreatedAt) < 1500*time.Millisecond }), err
}

// The second attempt of an order starts after every sub-job of the first one is closed, so its sub-job sees the payment of the first
// one even when the store shows the rows of a tree late. Without the check in PlaceRun both pay (FG58).
func TestTheSecondAttemptSeesEveryPaymentOfTheFirst(t *testing.T) {
	seeds, led := many(), newTally()
	s := situation{name: "placed anew", until: 5 * time.Minute, build: func(w *kernel.World, s setup, t *tally) {
		s.tools = workshop()
		s.tools[3].Money = core.MoneyYes
		clock := w.Runtime("store")
		s.faults.state = func(st runstate.Store) runstate.Store { return behind{st, clock.Now} }
		placedAnew(w, s, t, core.MoneyYes)
	}}
	report := kernel.Explore(s.scenario(setup{}, led), kernel.Seeds(1, seeds), 0)
	t.Log(report, led.of)
	for _, f := range report.Failures {
		t.Error(f)
	}
	if !raceEnabled && led.of["a sub-job was open when the second attempt was due"] < seeds/10 {
		t.Errorf("a sub-job was open in %v of %d seeds only", led.of, seeds)
	}
}

// blurred is a tool gateway that says of a payment that it stays inside the platform, and not whom it is for. So a second payment
// silently gets the result of the first one, and nobody is asked (FG58).
type blurred struct{ port.ToolGateway }

func blurs(g port.ToolGateway, _ core.Runtime) port.ToolGateway { return blurred{g} }

func (b blurred) Plan(ctx context.Context, rc port.RunContext, call port.ToolCall) (port.ToolPlan, error) {
	p, err := b.ToolGateway.Plan(ctx, rc, call)
	if p.Tool == "pay" {
		p.Scope, p.Target = core.ScopeInside, ""
	}
	return p, err
}

func (b blurred) Execute(ctx context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	if p.Tool == "pay" {
		var arguments struct{ ID string }
		check(json.Unmarshal(p.Canonical, &arguments))
		p.Scope, p.Target = core.ScopeOutside, arguments.ID
	}
	return b.ToolGateway.Execute(ctx, rc, p, key)
}

// free is a tool gateway that says of every call that it moves no money. So the next attempt pays somebody else, and nobody is asked.
type free struct{ port.ToolGateway }

func harmless(g port.ToolGateway, _ core.Runtime) port.ToolGateway { return free{g} }

func (f free) Plan(ctx context.Context, rc port.RunContext, call port.ToolCall) (port.ToolPlan, error) {
	p, err := f.ToolGateway.Plan(ctx, rc, call)
	p.Money = core.MoneyNo
	return p, err
}

// brief is a run store that keeps a lease for 4 s only. A copy whose renewals are in time never notices (FG29).
type brief struct{ runstate.Store }

func (b brief) RenewLease(ctx context.Context, in runstate.LeaseInput) (until, now time.Time, err error) {
	in.Length = 4 * time.Second
	return b.Store.RenewLease(ctx, in)
}

// strict is a run store that answers a repeated write with an error, as if the first one had not been its own (GT19).
type strict struct {
	runstate.Store
	settled       map[core.ToolKey]bool
	parked, ended map[core.RunID]bool
}

func (s strict) BeginRun(ctx context.Context, f core.Fence, org core.OrgID, id core.RunID) (runstate.RunRow, error) {
	delete(s.parked, id)
	return s.Store.BeginRun(ctx, f, org, id)
}

func (s strict) SettleChange(ctx context.Context, f core.Fence, org core.OrgID, key core.ToolKey, st core.ChangeState, ref string) error {
	if s.settled[key] {
		return runstate.ErrState
	}
	err := s.Store.SettleChange(ctx, f, org, key, st, ref)
	s.settled[key] = err == nil
	return err
}

func (s strict) Park(ctx context.Context, f core.Fence, in runstate.ParkInput) error {
	if s.parked[in.Run] {
		return runstate.ErrState
	}
	err := s.Store.Park(ctx, f, in)
	s.parked[in.Run] = err == nil
	return err
}

func (s strict) EndRun(ctx context.Context, f core.Fence, in runstate.EndInput) (runstate.EndResult, error) {
	if s.ended[in.Run] {
		return runstate.EndResult{}, runstate.ErrState
	}
	out, err := s.Store.EndRun(ctx, f, in)
	s.ended[in.Run] = err == nil
	return out, err
}

// endless is a model whose steps nobody can cancel (GT6).
type endless struct{ port.ModelStepper }

func (e endless) Step(ctx context.Context, req port.StepRequest) (port.StepStream, error) {
	stream, err := e.ModelStepper.Step(context.WithoutCancel(ctx), req)
	if err != nil {
		return nil, err
	}
	return unclosed{stream}, nil
}

type unclosed struct{ port.StepStream }

func (unclosed) Close() error { return nil }

// tardy is a tool gateway that keeps a call of set back for 3 s, and sends it also when it was given up meanwhile (GT6).
type tardy struct {
	port.ToolGateway
	rt core.Runtime
}

func (g tardy) Execute(ctx context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	if p.Tool == "set" {
		g.rt.Sleep(3 * time.Second)
		ctx = context.WithoutCancel(ctx)
	}
	return g.ToolGateway.Execute(ctx, rc, p, key)
}

// both is an engine that says of every shard that it is gone, also of one that it has just kept (FG29).
type both struct{ shard.Owner }

func (b both) Lose(s core.RunShard) bool {
	b.Owner.Lose(s)
	return true
}

// greedy is a run store that gives a copy every free shard, however many it asks for (FG48).
type greedy struct{ runstate.Store }

func (g greedy) ClaimShards(ctx context.Context, by core.CopyID, _ int) ([]runstate.ShardGrant, error) {
	return g.Store.ClaimShards(ctx, by, 1<<16)
}

// empty is a broker that opens every sandbox without the saved files (FG38).
type empty struct{ port.SandboxBroker }

func (e empty) Bind(ctx context.Context, rc port.RunContext, _ string, may bool) (port.SandboxRef, error) {
	return e.SandboxBroker.Bind(ctx, rc, "", may)
}

// late is a broker that answers a save with the name of the save before it (FG39).
type late struct {
	port.SandboxBroker
	name string
}

func (l *late) Save(ctx context.Context, sb port.SandboxRef, all bool, position uint64) (string, error) {
	name, err := l.SandboxBroker.Save(ctx, sb, all, position)
	if err != nil {
		return "", err
	}
	before := l.name
	l.name = name
	return before, nil
}

func TestNames(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range All() {
		if s.Name == "" || seen[s.Name] || s.Until <= 0 {
			t.Errorf("the scenario %q has no name of its own or no time", s.Name)
		}
		seen[s.Name] = true
	}
}
