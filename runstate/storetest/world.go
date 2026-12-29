package storetest

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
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

// Names used all over the tests.
var (
	ctx   = context.Background()
	org   = core.OrgID{0xa1}
	copyA = core.CopyID{0xc1}
	copyB = core.CopyID{0xc2}
	copyC = core.CopyID{0xc3}
)

const lease = 10 * time.Second

// world is a store with its clock and the platform's side of it. It records the orders and runs that a case
// adds, so that written can read back everything a case could have changed.
type world struct {
	t     *testing.T
	clock *testClock
	db    *recorder
	st    runstate.Store
	steps func() Writes
}

type orderID struct {
	org core.OrgID
	id  core.OrderID
}

type runID struct {
	org core.OrgID
	id  core.RunID
}

// recorder is the platform's side, with a note of every order and run that was added.
type recorder struct {
	Platform
	orders []orderID
	runs   []runID
}

func (r *recorder) AddOrder(row runstate.OrderRow) error {
	err := r.Platform.AddOrder(row)
	if err == nil {
		r.orders = append(r.orders, orderID{row.Org, row.ID})
	}
	return err
}

func (r *recorder) PlaceRun(row runstate.RunRow) error {
	err := r.Platform.PlaceRun(row)
	if err == nil {
		r.runs = append(r.runs, runID{row.Org, row.ID})
	}
	return err
}

func newWorld(t *testing.T, mk Maker, shards uint16) *world {
	t.Helper()
	clock := &testClock{}
	h := mk(t, clock, shards)
	return &world{t: t, clock: clock, db: &recorder{Platform: h.Platform}, st: h.Store, steps: h.Writes}
}

// counts reports whether the store offers its count of writes.
func (w *world) counts() bool { return w.steps != nil }

// writes returns the store's count of writes, or nothing when it offers none.
func (w *world) writes() Writes {
	if w.steps == nil {
		return Writes{}
	}
	return w.steps()
}

// written returns everything a step can write, as one text: the rows of every order and run that the case added,
// who holds which shard, and the count of writes when the store offers it. Two equal answers mean that nothing was
// written in between.
func (w *world) written() string {
	w.t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "writes %+v\nshards %+v\n", w.writes(), w.db.Shards())
	for _, o := range w.db.orders {
		row, err := w.st.Order(ctx, o.org, o.id)
		w.must(err)
		changes, err := w.st.ChangesOfOrder(ctx, o.org, o.id)
		w.must(err)
		fmt.Fprintf(&b, "order %+v\nchanges %+v\n", row, changes)
	}
	for _, r := range w.db.runs {
		row, err := w.st.Run(ctx, r.org, r.id)
		w.must(err)
		fmt.Fprintf(&b, "run %+v\nintervals %+v\n", row, w.db.Intervals(r.org, r.id))
	}
	return b.String()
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
		Evidence: []byte(`{"kind":2}`), LastEpoch: 1, LastNumber: 9,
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
	row, err := w.st.Run(ctx, org, r)
	if err != nil {
		w.t.Fatalf("run %s is gone: %v", r, err)
	}
	return row
}
