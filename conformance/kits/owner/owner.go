// Package owner is the conformance kit for the owner of a changing tool: a program that makes a change for the engine
// and must make it at most once (FG32, FG33, FG59, RC26, FP3). An owner that passes may declare its tools as
// repeatable with a key. The seven rules are in docs/architecture/tools-and-changes.md, "What the owner of a tool must
// do"; the number of a finding is the number of the rule.
//
// The kit sees an owner from outside: its answers, and how often something was really changed. It cannot see whether the
// key and the change are stored in one transaction. The owner has to test that itself, by stopping between the two.
package owner

import (
	"bytes"
	"context"
	"time"

	"github.com/veyraco/fingers/conformance/kits"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// Forever is the Window of an owner that never forgets a key (RC26).
const Forever time.Duration = -1

// Client is the way to the owner under test: what the tool gateway calls (FG32, FG59). Both methods end when their
// context ends. An error means that no answer came; a refusal is a result with its status.
type Client interface {
	// Execute hands one changing call to the owner.
	Execute(ctx context.Context, c Call) (port.ToolResult, error)
	// CloseKey asks what became of a key and closes it.
	CloseKey(ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error)
}

// Call is a changing call as it reaches its owner (FG32, GR246).
type Call struct {
	Key       [core.ToolKeyBytes]byte // core.ToolKey.Bytes
	Digest    core.Digest             // core.DigestOf(Tool, Arguments)
	Epoch     core.Epoch              // the epoch inside the key once more
	Tool      string
	Arguments []byte // canonical JSON
}

// Tool is a changing tool of the owner that the kit may call (FG32).
type Tool struct {
	Name string
	// Arguments returns the arguments, as a JSON object, of a call that changes the target. A target is a word of lower-case
	// letters, digits and hyphens, at most 64 bytes long, that was never used before. Every such call must succeed,
	// unless it is one of Subject.Failing.
	Arguments func(target string) []byte
}

// Outside is a tool that passes its call on to an outside system (FG33).
type Outside struct {
	Tool
	// Silence makes the outside system give no answer from now on, or answer again. A silent system may have made the
	// change or not. Tools that change something inside must not notice.
	Silence func(silent bool)
}

// Subject is the owner under test and what the kit needs to know about it (FP3).
type Subject struct {
	// Runtime gives the kit its time. The owner must measure its window on the same clock: after Runtime.Sleep(d) the
	// owner is d older. conformance/README.md shows a runtime that jumps instead of waiting.
	Runtime core.Runtime
	Client  Client
	// Org is an organization that the owner knows. The kit makes the ids of its runs.
	Org core.OrgID
	// Other is a second organization that the owner knows and for which Inside works too. It is zero for an owner that
	// serves only one.
	Other core.OrgID
	// Inside is a tool that changes something of the owner itself.
	Inside Tool
	// Failing is a tool whose every call reaches the owner, fails there and changes nothing, for example because it names a
	// record that does not exist. It may be Inside with other arguments. It is nil for an owner whose calls never fail.
	Failing *Tool
	// Outside is nil for an owner that never calls an outside system.
	Outside *Outside
	// Window is how long the owner remembers a key, or Forever.
	Window time.Duration
	// Changes counts how often a target was really changed. It must look at what was changed (rows, messages that
	// arrived), not at what the owner answered.
	Changes func(tool, target string) (int, error)
}

// Run plays every case against the subject. It takes a little longer than three windows on the subject's clock.
func Run(ctx context.Context, s Subject) kits.Report {
	switch {
	case s.Runtime == nil || s.Client == nil || s.Changes == nil:
		return kits.Unusable("it needs a runtime, a client and a way to count changes")
	case s.Org.IsZero():
		return kits.Unusable("it needs an organization")
	case s.Other == s.Org:
		return kits.Unusable("the second organization is the first one")
	case s.Window <= 0 && s.Window != Forever:
		return kits.Unusable("it needs a window; an owner that never forgets a key says owner.Forever")
	case s.Outside != nil && s.Outside.Silence == nil:
		return kits.Unusable("an outside tool needs a way to make its outside system silent")
	}
	tools := []Tool{s.Inside}
	if s.Outside != nil {
		tools = append(tools, s.Outside.Tool)
	}
	if s.Failing != nil {
		tools = append(tools, *s.Failing)
	}
	for _, t := range tools {
		if t.Name == "" || t.Arguments == nil {
			return kits.Unusable("a tool needs a name and its arguments")
		}
		one, err := core.CanonicalJSON(t.Arguments("target-1"))
		if err != nil {
			return kits.Unusable("the arguments of %s: %v", t.Name, err)
		}
		two, err := core.CanonicalJSON(t.Arguments("target-2"))
		if err != nil {
			return kits.Unusable("the arguments of %s: %v", t.Name, err)
		}
		if one[0] != '{' || bytes.Equal(one, two) {
			return kits.Unusable("the arguments of %s must be an object that names the target", t.Name)
		}
	}
	return kits.Play(cases(ctx, s))
}
