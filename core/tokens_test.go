package core

import (
	"strconv"
	"testing"
)

var _ TokenCounter = (*LearnedCounter)(nil)

func TestLearnedCounterStartsAtFourBytesPerToken(t *testing.T) {
	var c LearnedCounter
	for length, want := range map[int]int{0: 0, 1: 1, 4: 1, 5: 2, 4000: 1000} {
		if got := c.Count("m", make([]byte, length)); got != want {
			t.Errorf("Count of %d bytes = %d, want %d", length, got, want)
		}
	}
}

func TestLearnedCounterFollowsTheReportsOfEachModel(t *testing.T) {
	var c LearnedCounter
	text := make([]byte, 6000)
	c.Learn("dense", 6000, 3000)
	if got := c.Count("dense", text); got != 3000 {
		t.Errorf("after the first report Count = %d, want 3000", got)
	}
	if got := c.Count("other", text); got != 1500 {
		t.Errorf("a report about one model changed another: Count = %d, want 1500", got)
	}
	for range 50 {
		c.Learn("dense", 6000, 2000)
	}
	if got := c.Count("dense", text); got < 2000 || got > 2001 {
		t.Errorf("after many equal reports Count = %d, want 2000", got)
	}
}

func TestLearnedCounterIgnoresOrBoundsOddReports(t *testing.T) {
	var c LearnedCounter
	text := make([]byte, 8000)
	c.Learn("m", 10, 10)   // too short to say anything
	c.Learn("m", 8000, 0)  // no count
	c.Learn("m", 8000, -5) // nonsense
	if got := c.Count("m", text); got != 2000 {
		t.Errorf("ignored reports changed the count to %d, want 2000", got)
	}
	c.Learn("few", 1<<20, 1)
	if got := c.Count("few", text); got != 1000 {
		t.Errorf("Count = %d, want 1000: the factor is bounded at 8", got)
	}
	c.Learn("many", 2000, 1<<20)
	if got := c.Count("many", text); got != 8000 {
		t.Errorf("Count = %d, want 8000: the factor is bounded at 1", got)
	}
}

func TestLearnedCounterHoldsABoundedNumberOfModels(t *testing.T) {
	var c LearnedCounter
	for i := range learnMaxModels + 10 {
		c.Learn(strconv.Itoa(i), 4000, 2000)
	}
	if len(c.factor) != learnMaxModels {
		t.Errorf("the counter holds %d models, want %d", len(c.factor), learnMaxModels)
	}
}
