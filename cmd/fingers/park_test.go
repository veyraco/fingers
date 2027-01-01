package main

import (
	"strings"
	"testing"

	"github.com/veyraco/fingers/core"
)

// A job that waits says why in words, never as the number of its reason.
func TestParkedFor(t *testing.T) {
	seen := map[string]bool{}
	unknown := parkedFor(0)
	for why := core.ParkApproval; why <= core.ParkDefinitionUnreadable; why++ {
		words := parkedFor(why)
		if words == unknown || seen[words] || strings.ContainsAny(words, "0123456789") {
			t.Errorf("reason %d: %q", why, words)
		}
		seen[words] = true
	}
	if got := (errWaits{parkedFor(core.ParkProviderDown)}).Error(); got != "the run waits: no model of the run answers" {
		t.Errorf("the job ends with %q", got)
	}
}
