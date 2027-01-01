// Package kits holds what the conformance kits share: a list of cases, and the report of what they found (FP3).
//
// A kit is run by another program against its own code, to prove that it keeps a contract of the engine. The kits are
// the packages below this one; conformance/README.md says how to run each. A kit reports what it found and fails no test
// by itself, so it works under go test, in a command, and inside a task of the simulator.
//
// Everything here takes time and concurrency from a core.Runtime only.
package kits

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// Patience is how long a kit waits for one answer, on the steady clock of the subject's runtime. After that it
// cancels the context of the call. It is a guess: long enough for a sandbox that has to be started.
const Patience = 2 * time.Minute

// Case is one case of a kit (FP3).
type Case struct {
	// Rule is the number of the rule in the document of the kit's contract.
	Rule int
	Name string
	// Skip says why the case does not apply to the subject. Play is not called then.
	Skip string
	Play func(*Notes)
}

// Notes collects what one case finds (FP3). It belongs to the task that plays the case; no other task writes to it.
type Notes struct{ texts []string }

// Wrong notes one broken promise. The case may go on.
func (n *Notes) Wrong(format string, args ...any) {
	n.texts = append(n.texts, fmt.Sprintf(format, args...))
}

// Finding is one promise that the subject broke (FP3).
type Finding struct {
	Rule int // zero when the subject could not be tested
	Case string
	Text string
}

// String returns the finding on one line.
func (f Finding) String() string {
	if f.Rule == 0 {
		return f.Case + ": " + f.Text
	}
	return fmt.Sprintf("rule %d, %s: %s", f.Rule, f.Case, f.Text)
}

// Skipped is a case that did not apply, and why (FP3).
type Skipped struct{ Case, Why string }

// Report is what a kit found (FP3).
type Report struct {
	Findings []Finding
	Passed   []string // the names of the cases without a finding
	Skipped  []Skipped
}

// OK reports whether the subject keeps every rule that was looked at. A report without a passed case is not OK: a
// kit that looked at nothing has proved nothing.
func (r Report) OK() bool { return len(r.Findings) == 0 && len(r.Passed) > 0 }

// String returns the whole report, one line for each finding and each case. What was skipped is always there, so that
// nobody takes it for proved.
func (r Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d findings, %d cases passed, %d skipped", len(r.Findings), len(r.Passed), len(r.Skipped))
	for _, f := range r.Findings {
		fmt.Fprintf(&b, "\n  WRONG   %s", f)
	}
	for _, name := range r.Passed {
		fmt.Fprintf(&b, "\n  passed  %s", name)
	}
	for _, s := range r.Skipped {
		fmt.Fprintf(&b, "\n  skipped %s: %s", s.Case, s.Why)
	}
	return b.String()
}

// Play plays the cases one after another.
func Play(cases []Case) Report {
	var r Report
	for _, c := range cases {
		if c.Skip != "" {
			r.Skipped = append(r.Skipped, Skipped{Case: c.Name, Why: c.Skip})
			continue
		}
		n := &Notes{}
		c.Play(n)
		for _, text := range n.texts {
			r.Findings = append(r.Findings, Finding{Rule: c.Rule, Case: c.Name, Text: text})
		}
		if len(n.texts) == 0 {
			r.Passed = append(r.Passed, c.Name)
		}
	}
	return r
}

// Unusable is the report on a subject that cannot be tested as it was given.
func Unusable(format string, args ...any) Report {
	return Report{Findings: []Finding{{Case: "the subject", Text: fmt.Sprintf(format, args...)}}}
}

// Within runs one call with a context that ends after limit on the clock of rt.
func Within[T any](ctx context.Context, rt core.Runtime, limit time.Duration, call func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := rt.After(limit, cancel)
	defer stop()
	return call(ctx)
}

// SameResult reports whether two results differ in nothing but their status: a repeated call may say that it is one.
// Empty and absent are the same, because a transport may not know the difference.
func SameResult(a, b port.ToolResult) bool { return reflect.DeepEqual(plain(a), plain(b)) }

func plain(r port.ToolResult) port.ToolResult {
	r.Status = 0
	r.Leaving = false // the sandbox can begin to leave between the first answer and the repeated one
	if len(r.Body) == 0 {
		r.Body = nil
	}
	if len(r.Hosts) == 0 {
		r.Hosts = nil
	}
	if len(r.Content) == 0 {
		r.Content = nil
	}
	if len(r.Details) == 0 {
		r.Details = nil
	}
	return r
}
