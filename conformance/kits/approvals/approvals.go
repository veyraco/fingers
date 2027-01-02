// Package approvals is the conformance kit for the source of the yeses: what a host gives the engine as the yeses to the
// calls of a run (lifecycle.Approvals). The rules are in docs/architecture/turn.md, "What the source of the yeses must do";
// the number of a finding is the number of the rule.
//
// The kit plays a person who says yes and the store that parks a run. It never looks at the wait for an answer, and it cannot
// see whether the host keeps its own yeses apart from those of people.
package approvals

import (
	"context"
	"slices"
	"time"

	"github.com/veyraco/fingers/conformance/kits"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// Source is the method of lifecycle.Approvals.
type Source interface {
	Approved(ctx context.Context, rc port.RunContext) ([]port.Yes, error)
}

// Subject is the source under test.
type Subject struct {
	// Runtime gives the kit its time.
	Runtime core.Runtime
	// Connect returns the source as a new engine copy sees it, with nothing of it held from before.
	Connect func() Source
	// NewRun returns a run that the host knows, that never parked and has no yes. Two runs differ.
	NewRun func() port.RunContext
	// Say notes the yes of a person to a call of the run.
	Say func(rc port.RunContext, yes port.Yes)
	// Park parks the run for a reason, as the store of the runs does, and gives it its place again.
	Park func(rc port.RunContext, why core.ParkReason)
}

// Run plays every case against the subject.
func Run(ctx context.Context, s Subject) kits.Report {
	if s.Runtime == nil || s.Connect == nil || s.NewRun == nil || s.Say == nil || s.Park == nil {
		return kits.Unusable("it needs a runtime, a way to connect, runs, a person and parks")
	}
	return kits.Play([]kits.Case{
		{Rule: 1, Name: "the same answer", Play: func(n *kits.Notes) { s.same(ctx, n) }},
		{Rule: 2, Name: "digest and end", Play: func(n *kits.Notes) { s.exact(ctx, n) }},
		{Rule: 3, Name: "a service was away", Play: func(n *kits.Notes) { s.away(ctx, n) }},
		{Rule: 4, Name: "every other park", Play: func(n *kits.Notes) { s.others(ctx, n) }},
		{Rule: 5, Name: "another run", Play: func(n *kits.Notes) { s.apart(ctx, n) }},
	})
}

// lasts is how long the yeses of the kit count: longer than it runs.
const lasts = 24 * time.Hour

// yes returns a yes to the call with a number, which ends that many seconds later than the one with the number 0. Its end is a whole
// second, because a store may keep no smaller part.
func (s Subject) yes(number byte) port.Yes {
	return port.Yes{
		Digest: core.Digest{0: 0xfa, 31: number},
		Until:  s.Runtime.Now().Add(lasts + time.Duration(number)*time.Second).Truncate(time.Second),
	}
}

// expect asks a newly connected source and notes it when the yeses are not these, in any order.
func (s Subject) expect(ctx context.Context, n *kits.Notes, rc port.RunContext, when string, want ...port.Yes) {
	source := s.Connect()
	got, err := kits.Within(ctx, s.Runtime, kits.Patience, func(ctx context.Context) ([]port.Yes, error) {
		return source.Approved(ctx, rc)
	})
	if err != nil {
		n.Wrong("%s the yeses are not to be had: %v", when, err)
		return
	}
	left := slices.Clone(got)
	for _, yes := range want {
		at := slices.IndexFunc(left, func(y port.Yes) bool { return y.Digest == yes.Digest && y.Until.Equal(yes.Until) })
		if at < 0 {
			n.Wrong("%s a yes is missing, or has another digest or end: %d are there, want %d", when, len(got), len(want))
			return
		}
		left = slices.Delete(left, at, at+1)
	}
	if len(left) > 0 {
		n.Wrong("%s there are %d yeses too many", when, len(left))
	}
}

func (s Subject) same(ctx context.Context, n *kits.Notes) {
	rc, yes := s.NewRun(), s.yes(1)
	s.expect(ctx, n, rc, "before anybody said yes")
	s.say(rc, yes)
	s.expect(ctx, n, rc, "at first", yes)
	s.expect(ctx, n, rc, "the second time", yes)
}

func (s Subject) say(rc port.RunContext, yeses ...port.Yes) {
	for _, yes := range yeses {
		s.Say(rc, yes)
	}
}

// exact says yes to two calls, and to the second one twice: two equal calls need two.
func (s Subject) exact(ctx context.Context, n *kits.Notes) {
	rc, one, two := s.NewRun(), s.yes(1), s.yes(2)
	again := two
	again.Until = again.Until.Add(time.Minute)
	s.say(rc, one, two, again)
	s.expect(ctx, n, rc, "after three yeses", one, two, again)
}

// away parks twice: a service can be away again before the call started.
func (s Subject) away(ctx context.Context, n *kits.Notes) {
	rc, one, two := s.NewRun(), s.yes(1), s.yes(2)
	s.say(rc, one)
	s.Park(rc, core.ParkServiceDown)
	s.expect(ctx, n, rc, "after a park for a service", one)
	s.say(rc, two)
	s.Park(rc, core.ParkServiceDown)
	s.expect(ctx, n, rc, "after the second park for a service", one, two)
}

// others looks behind every other park, also when a service was away on either side of it.
func (s Subject) others(ctx context.Context, n *kits.Notes) {
	for why := core.ParkReason(1); why.Valid(); why++ {
		if why == core.ParkServiceDown {
			continue
		}
		rc, old, late := s.NewRun(), s.yes(1), s.yes(2)
		s.say(rc, old)
		s.Park(rc, core.ParkServiceDown)
		s.Park(rc, why)
		s.expect(ctx, n, rc, "after a park for "+why.String())
		s.say(rc, late)
		s.Park(rc, core.ParkServiceDown)
		s.expect(ctx, n, rc, "after a park for "+why.String()+", a new yes and a park for a service,", late)
	}
}

func (s Subject) apart(ctx context.Context, n *kits.Notes) {
	mine, other, yes := s.NewRun(), s.NewRun(), s.yes(1)
	s.say(mine, yes)
	s.expect(ctx, n, other, "for another run")
	s.Park(other, core.ParkApproval)
	s.expect(ctx, n, mine, "after another run parked", yes)
}
