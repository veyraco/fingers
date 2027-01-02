package approvals

import (
	"context"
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
	once    = "gives each yes once"
	endless = "leaves the end of a yes out"
	forgets = "ends the yeses at every park"
	keeps   = "ends no yes at a refusal of the rights"
	mixes   = "gives the yeses of one run to all"
)

// faulty is the source of package fake with one fault.
type faulty struct {
	*fake.Approvals
	fault string
	gave  map[core.RunID]bool
	all   *[]port.Yes
}

func (f faulty) Approved(ctx context.Context, rc port.RunContext) ([]port.Yes, error) {
	yeses, err := f.Approvals.Approved(ctx, rc)
	switch f.fault {
	case once:
		if f.gave[rc.Run] {
			return nil, nil
		}
		f.gave[rc.Run] = len(yeses) > 0
	case endless:
		for i := range yeses {
			yeses[i].Until = time.Time{}
		}
	case mixes:
		return *f.all, nil
	}
	return yeses, err
}

// simulated runs the kit in the simulator, against the fake list with one fault.
func simulated(t *testing.T, fault string) kits.Report {
	t.Helper()
	w := kernel.New(1)
	rt := w.Runtime("kit")
	list, gave, all, runs := fake.NewApprovals(), map[core.RunID]bool{}, []port.Yes(nil), byte(0)
	s := Subject{
		Runtime: rt,
		Connect: func() Source { return faulty{list, fault, gave, &all} },
		NewRun: func() port.RunContext {
			runs++
			return port.RunContext{Org: core.OrgID{15: 7}, Run: core.RunID{15: runs}}
		},
		Say: func(rc port.RunContext, yes port.Yes) {
			all = append(all, yes)
			list.Say(rc, yes)
		},
		Park: func(rc port.RunContext, why core.ParkReason) {
			switch {
			case fault == forgets:
				why = core.ParkApproval
			case fault == keeps && why == core.ParkNeedsApprovalAgain:
				return
			}
			list.Parked(rc.Org, rc.Run, why)
		},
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
	if r := simulated(t, ""); !r.OK() || len(r.Passed) != 5 || len(r.Skipped) != 0 {
		t.Fatal(r)
	}
}

// A source with a fault does not pass, and the case that is there for the fault finds it.
func TestBrokenSourcesFail(t *testing.T) {
	for fault, found := range map[string]string{
		once: "the same answer", endless: "digest and end", forgets: "a service was away", keeps: "every other park",
		mixes: "another run",
	} {
		r := simulated(t, fault)
		if r.OK() || !slices.ContainsFunc(r.Findings, func(f kits.Finding) bool { return f.Case == found }) {
			t.Errorf("a source that %s was not found by %q: %s", fault, found, r)
		}
	}
}

// A subject that cannot be asked is not looked at.
func TestAnUnusableSubject(t *testing.T) {
	if r := Run(t.Context(), Subject{Runtime: core.NewRuntime()}); r.OK() {
		t.Error(r)
	}
}
