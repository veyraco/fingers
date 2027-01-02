package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/engine"
)

// passedSummary is a control of the context whose summary failed in passing.
type passedSummary struct{ engine.ContextControl }

func (passedSummary) OnModelError(context.Context, engine.ContextRun, error, int) (time.Duration, bool, error) {
	return 0, false, engine.SummaryPassed{}
}

// A summary that failed in passing parks nothing by itself, so the program's own limit of tries still ends them.
func TestLimitOfTriesHoldsAfterAPassingSummary(t *testing.T) {
	c := &earlier{ContextControl: passedSummary{}, giveUp: func(error, int, time.Duration) bool { return true }}
	_, giveUp, met := c.OnModelError(context.Background(), nil, errors.New("refused"), 1)
	if _, passed := errors.AsType[engine.SummaryPassed](met); !giveUp || !passed {
		t.Errorf("give up %v, met %v", giveUp, met)
	}
}
