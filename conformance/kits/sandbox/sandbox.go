// Package sandbox is the conformance kit for a sandbox broker: the program that gives runs their sandboxes (FG2, FG38,
// FP3). The rules are in docs/architecture/sandbox.md, "What the broker must do"; the number of a finding is the number of
// the rule.
//
// The kit uses the broker as the engine does and learns what a command did from the files it left. So it runs three
// tools of tools/PROTOCOL.md in the sandbox: write, read and bash, the last one with echo and sleep only.
//
// Rule 2 (the sandbox opens the only connection, nothing connects to it) cannot be seen through port.SandboxBroker, and rule 7
// (a sandbox that nobody asks for) takes too long. Of rule 4 (saved files) the kit sees only that a new sandbox starts from
// them. The flags of a run are not covered yet.
package sandbox

import (
	"context"

	"github.com/veyraco/fingers/conformance/kits"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// Subject is the broker under test (FP3).
type Subject struct {
	// Runtime gives the kit its time. The broker must count the seconds of a sandbox on the same clock.
	Runtime core.Runtime
	// Connect returns the broker as a new engine copy sees it. The kit plays a change of the copy with two of them.
	Connect func() port.SandboxBroker
	// Run returns the context of a new run that the broker would give a sandbox.
	Run func() (port.RunContext, error)
	// Full makes the broker have no room for one more sandbox until the function that it returns is called. It is nil when
	// the subject cannot do that; the case of rule 13 is then skipped.
	Full func() (room func())
}

// Run plays every case against the subject. On a real clock it takes about ten seconds and the time to start sixteen
// sandboxes. It gives back every sandbox it knows.
func Run(ctx context.Context, s Subject) kits.Report {
	if s.Runtime == nil || s.Connect == nil || s.Run == nil {
		return kits.Unusable("it needs a runtime, a way to connect and a way to make a run")
	}
	return kits.Play(cases(ctx, s))
}
