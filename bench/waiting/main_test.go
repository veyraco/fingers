package main

import "testing"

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
