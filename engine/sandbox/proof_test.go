package sandbox

import (
	"testing"

	"github.com/veyraco/fingers/engine"
)

// TestProof runs each test with one deliberate fault. Every case has to fail. This file is taken out again.
func TestProof(t *testing.T) {
	for _, c := range []struct {
		fault string
		test  func(*testing.T)
	}{
		{"opened without need", TestJobs},
		{"no turns", TestOneSandboxForEachRun},
		{"no label", TestOneSandboxForEachRun},
		{"flags are not sent", TestFlagsComeFirst},
		{"flags are not given again", TestParkedRunComesBack},
		{"the turn waits", TestSaveInTheBackground},
		{"a save makes no way", TestFilesCannotBeSaved},
		{"no tenth", TestSandboxOfShortJob},
		{"a running command is idle", TestHoldTime},
		{"a lost run is touched", TestLostRunKeepsItsSandbox},
		{"a command runs again", TestLostSandbox},
		{"a command runs again", TestSandboxDiesInJob},
		{"no notice", TestSandboxDiesInJob},
		{"a new key", TestAnotherCopyFindsTheCommand},
		{"the gateway is asked", TestAnotherCopyFindsTheCommand},
		{"no second question", TestLostAnswer},
		{"no save at the end", TestRelease},
		{"no save at the end", TestParkedRunComesBack},
		{"an opening sandbox is forgotten", TestStopWhileOpening},
	} {
		t.Run(c.fault, func(t *testing.T) {
			engine.Fault = c.fault
			defer func() { engine.Fault = "" }()
			c.test(t)
		})
	}
}
