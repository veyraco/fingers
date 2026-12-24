package scenarios

import (
	"context"
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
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
			seeds, led := many(), newTally()
			report := kernel.Explore(s.scenario(setup{}, led), kernel.Seeds(1, seeds), 0)
			t.Log(report, led.of, led.top)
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

// Every scenario finds a fault that breaks the rule it is about, so none of them is green because it cannot fail (FG30). The
// first one is a run store that writes for a copy which lost its shard (FG29). A build with the tag brokenfence has it everywhere.
func TestEveryScenarioFindsAFault(t *testing.T) {
	if raceEnabled {
		t.Skip("this looks at the scenarios, not at the memory")
	}
	forgets := setup{faults: faults{state: func(s runstate.Store) runstate.Store { return forgetful{s} }}}
	planted := map[string]setup{
		"freeze":       {planted: true},
		"kill":         forgets,
		"sleep":        forgets,
		"journal-lost": forgets,
		"primary":      forgets,
		"leases":       forgets,
		"close-storm":  forgets,
		"external":     forgets,
		"stop":         {faults: faults{deaf: true}},
		"sandbox-hold": {faults: faults{broker: func(b port.SandboxBroker) port.SandboxBroker { return empty{b} }}},
		"sandbox-save": {faults: faults{broker: func(b port.SandboxBroker) port.SandboxBroker { return &late{SandboxBroker: b} }}},
		"compaction":   {faults: faults{noPlan: true}},
		"shards":       {faults: faults{state: func(s runstate.Store) runstate.Store { return greedy{s} }}},
	}
	for _, s := range situations() {
		t.Run(s.name, func(t *testing.T) {
			fault, ok := planted[s.name]
			if !ok {
				t.Fatal("this scenario has no planted fault")
			}
			report := kernel.Explore(s.scenario(fault, nil), kernel.Seeds(1, 200), 0)
			t.Log(report)
			if report.Failed < 5 { // one lucky seed would be no proof
				t.Fatalf("%d of 200 seeds find the fault, want 5 at least", report.Failed)
			}
			t.Log(report.Failures[0].Err)
		})
	}
}

// forgetful is a run store that says yes to the end of a change and writes nothing (FG33).
type forgetful struct{ runstate.Store }

func (forgetful) SettleChange(context.Context, core.Fence, core.OrgID, core.ToolKey, core.ChangeState, string) error {
	return nil
}

// greedy is a run store that gives a copy every free shard, however many it asks for (FG48).
type greedy struct{ runstate.Store }

func (g greedy) ClaimShards(ctx context.Context, by core.CopyID, _ int) ([]runstate.ShardGrant, error) {
	return g.Store.ClaimShards(ctx, by, 1<<16)
}

// empty is a broker that opens every sandbox without the saved files (FG38).
type empty struct{ port.SandboxBroker }

func (e empty) Bind(ctx context.Context, rc port.RunContext, _ string) (port.SandboxRef, error) {
	return e.SandboxBroker.Bind(ctx, rc, "")
}

// late is a broker that answers a save with the name of the save before it (FG39).
type late struct {
	port.SandboxBroker
	name string
}

func (l *late) Save(ctx context.Context, sb port.SandboxRef, all bool) (string, error) {
	name, err := l.SandboxBroker.Save(ctx, sb, all)
	if err != nil {
		return "", err
	}
	before := l.name
	l.name = name
	return before, nil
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
