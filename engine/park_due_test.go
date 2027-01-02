package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
)

// The time that a provider named comes from outside, so a park for a summary that failed in passing is never due at once
// and never so far away that the run is forgotten. Without a named time there is no due time.
func TestSummaryPassedDue(t *testing.T) {
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct{ at, want time.Time }{
		"none named": {},
		"passed":     {at: now.Add(-time.Hour), want: now.Add(planLeast)},
		"near":       {at: now.Add(time.Second), want: now.Add(planLeast)},
		"in hours":   {at: now.Add(3 * time.Hour), want: now.Add(3 * time.Hour)},
		"too far":    {at: now.Add(30 * 24 * time.Hour), want: now.Add(planMost)},
	} {
		if got := (SummaryPassed{NotBefore: c.at}).due(now); !got.Equal(c.want) {
			t.Errorf("%s: due %v, want %v", name, got, c.want)
		}
	}
}

// leavingBusy is a context hook that leaves a model at once when it named a time. Else it waits a minute, and gives up at
// the fourth try.
type leavingBusy struct{ plainContext }

func (leavingBusy) OnModelError(_ context.Context, _ ContextRun, err error, try int) (time.Duration, bool, error) {
	if busy, ok := errors.AsType[port.ErrBusy](err); ok && busy.RetryAfter > 0 {
		return 0, true, nil
	}
	return time.Minute, try >= 4, nil
}

// A run that parks because no model of a step answers is due at the earliest time that one of its models named, within the
// limits of such a time. Only the last answer of a model counts, and only the turn that parks.
func TestWhenARunIsDueAfterABusyStep(t *testing.T) {
	both := []port.ConnectionRef{fake.ModelOpenAI(), fake.ModelAnthropic()}
	busy := func(after time.Duration) fake.Answer { return fake.Answer{Refuse: port.ErrBusy{RetryAfter: after}} }
	down := fake.Answer{Refuse: port.ErrProviderDown{}}
	atOnce := quitting{wait: time.Second, at: 1}
	for name, c := range map[string]struct {
		models  []port.ConnectionRef
		hook    ContextControl
		engines bool
		script  []fake.Answer // an empty one stands for a turn that calls a tool
		due     time.Duration // after the start, or up to a minute more; zero: no due time
		why     core.ParkReason
	}{
		"one model":                 {script: []fake.Answer{busy(2 * time.Hour)}, due: 2 * time.Hour},
		"the first of two is early": {models: both, script: []fake.Answer{busy(2 * time.Hour), busy(3 * time.Hour)}, due: 2 * time.Hour},
		"the second is early":       {models: both, script: []fake.Answer{busy(3 * time.Hour), busy(2 * time.Hour)}, due: 2 * time.Hour},
		"then one away":             {models: both, script: []fake.Answer{busy(2 * time.Hour), down}, due: 2 * time.Hour},
		"after one away":            {models: both, script: []fake.Answer{down, busy(2 * time.Hour)}, due: 2 * time.Hour},
		"away, no time":             {models: both, script: []fake.Answer{down, down}},
		"busy, no time":             {script: []fake.Answer{busy(0)}},
		"nearer than the least":     {script: []fake.Answer{busy(2 * time.Second)}, due: planLeast},
		"further than the longest":  {script: []fake.Answer{busy(30 * 24 * time.Hour)}, due: planMost},
		// The named time is over when the run parks, two minutes later: the run is looked at a minute after that.
		"passed when it parks": {
			models: both, hook: leavingBusy{}, script: []fake.Answer{busy(10 * time.Second), down, down, down},
			due: 2*time.Minute + planLeast,
		},
		"a later answer of the model": {
			engines: true, script: []fake.Answer{busy(10 * time.Second), busy(2 * time.Hour)}, due: 2 * time.Hour,
		},
		"then away itself": {
			hook: quitting{wait: time.Second, at: 2}, script: []fake.Answer{busy(10 * time.Second), down},
		},
		"a time of an earlier turn": {
			models: both, script: []fake.Answer{busy(2 * time.Hour), {}, down},
		},
		"then one for a person": {
			models: both, script: []fake.Answer{busy(2 * time.Hour), {Refuse: port.ErrCapReached{}}},
			why: core.ParkModelConnection,
		},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 10*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
				hook := c.hook
				switch {
				case c.engines:
					hook = nil // the engine's own hook, which waits before it asks the same model again
				case hook == nil:
					hook = atOnce
				}
				r.add("a", 1, Hooks{Context: hook})
				j := r.place(nil, c.models...)
				for i, a := range c.script {
					if a.Refuse == nil { // the turn that answers
						c.script[i] = r.says("look>a")
					}
				}
				start := r.clock.Now()
				check(r.script.Add(c.script...))
				return func() {
					why := c.why
					if why == 0 {
						why = core.ParkProviderDown
					}
					j.parked(why)
					if n := len(r.script.Requests()); n != len(c.script) {
						t.Errorf("%d model steps, want %d", n, len(c.script))
					}
					due := j.row().DueAt
					if c.due == 0 {
						if !due.IsZero() {
							t.Errorf("the run is due after %v, want no due time", due.Sub(start))
						}
						return
					}
					if wait := due.Sub(start); wait < c.due || wait > c.due+time.Minute {
						t.Errorf("the run is due after %v, want %v", wait, c.due)
					}
				}
			})
		})
	}
}
