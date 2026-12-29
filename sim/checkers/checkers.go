package checkers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
	statemem "github.com/veyraco/fingers/runstate/mem"
)

// Began is the wall time at which every World begins.
var Began = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Installation is what the checkers read (FG30): the stores and the outside world of the copies, never a copy.
type Installation struct {
	DB      *statemem.Database
	Journal journal.Store
	Sealer  journal.Sealer
	Owner   *fake.Owner
	Claims  *Claims
	Files   *Files // nil: the runs have no sandbox
	// InSandbox reports whether a tool works in the sandbox. Such a call has no owner that could be asked.
	InSandbox func(tool string) bool
}

// Order is one order with the attempts that the platform placed for it, in order (FG16).
type Order struct {
	Org  core.OrgID
	ID   core.OrderID
	Runs []core.RunID
	// Asked is when the request to close the order was written into it, in the time of the store; zero: there was none.
	Asked time.Time
}

// attempt is one run as the stores show it.
type attempt struct {
	Installation
	row     runstate.RunRow
	stored  []journal.Entry // all, sealed
	entries []journal.Entry // the accepted ones, open
	changes []runstate.ChangeRow
	claims  []Claim
	held    []runstate.IntervalRow
	made    []fake.Change // what this run changed at the owner
}

// Check returns the first rule that a schedule broke, or nil (FG30, FG33, FG42, FG59). It may be called at any moment.
func (in Installation) Check(orders ...Order) error {
	quiet := in.DB.Connect(core.NewRuntime())
	if in.Files != nil && in.Files.broken != nil {
		return in.Files.broken
	}
	for i, o := range orders {
		ctx := context.Background()
		changes, err := quiet.ChangesOfOrder(ctx, o.Org, o.ID)
		if err != nil {
			return err
		}
		row, err := quiet.Order(ctx, o.Org, o.ID)
		if err != nil {
			return err
		}
		finished := 0
		var held time.Duration
		var newest runstate.RunRow
		for n, id := range o.Runs {
			a, err := in.attempt(o.Org, id, changes)
			if err == nil {
				err = a.check()
			}
			if err == nil {
				newest, err = a.row, notAfter(o.Asked, a.row.CreatedAt)
			}
			if err != nil {
				return fmt.Errorf("order %d, attempt %d: %w", i+1, n+1, err)
			}
			if a.row.Outcome == core.OutcomeFinished {
				finished++
			}
			for _, iv := range a.held {
				if !iv.Open() {
					held += iv.EndedAt.Sub(iv.StartedAt)
				}
			}
		}
		if err := served(o.Asked, row.State, newest); err != nil {
			return fmt.Errorf("order %d: %w", i+1, err)
		}
		if err := closedOnce(row, finished); err != nil {
			return fmt.Errorf("order %d: %w", i+1, err)
		}
		spent, err := quiet.SpentSeconds(ctx, o.Org, o.ID)
		if err != nil {
			return err
		}
		if err := paid(held, spent); err != nil {
			return fmt.Errorf("order %d: %w", i+1, err)
		}
	}
	return nil
}

// notAfter checks that no work begins on an order after a request to close it stood: no attempt is placed then.
func notAfter(asked, placed time.Time) error {
	if !asked.IsZero() && placed.After(asked) {
		return fmt.Errorf("it began %v after a request to close the order", placed.Sub(asked))
	}
	return nil
}

// served checks that an order with a request to close does not stand in the queue once no attempt of it lives.
func served(asked time.Time, state core.OrderState, newest runstate.RunRow) error {
	if !asked.IsZero() && state == core.OrderQueued && (newest.ID.IsZero() || newest.State == core.RunEnded) {
		return errors.New("it is queued again after a request to close it")
	}
	return nil
}

// paid checks that an order is told the time in which its attempts held their places, and no other (FG42).
func paid(held time.Duration, spent int64) error {
	if want := runstate.WholeSeconds(held); spent != want {
		return fmt.Errorf("its attempts held their places for %d s, and it is told %d s", want, spent)
	}
	return nil
}

// closedOnce checks that an order is done exactly when one attempt finished, and that a done order has its proof (FG13, FG15).
func closedOnce(row runstate.OrderRow, finished int) error {
	switch {
	case finished > 1 || (finished == 1) != (row.State == core.OrderDone):
		return fmt.Errorf("%d attempts finished, and the order is %s", finished, row.State)
	case row.State == core.OrderDone && len(row.Evidence) == 0:
		return errors.New("it is done without a proof")
	}
	return nil
}

func (in Installation) attempt(org core.OrgID, id core.RunID, changes []runstate.ChangeRow) (*attempt, error) {
	row, ok := in.DB.Run(org, id)
	if !ok {
		return nil, errors.New("the run is gone")
	}
	a, ref := &attempt{Installation: in, row: row, claims: in.Claims.Of(row.RunShard)}, journal.Ref{Org: org, Run: id}
	for _, c := range changes {
		if c.Key.Run == id {
			a.changes = append(a.changes, c)
		}
	}
	a.held = in.DB.Intervals(org, id)
	for _, c := range in.Owner.Changes() {
		if c.Key.Run == id {
			a.made = append(a.made, c)
		}
	}
	var err error
	if err = in.Journal.Read(context.Background(), ref, journal.Pos{}, func(e journal.Entry) error {
		a.stored = append(a.stored, e)
		return nil
	}); err != nil {
		return nil, err
	}
	if a.entries, _, err = journal.Load(context.Background(), in.Journal, in.Sealer, ref); err != nil {
		return nil, fmt.Errorf("its journal: %w", err)
	}
	return a, nil
}

func (a *attempt) check() error {
	for _, rule := range []func() error{a.chain, a.fenced, a.owned, a.intervals, a.files} {
		if err := rule(); err != nil {
			return err
		}
	}
	return nil
}

// chain: there is one accepted chain (FG31). Its numbers have no gap, its epochs never go back, nothing stands behind its end,
// and every epoch was opened by the copy that held the shard under it. The row of an ended run names the last entry.
func (a *attempt) chain() error {
	for i, e := range a.entries {
		if i > 0 {
			before := a.entries[i-1]
			if e.Pos.Number != before.Pos.Number+1 || e.Pos.Epoch < before.Pos.Epoch {
				return fmt.Errorf("entry %s follows entry %s", e.Pos, before.Pos)
			}
			if before.Kind == journal.KindClose {
				return fmt.Errorf("entry %s stands behind the end", e.Pos)
			}
		}
		if by := a.holder(e.Pos.Epoch); by == nil {
			return fmt.Errorf("entry %s has an epoch that nobody held", e.Pos)
		}
	}
	if a.row.State != core.RunEnded || a.row.Outcome != core.OutcomeFinished {
		return nil
	}
	if len(a.entries) == 0 {
		return errors.New("the run finished without a journal")
	}
	last, noted := a.entries[len(a.entries)-1], journal.Pos{Epoch: a.row.LastEpoch, Number: a.row.LastNumber}
	if last.Kind != journal.KindClose || last.Pos != noted {
		return fmt.Errorf("the row ends at %s, and the journal at %s with %s", noted, last.Pos, last.Kind)
	}
	return nil
}

func (a *attempt) holder(e core.Epoch) *Claim {
	for i := range a.claims {
		if a.claims[i].Epoch == e {
			return &a.claims[i]
		}
	}
	return nil
}

// fenced: a change row was written while the epoch of its key held the shard (FG29, FG33). This is what the fence is for: an old
// holder that wakes up late plans nothing.
func (a *attempt) fenced() error {
	for _, c := range a.changes {
		for _, next := range a.claims {
			if next.Epoch > c.Key.Epoch && c.CreatedAt.After(next.TakenAt) {
				return fmt.Errorf("the change %s was planned %v after epoch %d took its shard", c.Key, c.CreatedAt.Sub(next.TakenAt), next.Epoch)
			}
		}
	}
	return nil
}

// owned: every key was carried out once at most, the rows say what the owner knows, and no change of an old holder comes after
// the next one went on with the run (FG32, FG33, FG59).
func (a *attempt) owned() error {
	states := map[core.ToolKey]core.ChangeState{}
	for _, c := range a.changes {
		states[c.Key] = c.State
		if c.State == core.ChangePlanned && a.row.State == core.RunEnded {
			return fmt.Errorf("the run has ended, and nobody asked what became of %s", c.Key)
		}
		if a.InSandbox != nil && a.InSandbox(c.Tool) {
			continue
		}
		made := a.times(c.Key)
		if c.State == core.ChangeDone && made != 1 || c.State == core.ChangeRefused && made != 0 {
			return fmt.Errorf("the row of %s says %s, and its change was made %d times", c.Key, c.State, made)
		}
	}
	for _, c := range a.made {
		if n := a.times(c.Key); n > 1 {
			return fmt.Errorf("%s was changed %d times under %s", c.Target, n, c.Key)
		}
		state, known := states[c.Key]
		if !known {
			return fmt.Errorf("%s was changed under %s, which has no row", c.Target, c.Key)
		}
		if state == core.ChangeUnknown { // a person is asked
			continue
		}
		for _, e := range a.entries {
			if e.Pos.Epoch > c.Key.Epoch && e.Kind != journal.KindOpen && c.At > e.At.Sub(Began) {
				return fmt.Errorf("%s was changed at %v under %s, after entry %s of the next holder", c.Target, c.At, c.Key, e.Pos)
			}
		}
	}
	return nil
}

// times is how often a change was made under a key.
func (a *attempt) times(key core.ToolKey) (n int) {
	for _, c := range a.made {
		if c.Key == key {
			n++
		}
	}
	return n
}

// intervals: no two stretches of held time overlap, only a run with a place has an open one (none while it waits to be
// taken up alone), and a stretch that another copy
// closed ends with the last sign of life of the copy before, so that nobody pays for the time in between (FG42). The stretch of
// a run that had not begun ends at its own start.
func (a *attempt) intervals() error {
	list := a.held
	for i, iv := range list {
		if i > 0 && iv.StartedAt.Before(list[i-1].EndedAt) {
			return fmt.Errorf("stretch %d begins before the one in front of it ends: %+v", i+1, list)
		}
		// A run that waits for its turn among the runs that are taken up alone holds no stretch (PauseInterval).
		holds, last := a.row.State == core.RunPlaced || a.row.State == core.RunRunning, i == len(list)-1
		if iv.Open() && !(holds && last) || !iv.Open() && holds && last && a.row.Tries < runstate.AloneFrom {
			return fmt.Errorf("the run is %s with the stretches %+v", a.row.State, list)
		}
		// Whoever closes the stretch of a run that had not begun, and with whatever cause: it holds no time.
		if !iv.Open() && a.Claims.Unbegun(a.row.ID, iv.StartedAt) {
			if !iv.EndedAt.Equal(iv.StartedAt) {
				return fmt.Errorf("stretch %d is charged with %v for a run that had not begun", i+1, iv.EndedAt.Sub(iv.StartedAt))
			}
			continue
		}
		if iv.Cause == core.IntervalEnded && !iv.EndedAt.Equal(a.row.EndedAt) {
			return fmt.Errorf("stretch %d ends at %v, and the run at %v", i+1, iv.EndedAt.Sub(Began), a.row.EndedAt.Sub(Began))
		}
		if iv.Cause != core.IntervalCrash || i == len(list)-1 {
			continue
		}
		var by *Claim
		for n := range a.claims {
			if !a.claims[n].TakenAt.After(list[i+1].StartedAt) {
				by = &a.claims[n]
			}
		}
		if by == nil {
			return fmt.Errorf("stretch %d was ended by a copy that never took the shard", i+1)
		}
		want := a.sign(*by)
		if want.Before(iv.StartedAt) {
			want = iv.StartedAt
		}
		if !iv.EndedAt.Equal(want) && !a.paused(*by, iv) {
			return fmt.Errorf("stretch %d ends at %v, and the last sign of life was at %v", i+1, iv.EndedAt.Sub(Began), want.Sub(Began))
		}
	}
	return nil
}

// paused reports whether a stretch ends where the pause of a run that waits for its turn ends it: at the last renewal of
// the copy from which the shard was taken, without an entry of the journal that is newer. That is allowed only after
// enough takeovers of the shard for the run to be taken up alone. The claims are in the order of the epochs, and the
// stretch after the pause begins with the turn, which can be some claims later than the one that paused.
func (a *attempt) paused(by Claim, iv runstate.IntervalRow) bool {
	takeovers := 0
	for _, c := range a.claims {
		if !c.Takeover() || c.TakenAt.After(by.TakenAt) {
			continue
		}
		if takeovers++; takeovers >= int(runstate.AloneFrom) && c.Before != nil && iv.EndedAt.Equal(c.Before.RenewedAt) {
			return true
		}
	}
	return false
}

// sign is the last sign of life of the copy from which a shard was taken, about this run.
func (a *attempt) sign(by Claim) time.Time {
	if !by.Takeover() {
		return by.ReleasedAt
	}
	var at time.Time
	if by.Before != nil {
		at = by.Before.RenewedAt
	}
	for _, e := range a.entries {
		if e.Pos.Epoch < by.Epoch && e.At.After(at) {
			at = e.At
		}
	}
	return at.Truncate(time.Microsecond)
}

// files: a run that ended names the last save that was acknowledged, or a later one (FG39). So a copy that dies between the save
// and the row loses no file.
func (a *attempt) files() error {
	if a.Files == nil || a.row.State != core.RunEnded {
		return nil
	}
	if err := a.Files.run(a.row.ID).allows(a.row.CheckpointRef); err != nil {
		return fmt.Errorf("the files that the row names: %w", err)
	}
	return nil
}

// OnceEach returns an error when a target of the outside owner was changed more than once, under whatever key (FG58, FG59). It is
// for work in which no target is meant to be changed again.
func OnceEach(o *fake.Owner) error { return onceEach(o.Changes()) }

func onceEach(changes []fake.Change) error {
	seen := map[string]core.ToolKey{}
	for _, c := range changes {
		if other, twice := seen[c.Target]; twice {
			return fmt.Errorf("%s was changed under %s and again under %s", c.Target, other, c.Key)
		}
		seen[c.Target] = c.Key
	}
	return nil
}

// Late returns how many stored entries of a run do not count, because their writer had lost the shard (FG31).
func (in Installation) Late(org core.OrgID, id core.RunID) int {
	a, err := in.attempt(org, id, nil)
	if err != nil {
		return 0
	}
	return len(a.stored) - len(a.entries)
}

// Targets returns what these runs changed at the outside owner, in the order of the names (FG33).
func Targets(o *fake.Owner, runs ...core.RunID) []string {
	var out []string
	for _, c := range o.Changes() {
		if slices.Contains(runs, c.Key.Run) {
			out = append(out, c.Target)
		}
	}
	slices.Sort(out)
	return out
}
