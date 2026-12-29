package mem_test

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/runstate/storetest"
)

// The shared cases of a run store, against this one. Beside them stand the cases that only this store has: its points,
// its counts of writes and how it is made.
func TestStore(t *testing.T) {
	storetest.Run(t, func(t *testing.T, clock core.Clock, shards uint16) storetest.Harness {
		db := mem.New(clock, shards)
		return storetest.Harness{
			Store:    db.Connect(host{Runtime: core.NewRuntime()}),
			Platform: db,
			Writes:   func() storetest.Writes { return storetest.Writes(db.Writes()) },
		}
	})
}

// PROOF, to be taken back: a store whose Run loses what the manifest says.
type dropsManifest struct{ runstate.Store }

func (s dropsManifest) Run(ctx context.Context, org core.OrgID, id core.RunID) (runstate.RunRow, error) {
	row, err := s.Store.Run(ctx, org, id)
	row.Manifest = []byte("{}")
	return row, err
}

func TestProofRunDropsManifest(t *testing.T) {
	storetest.Run(t, func(t *testing.T, clock core.Clock, shards uint16) storetest.Harness {
		db := mem.New(clock, shards)
		return storetest.Harness{
			Store:    dropsManifest{db.Connect(host{Runtime: core.NewRuntime()})},
			Platform: db,
			Writes:   func() storetest.Writes { return storetest.Writes(db.Writes()) },
		}
	})
}

// testClock is a clock that stands still.
type testClock struct{}

func (testClock) Now() time.Time        { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
func (testClock) Steady() time.Duration { return 0 }

// host is the runtime of one engine copy; onPoint is called at every point.
type host struct {
	core.Runtime
	onPoint func(name string)
}

func (h host) Point(name string) {
	if h.onPoint != nil {
		h.onPoint(name)
	}
}

var (
	ctx   = context.Background()
	org   = core.OrgID{0xa1}
	copyA = core.CopyID{0xc1}
)

// world is a store with one connection and a run that has begun on the only shard.
type world struct {
	t  *testing.T
	db *mem.Database
	st *mem.Store
	f  core.Fence
	o  core.OrderID
	r  core.RunID
}

func begunRun(t *testing.T) *world {
	t.Helper()
	db := mem.New(testClock{}, 1)
	w := &world{t: t, db: db, st: db.Connect(host{Runtime: core.NewRuntime()})}
	_, _, err := w.st.RenewLease(ctx, runstate.LeaseInput{Copy: copyA, Length: 10 * time.Second})
	w.must(err)
	grants, err := w.st.ClaimShards(ctx, copyA, 1)
	w.must(err)
	w.f = core.Fence{Shard: 0, Copy: copyA, Epoch: grants[0].Epoch}
	w.o, w.r = numbered[core.OrderID](1), numbered[core.RunID](1)
	w.must(db.AddOrder(runstate.OrderRow{Org: org, ID: w.o, State: core.OrderQueued, AttemptsAllowed: 2}))
	w.must(db.PlaceRun(runstate.RunRow{Org: org, ID: w.r, Order: w.o, Loop: core.LoopEngine, Manifest: []byte(`{"format":1}`)}))
	_, err = w.st.BeginRun(ctx, w.f, org, w.r)
	w.must(err)
	return w
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// numbered returns an id made from a number.
func numbered[T ~[16]byte](n uint64) T {
	var id [16]byte
	binary.BigEndian.PutUint64(id[8:], n)
	return T(id)
}

// doneInput is the end of a run whose proof is there.
func (w *world) doneInput() runstate.EndInput {
	return runstate.EndInput{
		Org: org, Run: w.r, Order: w.o, Outcome: core.OutcomeFinished, OrderState: core.OrderDone,
		Evidence: []byte(`{"kind":2}`), LastEpoch: 1, LastNumber: 9,
	}
}

// A copy that dies before the step has written nothing; one that dies after it has written
// and does not know it. The context stands for the death: it ends at the point.
func TestPointsLieAroundTheStep(t *testing.T) {
	for _, c := range []struct {
		point   string
		written bool
	}{
		{"runstate/EndRun", false},
		{"runstate/EndRun/answer", true},
	} {
		w := begunRun(t)
		dying, die := context.WithCancel(ctx)
		st := w.db.Connect(host{Runtime: core.NewRuntime(), onPoint: func(name string) {
			if name == c.point {
				w.db.Writes() // the lock is free at a point
				die()
			}
		}})
		if _, err := st.EndRun(dying, w.f, w.doneInput()); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v, want the error of the context", c.point, err)
		}
		if got := w.ended(); got != c.written {
			t.Errorf("%s: written = %v, want %v", c.point, got, c.written)
		}
	}
}

// FG28 budgets a run with about 14 writes. This is the dearest form of six changing calls:
// each in a turn of its own, two of them outside.
func TestRunWithSixChangesStaysInItsWriteBudget(t *testing.T) {
	w := begunRun(t)
	for i := range 6 {
		scope := core.ScopeInside
		if i < 2 {
			scope = core.ScopeOutside
		}
		p := runstate.ChangePlan{
			Key:   core.ToolKey{Org: org, Run: w.r, Epoch: w.f.Epoch, Turn: core.Turn(i + 1), Call: 1},
			Order: w.o, RootOrder: w.o, Tool: "docs__write", Target: "doc/1",
			Digest: core.DigestOf("docs__write", []byte(`{}`)), Scope: scope, Effect: core.EffectRepeatableWithKey,
		}
		_, err := w.st.PlanChanges(ctx, w.f, org, []runstate.ChangePlan{p}, runstate.Flags{})
		w.must(err)
		if scope == core.ScopeOutside {
			w.must(w.st.SettleChange(ctx, w.f, org, p.Key, core.ChangeDone, "ref"))
		}
	}
	_, err := w.st.EndRun(ctx, w.f, w.doneInput())
	w.must(err)
	if got := w.db.Writes(); got.Steps > 14 {
		t.Errorf("the run made %d writes, want at most 14 (%+v)", got.Steps, got)
	} else if got != (mem.Writes{Steps: 12, Rows: 16, Copy: 2}) {
		// The table in docs/architecture/ownership.md holds these numbers.
		t.Errorf("the run made other writes than the documents say: %+v", got)
	}
}

func TestNewRefusesAStoreWithoutShards(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a store without shards was made")
		}
	}()
	mem.New(testClock{}, 0)
}

// ended reports whether the run has ended.
func (w *world) ended() bool {
	row, ok := w.db.Run(org, w.r)
	return ok && row.State == core.RunEnded
}
