package runstate

import (
	"errors"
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
