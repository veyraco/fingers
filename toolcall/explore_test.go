package toolcall_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/sim/kernel"
	"github.com/veyraco/fingers/toolcall"
)

// One attempt of an order runs an answer with three changes. Its copy is killed, frozen or slow at any step, and its
// calls get lost. Then another copy takes the shard and makes the same calls in a second attempt. Whatever happens, no
// change is made twice, and when the second attempt goes on, its results say what was made.
func TestNoChangeIsMadeTwiceOverTwoAttempts(t *testing.T) {
	var seen reached
	build := func(w *kernel.World) { buildAttempts(w, &seen) }
	report := kernel.Explore(kernel.Scenario{Name: "toolcall-attempts", Until: 5 * time.Minute, Build: build}, kernel.Seeds(1, 400), 1)
	if !report.OK() {
		t.Error(report)
	}
	if seen.killed < 20 || seen.fenced < 5 || seen.reused < 100 || seen.ran < 100 || seen.unknown < 10 {
		t.Errorf("the seeds do not reach the cases this test is about: %+v", seen)
	}
}

// reached counts what the seeds led to, so that the test cannot pass because nothing happened.
type reached struct {
	killed  int // first copies that were dead when the second attempt ended
	fenced  int // first copies that came back and were refused
	reused  int // changes of the second attempt that an earlier one had made
	ran     int // changes that the second attempt made
	unknown int // second attempts that ended because nobody knew what became of a change
}

func buildAttempts(w *kernel.World, seen *reached) {
	plan := w.Rand()
	machine := w.Runtime("host")
	check := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	tool := func(name string, effect core.EffectKind, scope core.Scope) fake.Tool {
		return fake.Tool{
			Def:    port.ToolDef{Name: name, Description: name, Schema: []byte(`{"type":"object","properties":{"id":{"type":"string"}}}`)},
			Effect: effect, Scope: scope, Core: true, Target: "id", Takes: time.Duration(plan.IntN(3)) * time.Second,
		}
	}
	model, err := fake.NewScripted(nil)
	check(err)
	host, err := fake.NewHost(machine, model, tool("records__get", core.EffectReads, core.ScopeInside),
		tool("records__set", core.EffectRepeatableWithKey, core.ScopeInside), tool("post__send", core.EffectNotRepeatable, core.ScopeOutside))
	check(err)
	org := core.OrgID{1}
	manifest, err := host.Definitions.Manifest(org, fake.AgentGardener, fake.JobTidy)
	check(err)
	ids := core.NewIDs(machine)
	db := mem.New(machine, 1)

	attempt1, err := host.Run(ids, org, manifest)
	check(err)
	attempt2, err := host.Run(ids, org, manifest)
	check(err)
	attempt2.Order, attempt2.RootOrder, attempt2.Attempt = attempt1.Order, attempt1.RootOrder, 2
	attempt2.Line = core.RunLine{{Order: attempt2.Order, Run: attempt2.Run}}
	check(db.AddOrder(runstate.OrderRow{Org: org, ID: attempt1.Order, State: core.OrderQueued, AttemptsAllowed: 2}))
	place := func(rc port.RunContext) error {
		return db.PlaceRun(runstate.RunRow{Org: org, ID: rc.Run, Order: rc.Order, Loop: core.LoopEngine, Manifest: []byte(`{"format":1}`)})
	}
	check(place(attempt1))

	calls := []port.ToolCall{
		{Number: 1, Tool: "records__get", Arguments: []byte(`{"id":"a"}`)}, {Number: 2, Tool: "records__set", Arguments: []byte(`{"id":"a"}`)},
		{Number: 3, Tool: "post__send", Arguments: []byte(`{"id":"b"}`)}, {Number: 4, Tool: "records__set", Arguments: []byte(`{"id":"c"}`)},
	}
	for i := range calls {
		calls[i].ProviderID, calls[i].Origin = fmt.Sprint("c", i+1), port.OriginEngineLoop
	}
	ctx := context.Background()

	// hold takes the shard as soon as it is free.
	hold := func(rt core.Runtime, st runstate.Store, id core.CopyID) core.Fence {
		for {
			if _, _, err := st.RenewLease(ctx, runstate.LeaseInput{Copy: id, Length: 20 * time.Second}); err == nil {
				if grants, err := st.ClaimShards(ctx, id, 1); err == nil && len(grants) == 1 {
					return core.Fence{Shard: grants[0].Shard, Copy: id, Epoch: grants[0].Epoch}
				}
			}
			rt.Sleep(time.Second)
		}
	}
	run := func(rt core.Runtime, st runstate.Store, f core.Fence, rc port.RunContext, earlier []runstate.ChangeRow) (toolcall.Outcome, error) {
		if _, err := st.BeginRun(ctx, f, org, rc.Run); err != nil {
			return toolcall.Outcome{}, err
		}
		deps := toolcall.Deps{
			RT: rt, Tools: host.Tools.Connect(rt), State: st,
			WriteAnswer: func(context.Context, []toolcall.Planned) error { rt.Sleep(100 * time.Millisecond); return nil },
		}
		return deps.Run(ctx, rc, f, 1, calls, earlier)
	}

	first := w.Runtime("copy-a")
	first.Go("run", func() {
		st := db.Connect(first)
		out, err := run(first, st, hold(first, st, core.CopyID{0xa}), attempt1, nil)
		if out.Verdict == toolcall.Fenced || errors.Is(err, runstate.ErrFenced) {
			seen.fenced++
		}
	})

	var last toolcall.Outcome
	var lastErr error
	ended := false
	second := w.Runtime("copy-b")
	second.Go("run", func() {
		second.Sleep(time.Duration(5+plan.IntN(30)) * time.Second)
		st := db.Connect(second)
		f := hold(second, st, core.CopyID{0xb})
		_, err := st.EndRun(ctx, f, runstate.EndInput{
			Org: org, Run: attempt1.Run, Order: attempt1.Order, Outcome: core.OutcomeFailed, OrderState: core.OrderQueued, LastEpoch: 1, LastNumber: 1,
		})
		if err == nil {
			err = place(attempt2)
		}
		var earlier []runstate.ChangeRow
		if err == nil {
			earlier, err = st.ChangesOfOrder(ctx, org, attempt1.Order)
		}
		if lastErr = err; err == nil {
			last, lastErr = run(second, st, f, attempt2, earlier)
		}
		ended = true
		if w.Killed("copy-a") {
			seen.killed++
		}
		if last.Verdict == toolcall.UnknownChange {
			seen.unknown++
		}
		for _, r := range last.Results {
			switch {
			case r.Reused:
				seen.reused++
			case r.Plan.Effect.Changes() && r.Result.Status == port.ToolOK:
				seen.ran++
			}
		}
	})

	points := []string{
		"toolcall/planned", "toolcall/written", "toolcall/start", "toolcall/ended", "runstate/PlanChanges", "runstate/PlanChanges/answer",
		"runstate/SettleChange", "runstate/SettleChange/answer", "tools/Execute", "tools/Execute/answer",
	}
	point := points[plan.IntN(len(points))]
	faults := []kernel.Fault{kernel.KillHere(), kernel.FreezeHere(90 * time.Second), kernel.Delay(40 * time.Second)}
	w.OnPoint("copy-a", point, faults[plan.IntN(len(faults))].OnlyNth(1+plan.IntN(4)))
	for _, name := range []string{"copy-a", "copy-b"} {
		if plan.IntN(2) == 0 {
			lost := []string{"tools/Execute", "tools/Execute/answer", "tools/CloseKey"}[plan.IntN(3)]
			w.OnPoint(name, lost, kernel.Fail().OnlyNth(1+plan.IntN(4)))
		}
	}
	if plan.IntN(3) == 0 {
		host.Owner.Silence("post__send", []fake.Silence{fake.SilentUnchanged, fake.SilentChanged}[plan.IntN(2)])
	}

	made := func() map[string]int {
		n := map[string]int{}
		for _, c := range host.Owner.Changes() {
			n[c.Tool+" "+c.Target]++
		}
		return n
	}
	w.Check("no change is made twice", func() error {
		for what, n := range made() {
			if n > 1 {
				return fmt.Errorf("%s was changed %d times", what, n)
			}
		}
		return nil
	})
	w.Check("the second attempt ends", func() error {
		switch {
		case w.Now() < 4*time.Minute:
			return nil
		case !ended:
			return errors.New("it still waits")
		case lastErr != nil:
			return lastErr
		case last.Verdict == toolcall.UnknownChange:
			return nil // a person decides
		case last.Verdict != toolcall.Continue || len(last.Results) != len(calls):
			return fmt.Errorf("it ended with %s and %d results", last.Verdict, len(last.Results))
		}
		for _, r := range last.Results[1:] {
			n := 1
			if r.Result.Status == port.ToolError {
				n = 0 // the model was told that nothing happened
			}
			if what := r.Plan.Tool + " " + r.Plan.Target; made()[what] != n {
				return fmt.Errorf("the result of %s is %q, and it was made %d times", what, r.Result.Body, made()[what])
			}
		}
		return nil
	})
}
