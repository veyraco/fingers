package main

import (
	"strings"
	"testing"

	"github.com/veyraco/fingers/sim/kernel"
	engine "github.com/veyraco/fingers/sim/scenarios"
)

// TestScenarios: the command knows both scenarios of the kernel, and a planted bug is found and gives the command a failure.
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

// TestReplayLine: what a failure prints behind "replay: fingers-sim" are arguments that this command takes, and they show the same
// failure again.
func TestReplayLine(t *testing.T) {
	var out strings.Builder
	kernel.Main([]string{"-scenario", kernel.ToyLeasePlantedBug, "-seeds", "1000"}, &out, scenarios()...)
	_, line, found := strings.Cut(out.String(), "replay: fingers-sim ")
	if !found {
		t.Fatalf("no replay line in %s", out.String())
	}
	line, _, _ = strings.Cut(line, "\n")
	var again strings.Builder
	if code := kernel.Main(strings.Fields(line), &again, scenarios()...); code != kernel.ExitFailure {
		t.Errorf("%s: exit code %d: %s", line, code, again.String())
	}
}

// TestScenariosOfTheEngine: the command knows every scenario of the engine and replays a seed of it, so that the replay line of a
// failure in CI works.
func TestScenariosOfTheEngine(t *testing.T) {
	all := engine.All()
	if len(all) == 0 {
		t.Fatal("the engine has no scenarios")
	}
	for _, s := range all {
		var out strings.Builder
		if code := kernel.Main([]string{"-scenario", s.Name, "-seed", "1"}, &out, scenarios()...); code != kernel.ExitOK {
			t.Errorf("%s: exit code %d: %s", s.Name, code, out.String())
		}
	}
}
