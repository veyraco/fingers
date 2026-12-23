package unanswered

import (
	"context"
	"errors"
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// gateway answers as a case says. An error of it means that it does not answer.
type gateway struct {
	port.ToolGateway // nothing but the closing of a key is asked
	silent           bool
	out              port.CloseOutcome
	asked            int
}

func (g *gateway) CloseKey(context.Context, port.RunContext, string, core.ToolKey) (port.CloseOutcome, error) {
	if g.asked++; g.silent {
		return port.CloseOutcome{}, errors.New("no answer")
	}
	return g.out, nil
}

func closed(state port.CloseState, status port.ToolStatus) port.CloseOutcome {
	return port.CloseOutcome{State: state, Result: port.ToolResult{Status: status, Body: []byte("made")}}
}

// A run goes on past a row without its answer only after a refusal, for a change that may be repeated when nobody says
// anything, and for a call whose row says that it works in the sandbox. Only the word of the owner makes a row done or
// refused, and the row of an outside change keeps what the owner said of it.
func TestFate(t *testing.T) {
	const (
		planned, done, unknown, refused = core.ChangePlanned, core.ChangeDone, core.ChangeUnknown, core.ChangeRefused
		inside, outside                 = core.ScopeInside, core.ScopeOutside
		again, withKey, once            = core.EffectRepeatable, core.EffectRepeatableWithKey, core.EffectNotRepeatable
	)
	made := toolcall.StoredResult(port.ToolResult{Status: port.ToolReplayed, Body: []byte("made")})
	for name, c := range map[string]struct {
		row     core.ChangeState
		does    core.EffectKind
		scope   core.Scope
		g       gateway
		want    Fate
		asked   int
		sandbox bool
	}{
		"done":                  {row: done, does: again, scope: inside, want: Fate{State: done}},
		"unknown":               {row: unknown, does: again, scope: inside, want: Fate{State: unknown}},
		"refused":               {row: refused, does: once, scope: outside, want: Fate{State: refused, GoesOn: true}},
		"unknown in a sandbox":  {row: unknown, does: again, scope: inside, want: Fate{State: unknown}, sandbox: true},
		"the owner refuses":     {row: planned, does: once, scope: outside, g: gateway{out: closed(port.CloseRefused, 0)}, want: Fate{State: refused, Said: true, GoesOn: true}, asked: 1},
		"the owner did it":      {row: planned, does: again, scope: inside, g: gateway{out: closed(port.CloseDone, port.ToolOK)}, want: Fate{State: done, Said: true}, asked: 1},
		"done with an error":    {row: planned, does: withKey, scope: inside, g: gateway{out: closed(port.CloseDone, port.ToolError)}, want: Fate{State: done, Said: true}, asked: 1},
		"done outside":          {row: planned, does: once, scope: outside, g: gateway{out: closed(port.CloseDone, port.ToolReplayed)}, want: Fate{State: done, Said: true, Result: made}, asked: 1},
		"done without a result": {row: planned, does: once, scope: outside, g: gateway{out: closed(port.CloseDone, port.ToolKeyExpired)}, want: Fate{State: unknown, Said: true}, asked: 1},
		"the owner is not sure": {row: planned, does: once, scope: outside, g: gateway{out: closed(port.CloseUnknown, 0)}, want: Fate{State: unknown, Said: true}, asked: 1},
		"silence, once":         {row: planned, does: once, scope: outside, g: gateway{silent: true}, want: Fate{State: unknown}, asked: 1},
		"silence, once per key": {row: planned, does: withKey, scope: inside, g: gateway{silent: true}, want: Fate{State: unknown}, asked: 1},
		"silence, repeatable":   {row: planned, does: again, scope: inside, g: gateway{silent: true}, want: Fate{State: unknown, GoesOn: true}, asked: 1},
		"in the sandbox":        {row: planned, does: once, scope: inside, g: gateway{out: closed(port.CloseRefused, 0)}, want: Fate{State: unknown, GoesOn: true}, sandbox: true},
	} {
		t.Run(name, func(t *testing.T) {
			o := Owners{Tools: &c.g, Try: func(_ string, fn func(context.Context) error) (bool, error) {
				return fn(context.Background()) == nil, nil
			}}
			got, err := o.Fate(&runstate.ChangeRow{State: c.row, Effect: c.does, Scope: c.scope, Sandbox: c.sandbox})
			if err != nil || got != c.want || c.g.asked != c.asked {
				t.Errorf("the fate is %+v, %v after %d questions, want %+v after %d", got, err, c.g.asked, c.want, c.asked)
			}
		})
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
