package main

import "testing"

func TestCheckRefusesARunWithoutATurn(t *testing.T) {
	for _, c := range []struct {
		turns, long int
		fits        bool
	}{{20, 200, true}, {1, 1, true}, {0, 200, false}, {20, 0, false}, {-1, 200, false}} {
		if err := (options{turns: c.turns, longTurns: c.long}).check(); (err == nil) != c.fits {
			t.Errorf("%d and %d turns: %v", c.turns, c.long, err)
		}
	}
}
