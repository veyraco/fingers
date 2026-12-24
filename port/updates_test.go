package port

import "testing"

// Hosts store the phase of an entry, so a number never changes its meaning, and a new phase goes to the end.
func TestPhasesOfUpdatesDoNotMove(t *testing.T) {
	for name, c := range map[string]struct{ got, want UpdatePhase }{
		"UpdateStart": {UpdateStart, 1}, "UpdateResult": {UpdateResult, 2}, "UpdateRequest": {UpdateRequest, 3},
		"UpdateSummary": {UpdateSummary, 4}, "UpdateHostHolds": {UpdateHostHolds, 5},
	} {
		if c.got != c.want {
			t.Errorf("%s is %d, want %d", name, c.got, c.want)
		}
	}
}
