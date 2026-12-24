package scenarios

import (
	"testing"

	"github.com/veyraco/fingers/sim/kernel"
)

// many is the number of seeds of a scenario. The race detector looks at the memory, and for that a part of them is enough.
func many() int {
	switch {
	case raceEnabled:
		return 40
	case testing.Short():
		return 200
	}
	return 2000
}

// Every scenario keeps every rule over 2,000 seeds (FG30, GT6, GT8 to GT11, GT19), and its seeds lead to what it is about.
func TestScenarios(t *testing.T) {
	for _, s := range situations() {
		t.Run(s.name, func(t *testing.T) {
			seeds, led := many(), &tally{of: map[string]int{}}
			report := kernel.Explore(s.scenario(setup{}, led), kernel.Seeds(1, seeds), 0)
			t.Log(report, led.of)
			if !report.OK() {
				t.Fatal(report.Failures[0])
			}
			if raceEnabled {
				return
			}
			for what, oneIn := range s.reaches {
				if led.of[what] < seeds/oneIn {
					t.Errorf("%q happened in %d of %d seeds, want one in %d at least", what, led.of[what], seeds, oneIn)
				}
			}
		})
	}
}

// A run store that writes for a copy which lost its shard is found by the scenario of a copy that stands still (FG29). A build
// with the tag brokenfence fails in the same way.
func TestBrokenFenceIsFound(t *testing.T) {
	for _, s := range situations() {
		if s.name != "freeze" {
			continue
		}
		report := kernel.Explore(s.scenario(setup{planted: true}, nil), kernel.Seeds(1, many()), 0)
		t.Log(report)
		if report.OK() {
			t.Fatal("no seed finds that the fence is missing")
		}
		t.Log(report.Failures[0].Err)
	}
}

func TestNames(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range All() {
		if s.Name == "" || seen[s.Name] || s.Until <= 0 {
			t.Errorf("the scenario %q has no name of its own or no time", s.Name)
		}
		seen[s.Name] = true
	}
}
