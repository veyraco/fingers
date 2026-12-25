package main

import (
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
)

// The bound of 30 s holds from the death of a run's own copy, and that of the shards from the last death. A mix-up of the two
// would hide a run that waited too long.
func TestARunWaitsFromTheDeathOfItsOwnCopy(t *testing.T) {
	one, two, both := core.RunID{1}, core.RunID{2}, core.RunID{3}
	d := &deaths{runs: map[core.RunID]*lostRun{}}
	d.asked(5*time.Second, one) // before any death
	d.died(10*time.Second, []core.RunID{one, both})
	d.died(15*time.Second, []core.RunID{two, both}) // it had not come back, so it waits since the first
	d.asked(22*time.Second, one)
	d.asked(24*time.Second, one) // the next turn
	d.asked(27*time.Second, two)
	if n := d.missing(); n != 1 {
		t.Errorf("%d runs are missing, want 1", n)
	}
	d.asked(31*time.Second, both)
	own, last := d.waits()
	slices.Sort(own)
	slices.Sort(last)
	if want := []time.Duration{12 * time.Second, 12 * time.Second, 21 * time.Second}; !slices.Equal(own, want) {
		t.Errorf("from the own death: %v, want %v", own, want)
	}
	if want := []time.Duration{7 * time.Second, 12 * time.Second, 16 * time.Second}; !slices.Equal(last, want) {
		t.Errorf("from the last death: %v, want %v", last, want)
	}
}

// A number that does not fit its type would be cut without a word, and the result would be that of another installation.
func TestCheckRefusesWhatDoesNotFitItsType(t *testing.T) {
	for _, c := range []struct {
		shards, handover, copies int
		fits                     bool
	}{
		{1024, 64, 4, true}, {65535, 65535, 255, true}, {1, 1, 1, true}, {65536, 64, 4, false}, {1024, 65536, 4, false},
		{1024, 64, 256, false}, {0, 64, 4, false}, {1024, 0, 4, false}, {1024, 64, 0, false},
	} {
		o := options{shards: c.shards, handoverShards: c.handover, copies: c.copies}
		if err := o.check(); (err == nil) != c.fits {
			t.Errorf("%d and %d shards, %d copies: %v", c.shards, c.handover, c.copies, err)
		}
	}
}
