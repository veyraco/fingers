package runstate

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
)

// at returns a time a number of seconds after a fixed moment.
func at(seconds float64) time.Time {
	return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Add(time.Duration(seconds * float64(time.Second)))
}

func TestOrderMakesOnlyTheMovesOfItsLife(t *testing.T) {
	const (
		notReleased = core.OrderNotReleased
		queued      = core.OrderQueued
		running     = core.OrderRunning
		parked      = core.OrderParked
		waiting     = core.OrderWaitingForProof
		done        = core.OrderDone
		notFinished = core.OrderNotFinished
		cancelled   = core.OrderCancelled
	)
	allowed := map[core.OrderState][]core.OrderState{
		notReleased: {queued, notFinished, cancelled},
		queued:      {running, notFinished, cancelled},
		running:     {notReleased, queued, parked, waiting, done, notFinished, cancelled},
		parked:      {queued, running, notFinished, cancelled},
		waiting:     {queued, done, notFinished, cancelled},
		done:        {},
		notFinished: {queued},
		cancelled:   {queued},
	}
	// Zero and the number after the last state are no states.
	for from := core.OrderState(0); from <= cancelled+1; from++ {
		for to := core.OrderState(0); to <= cancelled+1; to++ {
			want := false
			for _, s := range allowed[from] {
				want = want || s == to
			}
			if got := OrderMayMove(from, to); got != want {
				t.Errorf("OrderMayMove(%s, %s) = %v, want %v", from, to, got, want)
			}
		}
	}
}

func TestRunMakesOnlyTheMovesOfItsLife(t *testing.T) {
	allowed := map[[2]core.RunState]bool{
		{core.RunPlaced, core.RunRunning}: true,
		{core.RunPlaced, core.RunEnded}:   true, // stopped before anybody began it
		{core.RunRunning, core.RunParked}: true,
		{core.RunRunning, core.RunEnded}:  true,
		{core.RunParked, core.RunPlaced}:  true,
		{core.RunParked, core.RunEnded}:   true,
	}
	for from := core.RunState(0); from <= core.RunEnded+1; from++ {
		for to := core.RunState(0); to <= core.RunEnded+1; to++ {
			if got, want := RunMayMove(from, to), allowed[[2]core.RunState{from, to}]; got != want {
				t.Errorf("RunMayMove(%s, %s) = %v, want %v", from, to, got, want)
			}
		}
	}
}

func TestChangeMakesOnlyTheMovesOfItsLife(t *testing.T) {
	allowed := map[[2]core.ChangeState]bool{
		{core.ChangePlanned, core.ChangeDone}:    true,
		{core.ChangePlanned, core.ChangeUnknown}: true,
		{core.ChangePlanned, core.ChangeRefused}: true,
		{core.ChangeUnknown, core.ChangeDone}:    true,
		{core.ChangeUnknown, core.ChangeRefused}: true,
	}
	for from := core.ChangeState(0); from <= core.ChangeRefused+1; from++ {
		for to := core.ChangeState(0); to <= core.ChangeRefused+1; to++ {
			if got, want := ChangeMayMove(from, to), allowed[[2]core.ChangeState{from, to}]; got != want {
				t.Errorf("ChangeMayMove(%s, %s) = %v, want %v", from, to, got, want)
			}
		}
	}
}

func TestOnlyAFinishedRunMakesAnOrderDone(t *testing.T) {
	for o := core.Outcome(0); o <= core.OutcomeSuperseded+1; o++ {
		if got, want := OutcomeAllows(o, core.OrderDone), o == core.OutcomeFinished; got != want {
			t.Errorf("OutcomeAllows(%s, done) = %v, want %v", o, got, want)
		}
		again := o == core.OutcomeFailed || o == core.OutcomeSuperseded
		if got := OutcomeAllows(o, core.OrderQueued); got != again {
			t.Errorf("OutcomeAllows(%s, queued) = %v, want %v", o, got, again)
		}
		for _, s := range []core.OrderState{core.OrderNotReleased, core.OrderRunning, core.OrderParked} {
			if OutcomeAllows(o, s) {
				t.Errorf("a run that ended as %s left its order %s", o, s)
			}
		}
	}
}

func TestClosedOrderKeepsItsFirstClose(t *testing.T) {
	for _, first := range []core.OrderState{core.OrderDone, core.OrderNotFinished, core.OrderCancelled} {
		for want := core.OrderNotReleased; want <= core.OrderCancelled; want++ {
			if got, err := OrderAfterEnd(first, want); err != nil || got != first {
				t.Errorf("OrderAfterEnd(%s, %s) = %s, %v; want %s", first, want, got, err, first)
			}
		}
	}
	if _, err := OrderAfterEnd(core.OrderParked, core.OrderDone); !errors.Is(err, ErrState) {
		t.Errorf("a parked order became done: %v", err)
	}
}

func TestFenceHoldsOnlyForItsShardCopyAndEpoch(t *testing.T) {
	a, b := core.CopyID{1}, core.CopyID{2}
	held := ShardRow{Shard: 3, Holder: a, Epoch: 7}
	free := ShardRow{Shard: 3, Epoch: 7}
	for _, c := range []struct {
		name string
		row  ShardRow
		f    core.Fence
		want bool
	}{
		{"the holder", held, core.Fence{Shard: 3, Copy: a, Epoch: 7}, true},
		{"an old epoch", held, core.Fence{Shard: 3, Copy: a, Epoch: 6}, false},
		{"a later epoch", held, core.Fence{Shard: 3, Copy: a, Epoch: 8}, false},
		{"another copy", held, core.Fence{Shard: 3, Copy: b, Epoch: 7}, false},
		{"another shard", held, core.Fence{Shard: 4, Copy: a, Epoch: 7}, false},
		{"no copy on a free shard", free, core.Fence{Shard: 3, Epoch: 7}, false},
	} {
		if got := c.row.HeldBy(c.f); got != c.want {
			t.Errorf("%s: HeldBy = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestLeaseIsOverAtItsEnd(t *testing.T) {
	if LeaseOver(at(10), at(9.999)) {
		t.Error("a lease was over before its end")
	}
	if !LeaseOver(at(10), at(10)) || !LeaseOver(time.Time{}, at(0)) {
		t.Error("a lease went on after its end")
	}
}

func TestCrashEndStaysInsideTheInterval(t *testing.T) {
	for _, c := range []struct {
		name                         string
		started, lastSign, now, want float64
	}{
		{"last sign of life", 10, 14, 30, 14},
		{"died before the interval began", 10, 4, 30, 10},
		{"a journal clock that runs ahead", 10, 99, 30, 30},
		{"a store clock that was set back", 10, 14, 5, 10},
	} {
		if got := CrashEndAt(at(c.started), at(c.lastSign), at(c.now)); !got.Equal(at(c.want)) {
			t.Errorf("%s: the interval ends at %v, want %v", c.name, got, at(c.want))
		}
	}
}

func TestHeldTimeIsCutOnce(t *testing.T) {
	half := IntervalRow{StartedAt: at(0), EndedAt: at(1.5)}
	open := IntervalRow{StartedAt: at(5)}
	if open.Held() != 0 || !open.Open() {
		t.Error("an open interval counts already")
	}
	if got := WholeSeconds(half.Held() + half.Held() + open.Held()); got != 3 {
		t.Errorf("two intervals of 1.5 s are %d s, want 3", got)
	}
}

func TestNeedsHolder(t *testing.T) {
	now := at(100)
	for _, c := range []struct {
		name string
		row  RunRow
		want bool
	}{
		{"placed", RunRow{State: core.RunPlaced}, true},
		{"running", RunRow{State: core.RunRunning}, true},
		{"parked for good", RunRow{State: core.RunParked}, false},
		{"parked, not due", RunRow{State: core.RunParked, DueAt: at(101)}, false},
		{"parked and due", RunRow{State: core.RunParked, DueAt: now}, true},
		{"parked with a signal", RunRow{State: core.RunParked, SignalSeq: 2, SignalApplied: 1}, true},
		{"parked, signals applied", RunRow{State: core.RunParked, SignalSeq: 2, SignalApplied: 2}, false},
		{"ended with a late signal", RunRow{State: core.RunEnded, SignalSeq: 1}, false},
	} {
		if got := NeedsHolder(c.row, now); got != c.want {
			t.Errorf("%s: NeedsHolder = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestCheckEnd(t *testing.T) {
	good := EndInput{
		Org: core.OrgID{1}, Run: core.RunID{2}, Order: core.OrderID{3},
		Outcome: core.OutcomeFinished, OrderState: core.OrderDone, Evidence: []byte(`{"kind":2}`),
	}
	if err := CheckEnd(good); err != nil {
		t.Fatalf("a good end was refused: %v", err)
	}
	proof := good
	proof.Outcome, proof.OrderState, proof.Evidence = core.OutcomeWaitingForProof, core.OrderWaitingForProof, nil
	proof.DueAt, proof.DueKind = at(9), core.DueProofDeadline
	if err := CheckEnd(proof); err != nil {
		t.Fatalf("an end that waits for its proof was refused: %v", err)
	}
	for name, spoil := range map[string]func(in *EndInput){
		"done without evidence":       func(in *EndInput) { in.Evidence = nil },
		"evidence that is no JSON":    func(in *EndInput) { in.Evidence = []byte("yes") },
		"done by a limit":             func(in *EndInput) { in.Outcome = core.OutcomeLimit },
		"evidence without being done": func(in *EndInput) { in.Outcome, in.OrderState = core.OutcomeFailed, core.OrderNotFinished },
		"due action on a closed one":  func(in *EndInput) { in.DueAt, in.DueKind = at(9), core.DueReminder },
		"due time without a kind":     func(in *EndInput) { in.DueAt = at(9) },
		"due kind without a time":     func(in *EndInput) { in.DueKind = core.DueReminder },
		"no organization":             func(in *EndInput) { in.Org = core.OrgID{} },
		"no run":                      func(in *EndInput) { in.Run = core.RunID{} },
		"no order":                    func(in *EndInput) { in.Order = core.OrderID{} },
	} {
		in := good
		spoil(&in)
		if err := CheckEnd(in); !errors.Is(err, ErrInput) {
			t.Errorf("%s: %v, want ErrInput", name, err)
		}
	}
}

func TestCheckPark(t *testing.T) {
	good := ParkInput{
		Org: core.OrgID{1}, Run: core.RunID{2}, Order: core.OrderID{3},
		Reason: core.ParkApproval, OrderState: core.OrderParked,
	}
	if err := CheckPark(good); err != nil {
		t.Fatalf("a good park was refused: %v", err)
	}
	for name, spoil := range map[string]func(in *ParkInput){
		"no organization":         func(in *ParkInput) { in.Org = core.OrgID{} },
		"no run":                  func(in *ParkInput) { in.Run = core.RunID{} },
		"no order":                func(in *ParkInput) { in.Order = core.OrderID{} },
		"no reason":               func(in *ParkInput) { in.Reason = 0 },
		"order goes on running":   func(in *ParkInput) { in.OrderState = core.OrderRunning },
		"due kind without a time": func(in *ParkInput) { in.DueKind = core.DueReminder },
		"too many earlier changes": func(in *ParkInput) {
			in.Earlier = EarlierChanges{Keys: make([]core.ToolKey, MaxEarlier+1), Count: MaxEarlier + 1}
		},
		"earlier changes that are not counted": func(in *ParkInput) { in.Earlier.Keys = make([]core.ToolKey, 1) },
	} {
		in := good
		spoil(&in)
		if err := CheckPark(in); !errors.Is(err, ErrInput) {
			t.Errorf("%s: %v, want ErrInput", name, err)
		}
	}
}

func TestCheckPlans(t *testing.T) {
	org := core.OrgID{1}
	f := core.Fence{Copy: core.CopyID{9}, Epoch: 5}
	plan := func(call uint16) ChangePlan {
		return ChangePlan{
			Key:    core.ToolKey{Org: org, Run: core.RunID{2}, Epoch: 5, Turn: 1, Call: call},
			Tool:   "docs__write",
			Digest: core.Digest{1}, Scope: core.ScopeInside, Effect: core.EffectRepeatableWithKey,
		}
	}
	old := plan(3)
	old.Key.Epoch = 4
	if err := CheckPlans(f, org, []ChangePlan{plan(1), plan(2), old}); err != nil {
		t.Fatalf("good plans were refused: %v", err)
	}
	for name, spoil := range map[string]func(p *ChangePlan){
		"another organization":   func(p *ChangePlan) { p.Key.Org = core.OrgID{8} },
		"another run":            func(p *ChangePlan) { p.Key.Run = core.RunID{8} },
		"an epoch to come":       func(p *ChangePlan) { p.Key.Epoch = 6 },
		"no turn":                func(p *ChangePlan) { p.Key.Turn = 0 },
		"no call":                func(p *ChangePlan) { p.Key.Call = 0 },
		"the same key again":     func(p *ChangePlan) { p.Key.Call = 1 },
		"no tool":                func(p *ChangePlan) { p.Tool = "" },
		"no digest":              func(p *ChangePlan) { p.Digest = core.Digest{} },
		"a call that only reads": func(p *ChangePlan) { p.Effect = core.EffectReads },
		"no effect":              func(p *ChangePlan) { p.Effect = 0 },
		"no scope":               func(p *ChangePlan) { p.Scope = 0 },
	} {
		p := plan(2)
		spoil(&p)
		if err := CheckPlans(f, org, []ChangePlan{plan(1), p}); !errors.Is(err, ErrInput) {
			t.Errorf("%s: %v, want ErrInput", name, err)
		}
	}
	// Plans that agree with each other and still name nobody.
	nobody, nothing := plan(1), plan(1)
	nobody.Key.Org, nothing.Key.Run = core.OrgID{}, core.RunID{}
	if err := CheckPlans(f, core.OrgID{}, []ChangePlan{nobody}); !errors.Is(err, ErrInput) {
		t.Errorf("no organization: %v, want ErrInput", err)
	}
	if err := CheckPlans(f, org, []ChangePlan{nothing}); !errors.Is(err, ErrInput) {
		t.Errorf("no run: %v, want ErrInput", err)
	}
}

func TestCheckLease(t *testing.T) {
	for _, c := range []struct {
		name string
		in   LeaseInput
		want error
	}{
		{"a good lease", LeaseInput{Copy: core.CopyID{1}, Length: time.Second}, nil},
		{"no copy", LeaseInput{Length: time.Second}, ErrInput},
		{"no length", LeaseInput{Copy: core.CopyID{1}}, ErrInput},
		{"a length below zero", LeaseInput{Copy: core.CopyID{1}, Length: -time.Second}, ErrInput},
	} {
		if err := CheckLease(c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

func TestCheckCrash(t *testing.T) {
	f := core.Fence{Copy: core.CopyID{9}, Epoch: 5}
	good := CrashInput{Org: core.OrgID{1}, Run: core.RunID{2}, DeadCopy: core.CopyID{8}, EndedAt: at(3)}
	if err := CheckCrash(f, good); err != nil {
		t.Fatalf("a good crash was refused: %v", err)
	}
	// The caller gave the shard away and took it back: the open interval is its own.
	own := good
	own.DeadCopy = f.Copy
	if err := CheckCrash(f, own); err != nil {
		t.Errorf("a copy may not end its own old interval: %v", err)
	}
	for name, spoil := range map[string]func(in *CrashInput){
		"no organization":      func(in *CrashInput) { in.Org = core.OrgID{} },
		"no run":               func(in *CrashInput) { in.Run = core.RunID{} },
		"no dead copy":         func(in *CrashInput) { in.DeadCopy = core.CopyID{} },
		"no last sign of life": func(in *CrashInput) { in.EndedAt = time.Time{} },
	} {
		in := good
		spoil(&in)
		if err := CheckCrash(f, in); !errors.Is(err, ErrInput) {
			t.Errorf("%s: %v, want ErrInput", name, err)
		}
	}
}

func TestCheckSettle(t *testing.T) {
	for _, st := range []core.ChangeState{core.ChangeDone, core.ChangeUnknown, core.ChangeRefused} {
		if err := CheckSettle(st); err != nil {
			t.Errorf("settling as %s was refused: %v", st, err)
		}
	}
	// Zero and the number after the last state are no states.
	for _, st := range []core.ChangeState{0, core.ChangePlanned, core.ChangeRefused + 1} {
		if err := CheckSettle(st); !errors.Is(err, ErrInput) {
			t.Errorf("settling as %s: %v, want ErrInput", st, err)
		}
	}
}

// A sub-job is taken in only with the run that placed it, a run of the order above, and into the job tree of that order
// (FG49, FG58).
func TestCheckPlace(t *testing.T) {
	org, root, above, own := core.OrgID{1}, core.OrderID{1}, core.OrderID{2}, core.OrderID{3}
	parent, placer := OrderRow{Org: org, ID: above, RootOrder: root}, RunRow{Org: org, ID: core.RunID{2}, Order: above}
	sub := OrderRow{Org: org, ID: own, ParentOrder: above, ParentRun: placer.ID, RootOrder: root}
	for _, c := range []struct {
		name   string
		change func(o, parent *OrderRow, placer *RunRow)
		ok     bool
	}{
		{"a sub-job", func(*OrderRow, *OrderRow, *RunRow) {}, true},
		{"an order that no run placed", func(o, _ *OrderRow, _ *RunRow) { *o = OrderRow{Org: org, ID: own, RootOrder: own} }, true},
		{"no run", func(o, _ *OrderRow, _ *RunRow) { o.ParentRun = core.RunID{} }, false},
		{"a run that is not there", func(_, _ *OrderRow, r *RunRow) { *r = RunRow{} }, false},
		{"a run of another order", func(_, _ *OrderRow, r *RunRow) { r.Order = root }, false},
		{"a run of another organization", func(_, _ *OrderRow, r *RunRow) { r.Org = core.OrgID{2} }, false},
		{"another run", func(_, _ *OrderRow, r *RunRow) { r.ID = core.RunID{9} }, false},
		{"an order above that is not there", func(_, p *OrderRow, _ *RunRow) { *p = OrderRow{} }, false},
		{"an order above of another organization", func(_, p *OrderRow, _ *RunRow) { p.Org = core.OrgID{2} }, false},
		{"another tree", func(o, _ *OrderRow, _ *RunRow) { o.RootOrder = own }, false},
		{"a run and no order above", func(o, _ *OrderRow, _ *RunRow) { o.ParentOrder = core.OrderID{} }, false},
	} {
		o, p, r := sub, parent, placer
		c.change(&o, &p, &r)
		if err := CheckPlace(o, p, r); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrInput) {
			t.Errorf("%s: %v", c.name, err)
		}
	}

	for _, s := range []core.RunState{core.RunPlaced, core.RunRunning, core.RunParked, core.RunEnded} {
		placer.State = s
		if err := CheckPlace(sub, parent, placer); errors.Is(err, ErrPlacerEnded) != (s == core.RunEnded) || (err != nil) != (s == core.RunEnded) {
			t.Errorf("a run that is %s: %v", s, err)
		}
	}
}

// A closed sub-job is opened again only while the run that placed it has not ended (FG49, FG58, RC78).
func TestCheckMove(t *testing.T) {
	org := core.OrgID{1}
	placer := RunRow{Org: org, ID: core.RunID{2}, Order: core.OrderID{1}, State: core.RunParked}
	sub := OrderRow{Org: org, ID: core.OrderID{3}, ParentOrder: placer.Order, ParentRun: placer.ID, RootOrder: placer.Order, State: core.OrderCancelled}
	ended := func(_ *OrderRow, r *RunRow) { r.State = core.RunEnded }
	for _, c := range []struct {
		name   string
		change func(o *OrderRow, placer *RunRow)
		to     core.OrderState
		want   error
	}{
		{"the run is parked", func(*OrderRow, *RunRow) {}, core.OrderQueued, nil},
		{"the run works", func(_ *OrderRow, r *RunRow) { r.State = core.RunRunning }, core.OrderQueued, nil},
		{"the run has ended", ended, core.OrderQueued, ErrPlacerEnded},
		{"not finished, and the run has ended", func(o *OrderRow, r *RunRow) { o.State, r.State = core.OrderNotFinished, core.RunEnded }, core.OrderQueued, ErrPlacerEnded},
		{"the run is not there", func(_ *OrderRow, r *RunRow) { *r = RunRow{} }, core.OrderQueued, ErrPlacerEnded},
		{"no run is known", func(o *OrderRow, r *RunRow) { o.ParentRun, *r = core.RunID{}, RunRow{} }, core.OrderQueued, ErrPlacerEnded},
		{"no sub-job", func(o *OrderRow, r *RunRow) { o.ParentOrder, o.ParentRun, *r = core.OrderID{}, core.RunID{}, RunRow{} }, core.OrderQueued, nil},
		{"an open one is cancelled", func(o *OrderRow, r *RunRow) { o.State, r.State = core.OrderQueued, core.RunEnded }, core.OrderCancelled, nil},
		{"an open one is proved", func(o *OrderRow, r *RunRow) { o.State, r.State = core.OrderWaitingForProof, core.RunEnded }, core.OrderDone, nil},
		{"done", func(o *OrderRow, _ *RunRow) { o.State = core.OrderDone }, core.OrderQueued, ErrState},
	} {
		o, r := sub, placer
		c.change(&o, &r)
		if err := CheckMove(o, r, c.to); !errors.Is(err, c.want) || errors.Is(err, ErrPlacerEnded) != (c.want == ErrPlacerEnded) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	if err := CheckMove(sub, RunRow{}, core.OrderQueued); err == nil || !strings.Contains(err.Error(), "open the order above it again, or give the work anew") {
		t.Errorf("the refusal does not say what to do: %v", err)
	}
}

// The line of a run is whole or empty, and only an order that is neither the root order nor right below it is read (FG58).
func TestLineOf(t *testing.T) {
	away := errors.New("the store is away")
	id := func(n byte) core.OrderID { return core.OrderID{n} }
	// Order 1 is the root. Each order was placed by run 10 more than the number of the order above it.
	orders := map[core.OrderID]OrderRow{id(1): {ID: id(1), RootOrder: id(1)}}
	for n := byte(2); n <= 4; n++ {
		orders[id(n)] = OrderRow{ID: id(n), RootOrder: id(1), ParentOrder: id(n - 1), ParentRun: core.RunID{n + 9}}
	}
	without := func(n byte, change func(*OrderRow)) OrderRow { o := orders[id(n)]; change(&o); return o }
	run := core.RunID{99}
	for _, c := range []struct {
		name  string
		of    OrderRow
		err   error // of the store
		reads int
		want  core.RunLine
		fails bool
	}{
		{name: "the root order", of: orders[id(1)], want: core.RunLine{{Order: id(1), Run: run}}},
		{name: "a sub-job", of: orders[id(2)], want: core.RunLine{{Order: id(2), Run: run}, {Order: id(1), Run: core.RunID{11}}}},
		{name: "a sub-job of a sub-job", of: orders[id(3)], reads: 1,
			want: core.RunLine{{Order: id(3), Run: run}, {Order: id(2), Run: core.RunID{12}}, {Order: id(1), Run: core.RunID{11}}}},
		{name: "too deep", of: orders[id(4)], reads: 2},
		{name: "a placing run that is not known", of: without(2, func(o *OrderRow) { o.ParentRun = core.RunID{} })},
		{name: "no order above, and not the root", of: without(2, func(o *OrderRow) { o.ParentOrder = core.OrderID{} })},
		{name: "an order above that is gone", of: orders[id(3)], err: ErrNotFound, reads: 1},
		{name: "a store that is away", of: orders[id(3)], err: away, reads: 1, fails: true},
	} {
		reads := 0
		got, err := LineOf(run, c.of, func(id core.OrderID) (OrderRow, error) { reads++; return orders[id], c.err })
		if !slices.Equal(got, c.want) || (err != nil) != c.fails || c.fails && !errors.Is(err, away) || reads != c.reads {
			t.Errorf("%s: %v, %v after %d reads; want %v after %d", c.name, got, err, reads, c.want, c.reads)
		}
	}

	// The placing run of the order between is not known.
	got, err := LineOf(run, orders[id(3)], func(core.OrderID) (OrderRow, error) {
		return without(2, func(o *OrderRow) { o.ParentRun = core.RunID{} }), nil
	})
	if got != nil || err != nil {
		t.Errorf("a line with a hole: %v, %v", got, err)
	}
}

// Every change outside is a payment until its tool says no, or its owner says that it was never made (FG58).
func TestWhichChangesMayBePayments(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*ChangeRow)
		want   bool
	}{
		{"a payment", func(*ChangeRow) {}, true},
		{"no mark", func(c *ChangeRow) { c.Money = 0 }, true},
		{"not known", func(c *ChangeRow) { c.Money = core.MoneyNotKnown }, true},
		{"still planned", func(c *ChangeRow) { c.State = core.ChangePlanned }, true},
		{"nobody knows", func(c *ChangeRow) { c.State = core.ChangeUnknown }, true},
		{"no money", func(c *ChangeRow) { c.Money = core.MoneyNo }, false},
		{"refused", func(c *ChangeRow) { c.State = core.ChangeRefused }, false},
		{"inside", func(c *ChangeRow) { c.Scope = core.ScopeInside }, false},
		{"in the sandbox", func(c *ChangeRow) { c.Sandbox = true }, false},
	} {
		row := ChangeRow{Scope: core.ScopeOutside, State: core.ChangeDone, Money: core.MoneyYes}
		if c.change(&row); row.MayBePayment() != c.want {
			t.Errorf("%s: %t", c.name, !c.want)
		}
	}
}

// The end of a run takes every order along that this run placed and that is open or still has a run at work, whatever its outcome was, and no other one (FG49, FG58).
func TestTakenAlong(t *testing.T) {
	org, placer := core.OrgID{1}, core.RunID{2}
	ended := RunRow{Org: org, ID: placer, State: core.RunEnded, Outcome: core.OutcomeFailed}
	sub := OrderRow{Org: org, ID: core.OrderID{3}, ParentOrder: core.OrderID{1}, ParentRun: placer, RootOrder: core.OrderID{1}}
	attempt := func(s core.RunState) RunRow { return RunRow{Org: org, ID: core.RunID{4}, Order: sub.ID, State: s} }
	for _, c := range []struct {
		name   string
		state  core.OrderState
		newest RunRow
		change func(ended *RunRow, o *OrderRow)
		want   Along
	}{
		{"not released", core.OrderNotReleased, RunRow{}, nil, AlongCancel},
		{"in the queue", core.OrderQueued, RunRow{}, nil, AlongCancel},
		{"in the queue for another attempt", core.OrderQueued, attempt(core.RunEnded), nil, AlongCancel},
		{"waiting for its proof, its run has ended", core.OrderWaitingForProof, attempt(core.RunEnded), nil, AlongCancel},
		{"waiting for its proof, its run is parked", core.OrderWaitingForProof, attempt(core.RunParked), nil, AlongStop},
		{"placed", core.OrderRunning, attempt(core.RunPlaced), nil, AlongStop},
		{"running", core.OrderRunning, attempt(core.RunRunning), nil, AlongStop},
		{"parked", core.OrderParked, attempt(core.RunParked), nil, AlongStop},
		{"taken along before", core.OrderRunning, attempt(core.RunRunning), func(_ *RunRow, o *OrderRow) { o.PlacerEnded = true }, AlongStop},
		{"done", core.OrderDone, attempt(core.RunEnded), nil, AlongNot},
		{"not finished", core.OrderNotFinished, attempt(core.RunEnded), nil, AlongNot},
		{"cancelled", core.OrderCancelled, RunRow{}, nil, AlongNot},
		{"cancelled from outside, its run is placed", core.OrderCancelled, attempt(core.RunPlaced), nil, AlongStop},
		{"cancelled from outside, its run works", core.OrderCancelled, attempt(core.RunRunning), nil, AlongStop},
		{"cancelled from outside, its run is parked", core.OrderCancelled, attempt(core.RunParked), nil, AlongStop},
		{"cancelled from outside, its run has ended", core.OrderCancelled, attempt(core.RunEnded), nil, AlongNot},
		{"not finished from outside, its run works", core.OrderNotFinished, attempt(core.RunRunning), nil, AlongStop},
		{"done from outside, its run works", core.OrderDone, attempt(core.RunRunning), nil, AlongStop},
		{"cancelled from outside, its run works, placed by another run", core.OrderCancelled, attempt(core.RunRunning), func(_ *RunRow, o *OrderRow) { o.ParentRun = core.RunID{9} }, AlongNot},
		{"placed by another run", core.OrderQueued, RunRow{}, func(_ *RunRow, o *OrderRow) { o.ParentRun = core.RunID{9} }, AlongNot},
		{"of another organization", core.OrderQueued, RunRow{}, func(_ *RunRow, o *OrderRow) { o.Org = core.OrgID{9} }, AlongNot},
		{"an order that no run placed", core.OrderQueued, RunRow{}, func(r *RunRow, o *OrderRow) { r.ID, o.ParentRun = core.RunID{}, core.RunID{} }, AlongNot},
		{"the run is placed", core.OrderQueued, RunRow{}, func(r *RunRow, _ *OrderRow) { r.State = core.RunPlaced }, AlongNot},
		{"the run runs", core.OrderQueued, RunRow{}, func(r *RunRow, _ *OrderRow) { r.State = core.RunRunning }, AlongNot},
		{"the run is parked", core.OrderQueued, RunRow{}, func(r *RunRow, _ *OrderRow) { r.State = core.RunParked }, AlongNot},
	} {
		r, o := ended, sub
		if o.State = c.state; c.change != nil {
			c.change(&r, &o)
		}
		if got := TakenAlong(r, o, c.newest); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	for o := core.OutcomeFinished; o <= core.OutcomeSuperseded; o++ {
		r, open := ended, sub
		r.Outcome, open.State = o, core.OrderQueued
		if got := TakenAlong(r, open, RunRow{}); got != AlongCancel {
			t.Errorf("a run that ended as %s takes nothing along: %d", o, got)
		}
	}
}

// An order gets no place while an order below it is open or has a run at work: a root order looks at its whole tree, a sub-job at those right below it
// (FG49, FG58).
func TestHoldsPlaceBack(t *testing.T) {
	org, root, sub, below := core.OrgID{1}, core.OrderID{1}, core.OrderID{2}, core.OrderID{3}
	atRoot := OrderRow{Org: org, ID: root, RootOrder: root, State: core.OrderQueued}
	atSub := OrderRow{Org: org, ID: sub, ParentOrder: root, RootOrder: root, State: core.OrderRunning}
	atBelow := OrderRow{Org: org, ID: below, ParentOrder: sub, RootOrder: root, State: core.OrderRunning}
	other := OrderRow{Org: org, ID: core.OrderID{4}, RootOrder: core.OrderID{4}, State: core.OrderRunning}
	abroad := atSub
	abroad.Org = core.OrgID{9}
	beside := atSub
	beside.ID = core.OrderID{5}
	for _, c := range []struct {
		name     string
		o, other OrderRow
		want     bool
	}{
		{"a root order and its sub-job", atRoot, atSub, true},
		{"a root order and an order two levels below", atRoot, atBelow, true},
		{"a sub-job and the order below it", atSub, atBelow, true},
		{"a sub-job and the one beside it", atSub, beside, false},
		{"a sub-job and the order above it", atSub, atRoot, false},
		{"the lowest order and one above it", atBelow, atSub, false},
		{"a root order and itself", atRoot, atRoot, false},
		{"a root order and another tree", atRoot, other, false},
		{"another organization", atRoot, abroad, false},
	} {
		if got := HoldsPlaceBack(c.o, c.other, RunRow{}); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	for s := core.OrderNotReleased; s <= core.OrderCancelled; s++ {
		open := s != core.OrderDone && s != core.OrderNotFinished && s != core.OrderCancelled
		o := atSub
		if o.State = s; HoldsPlaceBack(atRoot, o, RunRow{}) != open {
			t.Errorf("a sub-job that is %s holds the place back: %v, want %v", s, !open, open)
		}
		for _, r := range []core.RunState{core.RunPlaced, core.RunRunning, core.RunParked, core.RunEnded} {
			newest, want := RunRow{Org: org, ID: core.RunID{6}, Order: o.ID, State: r}, open || r != core.RunEnded
			if got := HoldsPlaceBack(atRoot, o, newest); got != want {
				t.Errorf("a sub-job that is %s with a run that is %s holds the place back: %v, want %v", s, r, got, want)
			}
			if HoldsPlaceBack(o, atRoot, newest) || HoldsPlaceBack(atRoot, other, newest) {
				t.Errorf("a run that is %s holds a place back that is not above it", r)
			}
		}
	}
	if !errors.Is(ErrOpenBelow, ErrState) {
		t.Error("ErrOpenBelow is no ErrState")
	}
}

// An order whose placing run has ended goes on for nobody. It is cancelled where it would go on and where it was stopped; what it
// came to by itself stays (FG49).
func TestCloseWithAnEndedPlacer(t *testing.T) {
	for _, c := range []struct {
		outcome     core.Outcome
		want        core.OrderState // what the end asks for
		alone, gone core.OrderState // without and with the mark
	}{
		{core.OutcomeFinished, core.OrderDone, core.OrderDone, core.OrderDone},
		{core.OutcomeWaitingForProof, core.OrderWaitingForProof, core.OrderWaitingForProof, core.OrderCancelled},
		{core.OutcomeStopped, core.OrderNotFinished, core.OrderNotFinished, core.OrderCancelled},
		{core.OutcomeStopped, core.OrderCancelled, core.OrderCancelled, core.OrderCancelled},
		{core.OutcomeFailed, core.OrderQueued, core.OrderQueued, core.OrderCancelled},
		{core.OutcomeSuperseded, core.OrderQueued, core.OrderQueued, core.OrderCancelled},
		{core.OutcomeFailed, core.OrderNotFinished, core.OrderNotFinished, core.OrderNotFinished},
		{core.OutcomeLimit, core.OrderNotFinished, core.OrderNotFinished, core.OrderNotFinished},
	} {
		for marked, want := range map[bool]core.OrderState{false: c.alone, true: c.gone} {
			o := OrderRow{State: core.OrderRunning, PlacerEnded: marked}
			got, err := o.CloseWith(c.outcome, c.want)
			if err != nil || got != want {
				t.Errorf("%s asks for %s, marked %v: %s, %v; want %s", c.outcome, c.want, marked, got, err, want)
			}
			o.State = got
			if with := o.CancelledWithPlacer(); with != (marked && want == core.OrderCancelled) {
				t.Errorf("%s asks for %s, marked %v: cancelled with its placer is %v", c.outcome, c.want, marked, with)
			}
		}
	}
	closed := OrderRow{State: core.OrderDone, PlacerEnded: true}
	if got, err := closed.CloseWith(core.OutcomeStopped, core.OrderNotFinished); err != nil || got != core.OrderDone {
		t.Errorf("a closed order became %s, %v", got, err)
	}
}

// The end of a run that had done its work closes its order also when the run parked behind its close entry. The order
// of a parked run is parked, or not released while the run waits for a new quote, or queued once that quote is approved.
// No other outcome takes such an order there.
func TestCloseWithAParkedOrder(t *testing.T) {
	for _, state := range []core.OrderState{core.OrderParked, core.OrderNotReleased, core.OrderQueued} {
		parked := OrderRow{State: state}
		for outcome, want := range map[core.Outcome]core.OrderState{
			core.OutcomeFinished: core.OrderDone, core.OutcomeWaitingForProof: core.OrderWaitingForProof,
		} {
			if got, err := parked.CloseWith(outcome, want); err != nil || got != want {
				t.Errorf("%s: %s asks for %s: %s, %v", state, outcome, want, got, err)
			}
		}
		for _, outcome := range []core.Outcome{core.OutcomeStopped, core.OutcomeFailed, core.OutcomeLimit, core.OutcomeSuperseded} {
			if got, err := parked.CloseWith(outcome, core.OrderDone); err == nil {
				t.Errorf("%s: %s closed the order as %s", state, outcome, got)
			}
		}
	}
}

// A person answers one of two questions about a change (FG33): was it made, or, of one that was made and whose result is
// lost, go on without it. The second never says that the change was not made and brings no result, one answer is taken, and
// a command of a sandbox is never asked about.
func TestCheckDecision(t *testing.T) {
	waits := RunRow{State: core.RunParked, ParkReason: core.ParkChangeUnknown}
	unknown := ChangeRow{State: core.ChangeUnknown}
	lost := ChangeRow{State: core.ChangeDone, ResultLost: true}
	answered := ChangeRow{State: core.ChangeDone, ResultLost: true, ByPerson: true}
	command := ChangeRow{State: core.ChangeDone, ResultLost: true, Sandbox: true}
	for name, c := range map[string]struct {
		run    RunRow
		change ChangeRow
		made   bool
		result string
		want   error
	}{
		"an unknown change was made":          {run: waits, change: unknown, made: true, result: "r"},
		"an unknown change was not made":      {run: waits, change: unknown},
		"an unknown change without a result":  {run: waits, change: unknown, made: true, want: ErrInput},
		"go on without a lost result":         {run: waits, change: lost, made: true},
		"a lost result as not made":           {run: waits, change: lost, want: ErrInput},
		"a lost result that a person brings":  {run: waits, change: lost, made: true, result: "r", want: ErrInput},
		"a second answer":                     {run: waits, change: answered, made: true, want: ErrState},
		"a change that is done":               {run: waits, change: ChangeRow{State: core.ChangeDone}, made: true, want: ErrState},
		"a run that works":                    {run: RunRow{State: core.RunRunning}, change: lost, made: true, want: ErrState},
		"a run that waits for something else": {run: RunRow{State: core.RunParked, ParkReason: core.ParkApproval}, change: lost, made: true, want: ErrState},
		"a command of a sandbox":              {run: waits, change: command, made: true, want: ErrInput},
	} {
		if err := CheckDecision(c.run, c.change, c.made, c.result); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	for name, c := range map[string]struct {
		change ChangeRow
		want   bool
	}{
		"unknown":                   {change: unknown, want: true},
		"a lost result":             {change: lost, want: true},
		"answered":                  {change: answered},
		"done":                      {change: ChangeRow{State: core.ChangeDone}},
		"a command of a sandbox":    {change: command},
		"an unknown command":        {change: ChangeRow{State: core.ChangeUnknown, Sandbox: true}},
		"a change that was refused": {change: ChangeRow{State: core.ChangeRefused}},
	} {
		if got := Undecided(c.change); got != c.want {
			t.Errorf("%s: undecided is %v, want %v", name, got, c.want)
		}
	}
}

// A takeover is counted once under an epoch, and a run at the limit is not counted or taken up again.
func TestCountedTry(t *testing.T) {
	for name, c := range map[string]struct {
		tries        int16
		counted, now core.Epoch
		next         int16
		under        core.Epoch
		spent        bool
	}{
		"the first":                  {0, 0, 7, 1, 7, false},
		"a repeat in the same epoch": {1, 7, 7, 1, 7, false},
		"the next holder":            {1, 7, 8, 2, 8, false},
		"the last":                   {MaxTries - 1, 8, 9, MaxTries, 9, false},
		"a repeat of the last":       {MaxTries, 9, 9, MaxTries, 9, false},
		"at the limit":               {MaxTries, 9, 10, MaxTries, 9, true},
		"after it got further, anew": {0, 9, 10, 1, 10, false},
	} {
		next, under, spent := CountedTry(c.tries, c.counted, c.now)
		if next != c.next || under != c.under || spent != c.spent {
			t.Errorf("%s: %d under %d, spent %v", name, next, under, spent)
		}
	}
}

// Only a run that waits for the answer about its takeovers takes "go on".
func TestCheckGoOn(t *testing.T) {
	for name, c := range map[string]struct {
		state  core.RunState
		reason core.ParkReason
		ok     bool
	}{
		"it waits":                  {core.RunParked, core.ParkNoProgress, true},
		"answered already":          {core.RunPlaced, 0, false},
		"parked for another reason": {core.RunParked, core.ParkApproval, false},
		"ended":                     {core.RunEnded, core.ParkNoProgress, false},
	} {
		err := CheckGoOn(RunRow{State: c.state, ParkReason: c.reason})
		if c.ok != (err == nil) || !c.ok && !errors.Is(err, ErrState) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A standing request to close an order closes it where it would be tried again, and leaves finished work alone (FG11).
func TestCloseWithARequestToClose(t *testing.T) {
	o := OrderRow{State: core.OrderRunning, CloseCause: "stopped"}
	for _, c := range []struct {
		outcome core.Outcome
		want    core.OrderState
		closes  core.OrderState
	}{
		{core.OutcomeFailed, core.OrderQueued, core.OrderNotFinished},
		{core.OutcomeStopped, core.OrderNotFinished, core.OrderNotFinished},
		{core.OutcomeFinished, core.OrderDone, core.OrderDone},
		{core.OutcomeWaitingForProof, core.OrderWaitingForProof, core.OrderWaitingForProof},
	} {
		if got, err := o.CloseWith(c.outcome, c.want); err != nil || got != c.closes {
			t.Errorf("%s that asks for %s: %s, %v; want %s", c.outcome, c.want, got, err, c.closes)
		}
	}
}

// Nobody has worked in a run that had not begun, so a crash ends its stretch where it began (FG42).
func TestCrashEndOfARunThatHadNotBegun(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sign, now := start.Add(40*time.Second), start.Add(time.Minute)
	if got := CrashEndOf(core.RunPlaced, start, sign, now); !got.Equal(start) {
		t.Errorf("a placed run ends at %v, want its start", got)
	}
	if got := CrashEndOf(core.RunRunning, start, sign, now); !got.Equal(sign) {
		t.Errorf("a running run ends at %v, want the last sign of life", got)
	}
}
