package mem_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/runstate/mem"
)

// The reference model. It keeps no rows: a run is a state and a sum of held time, a change
// is a state. It says of each step whether it passes, and what the store must show after it.

type modelRun struct {
	id       core.RunID
	order    *modelOrder
	attempt  int16
	state    core.RunState
	reason   core.ParkReason
	outcome  core.Outcome
	due      time.Time
	since    time.Time // when the present stretch of held time began
	by       core.CopyID
	held     time.Duration // the closed stretches
	placed   time.Time     // when the run first got a place
	seq, ack int32
	changes  map[core.ToolKey]core.ChangeState
	turn     core.Turn
}

// holding reports whether the run holds a place.
func (r *modelRun) holding() bool { return r.state == core.RunPlaced || r.state == core.RunRunning }

type modelOrder struct {
	id    core.OrderID
	state core.OrderState
	runs  []*modelRun
	dones int // how often the order became done
}

// last returns the newest attempt, or nil.
func (o *modelOrder) last() *modelRun {
	if len(o.runs) == 0 {
		return nil
	}
	return o.runs[len(o.runs)-1]
}

type modelShard struct {
	holder core.CopyID
	epoch  core.Epoch
	taken  time.Time // when the holder took it

	before      core.CopyID // the last one that gave it away or lost it
	beforeEpoch core.Epoch
	released    time.Time // when it was given away; zero when it was lost
}

// grant is what the model says the holder of a shard was given.
func (s *modelShard) grant(i int) runstate.ShardGrant {
	return runstate.ShardGrant{
		Shard: core.RunShard(i), Epoch: s.epoch, Previous: s.before, PreviousEpoch: s.beforeEpoch,
		TakenAt: s.taken, ReleasedAt: s.released,
	}
}

type model struct {
	rng    *rand.Rand
	clock  *testClock
	db     *mem.Database
	st     *mem.Store
	copies []core.CopyID
	shards []modelShard
	leases map[core.CopyID]time.Time
	grace  time.Time
	orders []*modelOrder
	runs   []*modelRun
	fences []core.Fence // every fence that was ever given
	nextID uint64
}

const (
	modelShards = 3
	modelOrders = 5
)

func newModel(seed uint64) *model {
	clock := &testClock{}
	db := mem.New(clock, modelShards)
	return &model{
		rng:    rand.New(rand.NewPCG(seed, 11)),
		clock:  clock,
		db:     db,
		st:     db.Connect(host{Runtime: core.NewRuntime()}),
		copies: []core.CopyID{copyA, copyB, copyC},
		shards: make([]modelShard, modelShards),
		leases: map[core.CopyID]time.Time{},
	}
}

func (m *model) overdue(id core.CopyID, now time.Time) bool { return !now.Before(m.leases[id]) }

// valid reports whether the fence holds in the model.
func (m *model) valid(f core.Fence) bool {
	s := m.shards[f.Shard]
	return s.holder != core.CopyID{} && s.holder == f.Copy && s.epoch == f.Epoch
}

// fence picks a fence for a run: most often the one that holds, else any that was given.
func (m *model) fence(r *modelRun) core.Fence {
	shard := core.ShardOf(r.id, modelShards)
	if len(m.fences) > 0 && m.rng.IntN(5) == 0 {
		return m.fences[m.rng.IntN(len(m.fences))]
	}
	return core.Fence{Shard: shard, Copy: m.shards[shard].holder, Epoch: m.shards[shard].epoch}
}

// covers reports whether the fence holds and covers the run.
func (m *model) covers(f core.Fence, r *modelRun) bool {
	return m.valid(f) && f.Shard == core.ShardOf(r.id, modelShards)
}

// agree compares an answer with what the model expects.
func agree(what string, got, want error) error {
	if want == nil && got != nil || !errors.Is(got, want) {
		return fmt.Errorf("%s gave %v, the model says %v", what, got, want)
	}
	return nil
}

// step does one random step on the store and in the model.
func (m *model) step() error {
	now := m.db.Now()
	if len(m.runs) == 0 || m.rng.IntN(10) < 4 {
		return m.outsideStep(now)
	}
	r := m.runs[m.rng.IntN(len(m.runs))]
	return m.runStep(now, r, m.fence(r))
}

// outsideStep does what happens around the runs: time, leases, shards, orders and places.
func (m *model) outsideStep(now time.Time) error {
	id := m.copies[m.rng.IntN(len(m.copies))]
	switch m.rng.IntN(10) {
	case 0, 1:
		m.clock.advance(time.Duration(m.rng.IntN(6000)) * time.Millisecond)
		return nil
	case 2, 3:
		until, at, err := m.st.RenewLease(ctx, runstate.LeaseInput{Copy: id, Length: lease})
		if err != nil || !at.Equal(now) || !until.Equal(now.Add(lease)) {
			return fmt.Errorf("RenewLease = %v, %v, %v", until, at, err)
		}
		m.leases[id] = until
		return nil
	case 4, 5:
		return m.claim(now, id, m.rng.IntN(modelShards+1))
	case 6:
		if len(m.fences) == 0 {
			return nil
		}
		f := m.fences[m.rng.IntN(len(m.fences))]
		var want error = runstate.ErrFenced
		if m.valid(f) {
			want = nil
			s := &m.shards[f.Shard]
			s.before, s.beforeEpoch, s.released = f.Copy, f.Epoch, now
			s.holder, s.taken = core.CopyID{}, time.Time{}
		}
		return agree("ReleaseShard", m.st.ReleaseShard(ctx, f), want)
	case 7:
		if m.rng.IntN(8) == 0 {
			m.db.ChangePrimary()
			m.grace = now.Add(runstate.PrimaryGrace)
		}
		return nil
	default:
		return m.place(now)
	}
}

func (m *model) claim(now time.Time, id core.CopyID, most int) error {
	grants, err := m.st.ClaimShards(ctx, id, most)
	if err != nil {
		return err
	}
	var want []runstate.ShardGrant
	if !m.overdue(id, now) && !now.Before(m.grace) {
		for i := range m.shards {
			s := &m.shards[i]
			if len(want) < most && (s.holder == core.CopyID{} || m.overdue(s.holder, now)) {
				if s.holder != (core.CopyID{}) {
					s.before, s.beforeEpoch, s.released = s.holder, s.epoch, time.Time{}
				}
				s.holder, s.epoch, s.taken = id, s.epoch+1, now
				want = append(want, s.grant(i))
				m.fences = append(m.fences, core.Fence{Shard: core.RunShard(i), Copy: id, Epoch: s.epoch})
			}
		}
	}
	if len(grants) != len(want) {
		return fmt.Errorf("ClaimShards gave %+v, the model says %+v", grants, want)
	}
	for i := range want {
		if grants[i] != want[i] {
			return fmt.Errorf("ClaimShards gave %+v, the model says %+v", grants[i], want[i])
		}
	}
	return nil
}

// place adds an order, opens a closed one again, gives one its next run, or gives a parked
// run its place back.
func (m *model) place(now time.Time) error {
	m.nextID++
	if len(m.orders) < modelOrders {
		o := &modelOrder{id: numbered[core.OrderID](m.nextID), state: core.OrderQueued}
		m.orders = append(m.orders, o)
		return m.db.AddOrder(runstate.OrderRow{Org: org, ID: o.id, State: core.OrderQueued})
	}
	o := m.orders[m.rng.IntN(len(m.orders))]
	last := o.last()
	if last != nil && last.state == core.RunParked {
		var want error = runstate.ErrState
		if o.state == core.OrderParked || o.state == core.OrderQueued {
			want = nil
			o.state = core.OrderRunning
			last.state, last.reason, last.due = core.RunPlaced, 0, time.Time{}
			last.since, last.by = now, m.shards[core.ShardOf(last.id, modelShards)].holder
		}
		return agree("ResumeRun", m.db.ResumeRun(org, last.id, nil), want)
	}
	if o.state == core.OrderNotFinished || o.state == core.OrderCancelled {
		o.state = core.OrderQueued
		return m.db.MoveOrder(org, o.id, core.OrderQueued)
	}
	id := numbered[core.RunID](m.nextID)
	var want error = runstate.ErrState
	if o.state == core.OrderQueued && (last == nil || last.state == core.RunEnded) {
		want = nil
		r := &modelRun{
			id: id, order: o, attempt: int16(len(o.runs) + 1), state: core.RunPlaced, since: now, placed: now,
			by: m.shards[core.ShardOf(id, modelShards)].holder, changes: map[core.ToolKey]core.ChangeState{},
		}
		o.state = core.OrderRunning
		o.runs, m.runs = append(o.runs, r), append(m.runs, r)
	}
	return agree("PlaceRun", m.db.PlaceRun(runstate.RunRow{Org: org, ID: id, Order: o.id}), want)
}

// open reports whether the run has an open stretch of held time: none opens without a holder.
func (r *modelRun) open() bool { return r.holding() && !r.by.IsZero() }

// own reports whether the present holder of the shard began the open stretch.
func (m *model) own(r *modelRun, f core.Fence) bool {
	return r.by == f.Copy && !r.since.Before(m.shards[f.Shard].taken)
}

// release ends the present stretch of held time.
func (r *modelRun) release(at time.Time) {
	if r.open() {
		r.held += at.Sub(r.since)
	}
}

// runStep does one step of the engine on a run.
func (m *model) runStep(now time.Time, r *modelRun, f core.Fence) error {
	covered := m.covers(f, r)
	// refuse says what a step gives that needs the fence and a condition.
	refuse := func(ok bool) error {
		switch {
		case !covered:
			return runstate.ErrFenced
		case !ok:
			return runstate.ErrState
		}
		return nil
	}
	switch m.rng.IntN(9) {
	case 0, 1:
		want := refuse(r.holding())
		_, err := m.st.BeginRun(ctx, f, org, r.id)
		if want == nil {
			// A run that had not begun holds no time of an earlier holder.
			if r.state == core.RunPlaced && !m.own(r, f) {
				r.since, r.by = now, f.Copy
			}
			r.state = core.RunRunning
		}
		return agree("BeginRun", err, want)
	case 2:
		return m.park(now, r, f, refuse)
	case 3:
		return m.end(now, r, f, refuse)
	case 4:
		return m.crash(now, r, f, refuse)
	case 5:
		return m.plan(r, f, refuse)
	case 6:
		return m.settle(r, f, refuse)
	case 7:
		var want error
		if r.state == core.RunEnded {
			want = runstate.ErrState
		} else {
			r.seq++
		}
		_, err := m.db.NoteSignal(org, r.id)
		return agree("NoteSignal", err, want)
	default:
		seq := int32(m.rng.IntN(int(r.seq) + 2))
		want := refuse(seq <= r.seq)
		if want == nil {
			r.ack = max(r.ack, seq)
		}
		return agree("AckSignals", m.st.AckSignals(ctx, f, org, r.id, seq), want)
	}
}

func (m *model) park(now time.Time, r *modelRun, f core.Fence, refuse func(bool) error) error {
	in := parkInput(r.order.id, r.id)
	in.Reason = []core.ParkReason{core.ParkApproval, core.ParkIdle}[m.rng.IntN(2)]
	if m.rng.IntN(2) == 0 {
		in.DueAt = now.Add(time.Duration(m.rng.IntN(5000)) * time.Millisecond)
	}
	repeat := r.state == core.RunParked && r.reason == in.Reason
	want := refuse(repeat || r.state == core.RunRunning && r.order.state == core.OrderRunning)
	if want == nil && !repeat {
		r.release(now)
		r.state, r.reason, r.due = core.RunParked, in.Reason, in.DueAt
		r.order.state = core.OrderParked
	}
	return agree("Park", m.st.Park(ctx, f, in), want)
}

func (m *model) end(now time.Time, r *modelRun, f core.Fence, refuse func(bool) error) error {
	in := runstate.EndInput{Org: org, Run: r.id, Order: r.order.id}
	switch m.rng.IntN(4) {
	case 0:
		in = doneInput(r.order.id, r.id)
	case 1:
		in.Outcome, in.OrderState = core.OutcomeFailed, core.OrderQueued
	case 2:
		in.Outcome, in.OrderState = core.OutcomeStopped, core.OrderCancelled
	default:
		in.Outcome, in.OrderState = core.OutcomeLimit, core.OrderNotFinished
	}
	var want error
	switch r.state {
	case core.RunEnded:
		want = refuse(r.outcome == in.Outcome)
	default: // running, parked, or placed and stopped before anybody began it; a finished run closes a parked order too
		want = refuse(true)
	}
	res, err := m.st.EndRun(ctx, f, in)
	if want == nil {
		if r.state != core.RunEnded {
			end := now
			if r.state == core.RunPlaced { // nobody has worked in it
				end = r.since
			}
			r.release(end)
			r.state, r.outcome, r.order.state = core.RunEnded, in.Outcome, in.OrderState
			if in.OrderState == core.OrderDone {
				r.order.dones++
			}
		}
		var spent time.Duration
		for _, a := range r.order.runs[:r.attempt] {
			spent += a.held
		}
		if err == nil && (res.SpentSeconds != int64(spent/time.Second) || res.AttemptsUsed != r.attempt) {
			return fmt.Errorf("EndRun gave %+v, the model says %v in %d attempts", res, spent, r.attempt)
		}
	}
	return agree("EndRun", err, want)
}

func (m *model) crash(now time.Time, r *modelRun, f core.Fence, refuse func(bool) error) error {
	dead := m.copies[m.rng.IntN(len(m.copies))] // also the caller: it can have taken its shard back
	// Between a while ago and a moment to come: a journal clock can run ahead.
	lastSign := now.Add(time.Duration(m.rng.IntN(9000)-8000) * time.Millisecond)
	want := refuse(r.holding())
	repeat := m.own(r, f)
	if want == nil && r.by.IsZero() {
		r.since, r.by = now, f.Copy // there is no interval: one opens and nothing is held
	} else if want == nil && !repeat {
		end := lastSign
		if end.Before(r.since) {
			end = r.since
		}
		if end.After(now) {
			end = now
		}
		if r.state == core.RunPlaced { // nobody has worked in it
			end = r.since
		}
		r.release(end)
		r.since, r.by = now, f.Copy
	}
	return agree("CrashInterval", m.st.CrashInterval(ctx, f, runstate.CrashInput{Org: org, Run: r.id, DeadCopy: dead, EndedAt: lastSign}), want)
}

func (m *model) plan(r *modelRun, f core.Fence, refuse func(bool) error) error {
	r.turn++
	turn := core.Turn(1 + m.rng.IntN(int(r.turn))) // often a turn that was planned before
	plans := []runstate.ChangePlan{
		change(r.order.id, r.id, f.Epoch, turn, 1, core.ScopeInside),
		change(r.order.id, r.id, f.Epoch, turn, 2, core.ScopeOutside),
	}[:1+m.rng.IntN(2)]
	want := refuse(r.state == core.RunRunning)
	out, err := m.st.PlanChanges(ctx, f, org, plans, runstate.Flags{})
	if want == nil && err == nil {
		for i, p := range plans {
			result := runstate.PlanExists
			if _, there := r.changes[p.Key]; !there {
				result = runstate.PlanWritten
				r.changes[p.Key] = core.ChangePlanned
			}
			if out[i].Result != result || out[i].Key != p.Key {
				return fmt.Errorf("PlanChanges gave %+v, the model says %d", out[i], result)
			}
		}
	}
	return agree("PlanChanges", err, want)
}

func (m *model) settle(r *modelRun, f core.Fence, refuse func(bool) error) error {
	key := core.ToolKey{Org: org, Run: r.id, Epoch: 1, Turn: core.Turn(1 + m.rng.IntN(int(r.turn)+1)), Call: 1}
	to := []core.ChangeState{core.ChangeDone, core.ChangeUnknown, core.ChangeRefused}[m.rng.IntN(3)]
	from, there := r.changes[key]
	want := refuse(from == to || from == core.ChangePlanned || from == core.ChangeUnknown)
	if !there && !errors.Is(want, runstate.ErrFenced) {
		want = runstate.ErrNotFound
	}
	if want == nil {
		r.changes[key] = to
	}
	return agree("SettleChange", m.st.SettleChange(ctx, f, org, key, to, ""), want)
}

// compare checks everything the store shows against the model, and the invariants that hold
// whatever the steps were.
func (m *model) compare() error {
	now := m.db.Now()
	for i, s := range m.db.Shards() {
		if s.Holder != m.shards[i].holder || s.Epoch != m.shards[i].epoch {
			return fmt.Errorf("shard %d is %+v, the model says %+v", i, s, m.shards[i])
		}
	}
	for _, id := range append([]core.CopyID{{}}, m.copies...) {
		var want []runstate.ShardGrant
		for i := range m.shards {
			if s := &m.shards[i]; s.holder == id && id != (core.CopyID{}) {
				want = append(want, s.grant(i))
			}
		}
		if held, shards, err := m.st.ShardsOf(ctx, id); err != nil || shards != modelShards || !slices.Equal(held, want) {
			return fmt.Errorf("ShardsOf %s gave %+v of %d, %v, the model says %+v", id, held, shards, err, want)
		}
	}
	for _, o := range m.orders {
		row, err := m.st.Order(ctx, org, o.id)
		if err != nil {
			return err
		}
		if row.State != o.state || row.State.Closed() == row.ClosedAt.IsZero() || (row.State == core.OrderDone) != (len(row.Evidence) > 0) {
			return fmt.Errorf("order %s is %+v, the model says %s", o.id, row, o.state)
		}
		if o.dones > 1 {
			return fmt.Errorf("order %s was done %d times", o.id, o.dones)
		}
		var held time.Duration
		for _, r := range o.runs {
			held += r.held
		}
		if spent, err := m.st.SpentSeconds(ctx, org, o.id); err != nil || spent != int64(held/time.Second) {
			return fmt.Errorf("order %s spent %d s, %v, the model says %v", o.id, spent, err, held)
		}
	}
	for _, r := range m.runs {
		if err := m.compareRun(now, r); err != nil {
			return fmt.Errorf("run %s: %w", r.id, err)
		}
	}
	return m.compareSweeps(now)
}

func (m *model) compareRun(now time.Time, r *modelRun) error {
	row, _ := m.db.Run(org, r.id)
	if row.State != r.state || row.ParkReason != r.reason && r.state == core.RunParked || row.Outcome != r.outcome || row.SignalSeq != r.seq || row.SignalApplied != r.ack {
		return fmt.Errorf("the store has %+v, the model says %+v", row, *r)
	}
	intervals := m.db.Intervals(org, r.id)
	var held time.Duration
	end := r.placed
	for i, iv := range intervals {
		if iv.StartedAt.Before(end) {
			return fmt.Errorf("interval %d begins before the one before it ended: %+v", i, intervals)
		}
		if iv.Open() && (i != len(intervals)-1 || !r.holding()) {
			return fmt.Errorf("interval %d is open in a run that is %s: %+v", i, r.state, intervals)
		}
		held += iv.Held()
		end = iv.EndedAt
	}
	if r.open() != (len(intervals) > 0 && intervals[len(intervals)-1].Open()) {
		return fmt.Errorf("a run that is %s has the intervals %+v", r.state, intervals)
	}
	if held != r.held || held > now.Sub(r.placed) {
		return fmt.Errorf("held for %v, the model says %v", held, r.held)
	}
	return nil
}

// compareSweeps reads every held shard page by page: each run that needs its holder comes
// exactly once.
func (m *model) compareSweeps(now time.Time) error {
	found := map[core.RunID]int{}
	for i, s := range m.shards {
		if s.holder == (core.CopyID{}) {
			continue
		}
		f := core.Fence{Shard: core.RunShard(i), Copy: s.holder, Epoch: s.epoch}
		var after runstate.RunCursor
		for {
			page, err := m.st.RunsOfShard(ctx, f, after, 2)
			if err != nil {
				return err
			}
			if len(page) == 0 {
				break
			}
			for _, row := range page {
				found[row.ID]++
				after = runstate.RunCursor{Org: row.Org, Run: row.ID}
			}
		}
	}
	for _, r := range m.runs {
		want := 0
		due := !r.due.IsZero() && !now.Before(r.due)
		if m.shards[core.ShardOf(r.id, modelShards)].holder != (core.CopyID{}) &&
			(r.holding() || r.state == core.RunParked && (due || r.seq > r.ack)) {
			want = 1
		}
		if found[r.id] != want {
			return fmt.Errorf("the sweeps found run %s %d times, want %d", r.id, found[r.id], want)
		}
	}
	return nil
}

func TestRandomStepsAgreeWithTheModel(t *testing.T) {
	const seeds, steps = 200, 400
	ended, crashed := 0, 0
	for seed := range uint64(seeds) {
		m := newModel(seed)
		for i := range steps {
			err := m.step()
			if err == nil {
				err = m.compare()
			}
			if err != nil {
				t.Fatalf("seed %d, step %d: %v", seed, i, err)
			}
		}
		for _, r := range m.runs {
			if r.state == core.RunEnded {
				ended++
			}
			for _, iv := range m.db.Intervals(org, r.id) {
				if iv.Cause == core.IntervalCrash {
					crashed++
				}
			}
		}
	}
	// The steps are random; this says that they reach the places the test is for.
	if ended < seeds || crashed < seeds {
		t.Errorf("only %d runs ended and %d intervals ended by a crash in %d seeds", ended, crashed, seeds)
	}
}
