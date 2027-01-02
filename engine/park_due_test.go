package engine

import (
	"testing"
	"time"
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
