package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/rpc"
)

// The limits of run and chat (FX-150). The count is that of rpc (rpc.Meter); here are only the clock and the words.
//
// The rules:
//
//   - After a limit no request goes to a model (modelPath.Step) and no tool call runs (terminal.Check).
//   - The run ends in the way every run does, so the session file stays whole and can be carried on.
//   - In chat the count is that of the whole session of the process.
//   - The model is told in every job that a limit is close (noticeAt), so that it can finish what matters and report (FG45).

// noticeAt is the share of a limit of the person, in percent, from which on the model is told: the share of the engine's own
// limits.
const noticeAt = 80

// spending is what run and chat used of the limits of the person, as far as the meter does not tell it.
type spending struct {
	mu    sync.Mutex
	calls int64
	cost  float64
	began time.Time // of the clock; zero while it does not run
}

// near returns the limits of the person that the program came close to and did not reach.
func (t *terminal) near() (near []prompt.Limit) {
	if t.meter == nil || t.Stopped() {
		return nil
	}
	limits := t.meter.Limits()
	t.spent.mu.Lock()
	defer t.spent.mu.Unlock()
	is := func(used, most float64) bool { return most > 0 && used*100 >= noticeAt*most }
	if is(float64(t.spent.calls), float64(limits.Turns)) {
		near = append(near, prompt.TurnLimit)
	}
	if !t.spent.began.IsZero() && is(float64(time.Since(t.spent.began)), float64(limits.Duration)) {
		near = append(near, prompt.TimeLimit)
	}
	if is(t.spent.cost, limits.CostUSD) {
		near = append(near, prompt.BudgetLimit)
	}
	return near
}

// limitReached is the error of a program that a limit ended. It is its own exit code.
type limitReached struct{ text string }

// Error implements error.
func (l limitReached) Error() string { return l.text }

// limited returns the limit that ended the program, in words for the person, with the way to go on; nil while none was reached.
// session is the session file, or empty.
func (t *terminal) limited(session string) error {
	if t.meter == nil {
		return nil
	}
	var what, flag, setting string
	reason, numbers := t.meter.Reached()
	switch reason {
	case "":
		return nil
	case rpc.ReasonCost:
		what, flag, setting = "cost", "-max-cost", "max_cost_usd"
	case rpc.ReasonDuration:
		what, flag, setting = "time", "-max-time", "max_time"
	default:
		what, flag, setting = "model calls", "-max-calls", "max_model_calls"
	}
	text := fmt.Sprintf("stopped at your limit of %s (%s or the setting %s, %s). The model is not asked again and no tool runs.",
		what, flag, setting, numbers)
	if session == "" {
		text += " The conversation was not kept: name a file with -session to be able to carry it on."
	} else {
		text += fmt.Sprintf(" The conversation is kept: carry it on with -session %s and a higher %s, or without it.", session, flag)
	}
	return limitReached{text}
}

// startClock starts the longest time with the first message. stop ends the clock; after it the time cannot run out any more.
func (t *terminal) startClock(talk *talk) (stop func()) {
	if t.meter == nil || t.meter.Limits().Duration == 0 {
		return func() {}
	}
	t.spent.mu.Lock()
	t.spent.began = time.Now()
	t.spent.mu.Unlock()
	clock := time.AfterFunc(t.meter.Limits().Duration, func() {
		t.meter.Expire() // first, so that no model call and no tool call begins from here on
		if err := talk.Abort(context.Background()); err != nil {
			t.Log("warn", "the run did not stop at the limit", map[string]any{"error": err.Error()})
		}
	})
	return func() { clock.Stop() }
}

// count counts a model call against the limits.
func (t *terminal) count(use json.RawMessage) {
	if t.meter == nil {
		return
	}
	t.meter.Count(use)
	var u struct {
		Cost struct {
			Total float64 `json:"total"`
		} `json:"cost"`
	}
	_ = json.Unmarshal(use, &u) // what has another form costs nothing, as in the meter
	t.spent.mu.Lock()
	defer t.spent.mu.Unlock()
	t.spent.calls++
	t.spent.cost += u.Cost.Total
}
