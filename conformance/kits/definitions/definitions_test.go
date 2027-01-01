package definitions

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/kits"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// The faults of a source.
const (
	changes    = "gives another text every time"
	otherError = "says something else while it is away"
	oldText    = "answers with what it held when a definition is gone"
	spreads    = "loses every manifest with one"
)

// broken is a source with one fault, around a good one.
type broken struct {
	port.Definitions
	fault string
	asked *int
	held  *answer
}

func (b broken) Parts(ctx context.Context, m port.ManifestRef) (port.StableParts, error) {
	parts, err := b.Definitions.Parts(ctx, m)
	switch {
	case b.fault == changes && err == nil:
		*b.asked++
		parts.Hash[0] += byte(*b.asked)
	case b.fault == otherError && err != nil:
		err = errors.New("no")
	case b.fault == oldText && err == nil:
		b.held.parts = parts
	case b.fault == oldText:
		return b.held.parts, nil
	}
	return parts, err
}

func (b broken) Model(ctx context.Context, m port.ManifestRef, c port.ConnectionRef) (port.ModelRecord, error) {
	record, err := b.Definitions.Model(ctx, m, c)
	switch {
	case b.fault == otherError && err != nil:
		err = errors.New("no")
	case b.fault == oldText && err == nil:
		b.held.model = record
	case b.fault == oldText:
		return b.held.model, nil
	}
	return record, err
}

// simulated runs the kit in the simulator, against the fake catalogue with one fault.
func simulated(t *testing.T, fault string, change func(*Subject)) kits.Report {
	t.Helper()
	w := kernel.New(1)
	rt := w.Runtime("kit")
	script, err := fake.NewScripted(fake.NewLimits())
	if err != nil {
		t.Fatal(err)
	}
	host, err := fake.NewHost(rt, script, fake.SampleTools()...)
	if err != nil {
		t.Fatal(err)
	}
	source := host.Definitions
	org := core.OrgID{15: 7}
	manifest := func(agent, job string) port.ManifestRef {
		m, err := source.Manifest(org, agent, job, fake.ModelOpenAI())
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	first, second := manifest(fake.AgentGardener, fake.JobTidy), manifest(fake.AgentLibrarian, fake.JobAnswer)
	asked, held := 0, &answer{}
	s := Subject{
		Runtime:  rt,
		Connect:  func() port.Definitions { return broken{source.Connect(rt), fault, &asked, held} },
		Manifest: first, Connection: fake.ModelOpenAI(), Other: &second,
		SetAway: source.SetAway,
		SetUnreadable: func(m port.ManifestRef, unreadable bool) {
			source.SetUnreadable(m, unreadable)
			if fault == spreads {
				source.SetUnreadable(second, unreadable)
			}
		},
	}
	if change != nil {
		change(&s)
	}
	var report *kits.Report
	rt.Go("kit", func() {
		r := Run(context.Background(), s)
		report = &r
	})
	if err := w.Run(time.Hour); err != nil {
		t.Fatal(err)
	}
	if report == nil {
		t.Fatal("the kit waits for something that never happens")
	}
	return *report
}

// The source of package fake, against which the engine is tested, keeps the rules.
func TestFakeSourcePasses(t *testing.T) {
	if r := simulated(t, "", nil); !r.OK() || len(r.Skipped) != 0 {
		t.Fatal(r)
	}
}

// A source with a fault does not pass, and the case that is there for the fault finds it.
func TestBrokenSourcesFail(t *testing.T) {
	for fault, found := range map[string]string{
		changes: "the same answer", otherError: "the source is away", oldText: "a definition cannot be read",
		spreads: "another manifest",
	} {
		r := simulated(t, fault, nil)
		if r.OK() || !slices.ContainsFunc(r.Findings, func(f kits.Finding) bool { return f.Case == found }) {
			t.Errorf("a source that %s was not found by %q: %s", fault, found, r)
		}
	}
}

// What the subject cannot do is skipped and said, and a subject without a source is not looked at.
func TestWhatTheKitCannotSee(t *testing.T) {
	r := simulated(t, "", func(s *Subject) { s.SetAway, s.SetUnreadable = nil, nil })
	if !r.OK() || len(r.Passed) != 1 || len(r.Skipped) != 3 {
		t.Error(r)
	}
	if r := simulated(t, "", func(s *Subject) { s.Other = nil }); !r.OK() || len(r.Skipped) != 1 {
		t.Error(r)
	}
	if r := Run(t.Context(), Subject{Runtime: core.NewRuntime()}); r.OK() {
		t.Error(r)
	}
}
