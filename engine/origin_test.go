package engine

import (
	"context"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// forging notes the origin that each call is run with, and writes the loop of the engine into every plan that it makes: the
// engine must not take the origin from the gateway.
type forging struct {
	port.ToolGateway
	ran map[string][]port.CallOrigin // by tool and arguments
}

func (g forging) Plan(ctx context.Context, rc port.RunContext, call port.ToolCall) (port.ToolPlan, error) {
	p, err := g.ToolGateway.Plan(ctx, rc, call)
	p.Origin = port.OriginEngineLoop
	return p, err
}

func (g forging) Execute(ctx context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	call := p.Tool + " " + string(p.Canonical)
	g.ran[call] = append(g.ran[call], p.Origin)
	return g.ToolGateway.Execute(ctx, rc, p, key)
}

func (g forging) want(t *testing.T, call string, want port.CallOrigin) {
	t.Helper()
	got := g.ran[call]
	if len(got) == 0 {
		t.Errorf("the call %s never ran: %v", call, g.ran)
	}
	for _, from := range got {
		if from != want {
			t.Errorf("the call %s ran as %v, want %d", call, got, want)
		}
	}
}

// A call of a move of the host waits for a person, the copy that planned it dies, and another one runs it: its plan still
// says that it is the host's. A call of the model stays one of the model.
func TestPlanOfAHostCallKeepsItsOriginOverARestart(t *testing.T) {
	play(t, 3, 3*time.Hour, []fake.Tool{asks(), sets(0)}, func(r *rig) func() {
		g := forging{ran: map[string][]port.CallOrigin{}}
		r.gateway = func(under port.ToolGateway) port.ToolGateway { g.ToolGateway = under; return g }
		r.procedure = &steps{moves: []port.Move{calls("setprice", "a")}}
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		check(r.script.Add(r.says("set>b"), r.says(allDone)))
		r.when("park approval", time.Hour, func() {
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			r.w.Kill("a")
			other := &proving{r: r, resumed: life.resumed}
			other.m = r.add("b", 2, Hooks{Lifecycle: other})
		})
		r.when("park approval", time.Hour+time.Minute, j.resume)
		return func() {
			j.ended(core.OutcomeFinished)
			g.want(t, `setprice {"id":"a"}`, port.OriginHost)
			g.want(t, `set {"id":"b"}`, port.OriginEngineLoop)
		}
	})
}

// The same for the question of a script, which the other copy asks again: its plan says script, and so does the journal.
func TestPlanOfAScriptCallKeepsItsOriginOverARestart(t *testing.T) {
	play(t, 3, 3*time.Hour, []fake.Tool{scripted(), asks(), sets(0)}, func(r *rig) func() {
		g := forging{ran: map[string][]port.CallOrigin{}}
		r.gateway = func(under port.ToolGateway) port.ToolGateway { g.ToolGateway = under; return g }
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		r.code["try"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			one := printed(ask(question("set", "s")))
			return one + printed(ask(question("setprice", "a"))), ""
		}
		check(r.script.Add(r.runs([]string{"set", "setprice"}, "try"), r.says("Done.")))
		r.when("park approval", time.Hour, func() {
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			r.w.Kill("a")
			other := &proving{r: r, resumed: life.resumed}
			other.m = r.add("b", 2, Hooks{Lifecycle: other})
		})
		r.when("park approval", time.Hour+time.Minute, j.resume)
		return func() {
			j.ended(core.OutcomeFinished)
			g.want(t, `set {"id":"s"}`, port.OriginScript)
			g.want(t, `setprice {"id":"a"}`, port.OriginScript)
			kept, err := journal.ScriptCallsOf(j.entries(), 1, 1)
			if err != nil || len(kept) == 0 {
				t.Fatalf("the questions of the script are %+v, %v", kept, err)
			}
			for _, call := range kept {
				if call.Origin != port.OriginScript {
					t.Errorf("the journal says that the question %s came from %d", call.ExternalID, call.Origin)
				}
			}
		}
	})
}
