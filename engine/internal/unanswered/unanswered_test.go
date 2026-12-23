package unanswered

import (
	"context"
	"errors"
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// gateway answers as a case says. An error of it means that it does not answer.
type gateway struct {
	port.ToolGateway
	sandbox, noPlan, silent bool
	out                     port.CloseOutcome
	asked                   int
	planned                 port.ToolCall
}

func (g *gateway) Plan(_ context.Context, _ port.RunContext, c port.ToolCall) (port.ToolPlan, error) {
	if g.planned = c; g.noPlan {
		return port.ToolPlan{}, errors.New("no plan")
	}
	return port.ToolPlan{Sandbox: g.sandbox}, nil
}

func (g *gateway) CloseKey(context.Context, port.RunContext, string, core.ToolKey) (port.CloseOutcome, error) {
	if g.asked++; g.silent {
		return port.CloseOutcome{}, errors.New("no answer")
	}
	return g.out, nil
}

func closed(state port.CloseState, status port.ToolStatus) port.CloseOutcome {
	return port.CloseOutcome{State: state, Result: port.ToolResult{Status: status}}
}

// A run goes on past a row without its answer only after a refusal, for a change that may be repeated when nobody says
// anything, and for a call that is known to work in the sandbox. Only the word of the owner makes a row done or refused.
func TestFate(t *testing.T) {
	const (
		planned, done, unknown, refused = core.ChangePlanned, core.ChangeDone, core.ChangeUnknown, core.ChangeRefused
		inside, outside                 = core.ScopeInside, core.ScopeOutside
		again, withKey, once            = core.EffectRepeatable, core.EffectRepeatableWithKey, core.EffectNotRepeatable
	)
	for name, c := range map[string]struct {
		row   core.ChangeState
		does  core.EffectKind
		scope core.Scope
		g     gateway
		want  Fate
		asked int
	}{
		"done":                    {row: done, does: again, scope: inside, want: Fate{State: done}},
		"unknown":                 {row: unknown, does: again, scope: inside, want: Fate{State: unknown}},
		"refused":                 {row: refused, does: once, scope: outside, want: Fate{State: refused, GoesOn: true}},
		"the owner refuses":       {planned, once, outside, gateway{out: closed(port.CloseRefused, 0)}, Fate{refused, true, true}, 1},
		"the owner did it":        {planned, again, inside, gateway{out: closed(port.CloseDone, port.ToolOK)}, Fate{done, true, false}, 1},
		"done with an error":      {planned, withKey, inside, gateway{out: closed(port.CloseDone, port.ToolError)}, Fate{done, true, false}, 1},
		"done without a result":   {planned, once, outside, gateway{out: closed(port.CloseDone, port.ToolKeyExpired)}, Fate{unknown, true, false}, 1},
		"the owner does not know": {planned, once, outside, gateway{out: closed(port.CloseUnknown, 0)}, Fate{unknown, true, false}, 1},
		"silence, not repeatable": {planned, once, outside, gateway{silent: true}, Fate{unknown, false, false}, 1},
		"silence, once per key":   {planned, withKey, inside, gateway{silent: true}, Fate{unknown, false, false}, 1},
		"silence, repeatable":     {planned, again, inside, gateway{silent: true}, Fate{unknown, false, true}, 1},
		"in the sandbox":          {planned, once, inside, gateway{sandbox: true}, Fate{unknown, false, true}, 0},
		"no plan, inside":         {planned, withKey, inside, gateway{noPlan: true}, Fate{unknown, false, false}, 0},
		"no plan, repeatable":     {planned, again, inside, gateway{noPlan: true}, Fate{unknown, false, true}, 0},
		"no plan, but outside":    {planned, once, outside, gateway{noPlan: true, out: closed(port.CloseRefused, 0)}, Fate{refused, true, true}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			o := Owners{Tools: &c.g, Try: func(_ string, fn func(context.Context) error) (bool, error) {
				return fn(context.Background()) == nil, nil
			}}
			got, err := o.Fate(&runstate.ChangeRow{State: c.row, Effect: c.does, Scope: c.scope})
			if err != nil || got != c.want || c.g.asked != c.asked {
				t.Errorf("the fate is %+v, %v after %d questions, want %+v after %d", got, err, c.g.asked, c.want, c.asked)
			}
		})
	}
}

// The question for a plan names the loop of the run: a gateway may refuse a call of the wrong one, and then nobody would know
// where the call works.
func TestPlanNamesTheLoop(t *testing.T) {
	for loop, want := range map[core.LoopKind]port.CallOrigin{core.LoopEngine: port.OriginEngineLoop, core.LoopSDK: port.OriginSDKLoop} {
		g := &gateway{sandbox: true}
		o := Owners{Tools: g, Run: port.RunContext{Loop: loop}, Try: func(_ string, fn func(context.Context) error) (bool, error) {
			return fn(context.Background()) == nil, nil
		}}
		if _, _, err := o.Close(&runstate.ChangeRow{State: core.ChangePlanned, Scope: core.ScopeInside}); err != nil {
			t.Fatal(err)
		}
		if got := g.planned; got.Origin != want || (got.ExternalID != "") != (loop == core.LoopSDK) {
			t.Errorf("the loop %d: the plan is asked for with the origin %d and the external id %q", loop, got.Origin, got.ExternalID)
		}
	}
}

// A lost shard is no answer: the run does not go on, whatever its change is.
func TestLostShard(t *testing.T) {
	lost := errors.New("lost")
	o := Owners{Tools: &gateway{}, Try: func(string, func(context.Context) error) (bool, error) { return false, lost }}
	got, err := o.Fate(&runstate.ChangeRow{State: core.ChangePlanned, Effect: core.EffectRepeatable, Scope: core.ScopeOutside})
	if !errors.Is(err, lost) || got.Said || got.GoesOn {
		t.Errorf("the fate is %+v, %v", got, err)
	}
}
