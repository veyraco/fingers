package main

import (
	"strings"
	"testing"

	"github.com/veyraco/fingers/sim/kernel"
)

// TestScenarios: the command knows both scenarios, and a planted bug is found and gives the command a failure.
func TestScenarios(t *testing.T) {
	var out strings.Builder
	if code := kernel.Main([]string{"-list"}, &out, scenarios()...); code != 0 {
		t.Fatalf("-list: exit code %d", code)
	}
	for _, name := range []string{kernel.ToyLeaseName, kernel.ToyLeasePlantedBug} {
		if !strings.Contains(out.String(), name) {
			t.Errorf("the list has no %s: %s", name, out.String())
		}
	}
	for name, fails := range map[string]bool{kernel.ToyLeaseName: false, kernel.ToyLeasePlantedBug: true} {
		out.Reset()
		if code := kernel.Main([]string{"-scenario", name, "-seeds", "200"}, &out, scenarios()...); (code != 0) != fails {
			t.Errorf("%s: exit code %d: %s", name, code, out.String())
		}
	}
}
