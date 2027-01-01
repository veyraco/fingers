package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/veyraco/fingers/rpc"
)

// The limits of run and chat (FX-150). The count is that of rpc (rpc.Meter); here are only the clock and the words.
//
// The rules:
//
//   - After a limit no request goes to a model (modelPath.Step) and no tool call runs (terminal.Check).
//   - The run ends in the way every run does, so the session file stays whole and can be carried on.
//   - In chat the count is that of the whole session of the process.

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
	var what, flag string
	reason, numbers := t.meter.Reached()
	switch reason {
	case "":
		return nil
	case rpc.ReasonCost:
		what, flag = "cost", "-max-cost"
	case rpc.ReasonDuration:
		what, flag = "time", "-max-time"
	default:
		what, flag = "model calls", "-max-calls"
	}
	text := fmt.Sprintf("stopped at your limit of %s (%s, %s). The model is not asked again and no tool runs.", what, flag, numbers)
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
	if t.meter != nil {
		t.meter.Count(use)
	}
}
