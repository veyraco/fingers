package mem_test

import (
	"context"
	"encoding/binary"
	"sync"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/runstate/mem"
)

// testClock is a clock that moves only when a test moves it.
type testClock struct {
	mu     sync.Mutex
	steady time.Duration
}

func (c *testClock) Now() time.Time {
	return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Add(c.Steady())
}

func (c *testClock) Steady() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.steady
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.steady += d
}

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

// Names used all over the tests.
var (
	ctx   = context.Background()
	org   = core.OrgID{0xa1}
	copyA = core.CopyID{0xc1}
	copyB = core.CopyID{0xc2}
	copyC = core.CopyID{0xc3}
)

const lease = 10 * time.Second

// world is a store with its clock and one connection.
type world struct {
	t     *testing.T
	clock *testClock
	db    *mem.Database
	st    *mem.Store
}

func newWorld(t *testing.T, shards uint16) *world {
	clock := &testClock{}
	db := mem.New(clock, shards)
	return &world{t: t, clock: clock, db: db, st: db.Connect(host{Runtime: core.NewRuntime()})}
}

// must stops the test on an error.
func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// renew renews the lease of a copy.
func (w *world) renew(id core.CopyID) {
	w.t.Helper()
	_, _, err := w.st.RenewLease(ctx, runstate.LeaseInput{Copy: id, Length: lease})
	w.must(err)
}

// take lets a copy claim every shard it can and returns its fence for shard 0.
func (w *world) take(id core.CopyID) core.Fence {
	w.t.Helper()
	w.renew(id)
	grants, err := w.st.ClaimShards(ctx, id, 1<<16)
	w.must(err)
	for _, g := range grants {
		if g.Shard == 0 {
			return core.Fence{Shard: 0, Copy: id, Epoch: g.Epoch}
		}
	}
	w.t.Fatalf("copy %s got no shard 0", id)
	return core.Fence{}
}

// numbered returns an id made from a number.
func numbered[T ~[16]byte](n uint64) T {
	var id [16]byte
	binary.BigEndian.PutUint64(id[8:], n)
	return T(id)
}

// order adds a queued order.
func (w *world) order(n uint64) core.OrderID {
	w.t.Helper()
	id := numbered[core.OrderID](n)
	w.must(w.db.AddOrder(runstate.OrderRow{Org: org, ID: id, State: core.OrderQueued, AttemptsAllowed: 2}))
	return id
}

// place gives an order a run.
func (w *world) place(o core.OrderID, n uint64) core.RunID {
	w.t.Helper()
	id := numbered[core.RunID](n)
	w.must(w.db.PlaceRun(runstate.RunRow{Org: org, ID: id, Order: o, Loop: core.LoopEngine, Manifest: []byte(`{"format":1}`)}))
	return id
}

// begin moves a run to running.
func (w *world) begin(f core.Fence, r core.RunID) {
	w.t.Helper()
	_, err := w.st.BeginRun(ctx, f, org, r)
	w.must(err)
}

// parkInput is a park for an approval.
func parkInput(o core.OrderID, r core.RunID) runstate.ParkInput {
	return runstate.ParkInput{Org: org, Run: r, Order: o, Reason: core.ParkApproval, OrderState: core.OrderParked, LastEpoch: 1, LastNumber: 4}
}

// doneInput is the end of a run whose proof is there.
func doneInput(o core.OrderID, r core.RunID) runstate.EndInput {
	return runstate.EndInput{
		Org: org, Run: r, Order: o, Outcome: core.OutcomeFinished, OrderState: core.OrderDone,
		Evidence: []byte(`{"kind":2}`), LastEpoch: 1, LastNumber: 9, Turns: 3,
	}
}

// change is a plan for one changing call.
func change(o core.OrderID, r core.RunID, e core.Epoch, turn core.Turn, call uint16, scope core.Scope) runstate.ChangePlan {
	return runstate.ChangePlan{
		Key:   core.ToolKey{Org: org, Run: r, Epoch: e, Turn: turn, Call: call},
		Order: o, RootOrder: o, Tool: "docs__write", Target: "doc/1",
		Digest: core.DigestOf("docs__write", []byte(`{}`)), Scope: scope, Effect: core.EffectRepeatableWithKey,
	}
}

// orderRow reads an order.
func (w *world) orderRow(o core.OrderID) runstate.OrderRow {
	w.t.Helper()
	row, err := w.st.Order(ctx, org, o)
	w.must(err)
	return row
}

// runRow reads a run.
func (w *world) runRow(r core.RunID) runstate.RunRow {
	w.t.Helper()
	row, ok := w.db.Run(org, r)
	if !ok {
		w.t.Fatalf("run %s is gone", r)
	}
	return row
}
