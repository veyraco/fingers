package engine

import (
	"testing"
	"time"

	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
)

// Time that was lost through a machine of the platform counts in no limit of the run.
func TestTimesLeaveOutLostTime(t *testing.T) {
	rt := kernel.New(1).Runtime("copy")
	a := &actor{
		e:     &Engine{d: Deps{RT: rt}},
		row:   runstate.RunRow{Attempt: 2},
		order: runstate.OrderRow{CapActiveSeconds: 100, LongestRunSeconds: 60},
		spent: 50 * time.Second,
		began: rt.Steady() - 20*time.Second,
	}
	a.lost.Store(int64(30 * time.Second))
	a.ranLost.Store(int64(5 * time.Second))
	got := a.times()
	if got[0].used != 40*time.Second || got[1].used != 15*time.Second {
		t.Errorf("the order has used %v and the run %v, want 40s and 15s", got[0].used, got[1].used)
	}
}

// Two commands differ by their exit codes where both have one, else by failure, and never when one is not known.
func TestOutcomeDiffers(t *testing.T) {
	code := func(c string) Outcome {
		return OutcomeOf(port.ToolResult{Status: port.ToolOK, Details: []byte(`{"exitCode":` + c + `}`)})
	}
	failed := OutcomeOf(port.ToolResult{Status: port.ToolError})
	for name, c := range map[string]struct {
		a, b Outcome
		want bool
	}{
		"same code":            {code("0"), code("0"), false},
		"other code":           {code("0"), code("2"), true},
		"failure without code": {code("0"), failed, true},
		"not known":            {Outcome{}, failed, false},
	} {
		if got := c.a.Differs(c.b); got != c.want {
			t.Errorf("%s: differs is %v", name, got)
		}
	}
}
