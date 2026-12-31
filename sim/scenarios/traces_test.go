//go:build !race

package scenarios

import (
	"fmt"
	"hash/fnv"
	"testing"

	"github.com/veyraco/fingers/sim/kernel"
)

// PROOF: one number per scenario that stands for the schedules of its first seeds.
func TestTraceNumbers(t *testing.T) {
	for _, s := range situations() {
		h := fnv.New64a()
		for seed := uint64(1); seed <= 200; seed++ {
			w := kernel.New(seed)
			s.scenario(setup{}, nil).Build(w)
			err := w.Run(s.until)
			fmt.Fprintln(h, seed, w.Fingerprint(), err == nil)
		}
		t.Errorf("TRACE %s %x", s.name, h.Sum64())
	}
}
