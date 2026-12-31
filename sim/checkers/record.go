package checkers

import (
	"context"
	"fmt"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// Claim is one time that a copy took a shard (FG29).
type Claim struct {
	runstate.ShardGrant
	Copy core.CopyID
	// Before is the lease of the copy that held the shard before, as it stood when the shard was taken. nil: there was none.
	Before *runstate.Lease
}

// Claims writes down every claim of every copy (FG29). One Claims stands in front of the run stores of an installation.
type Claims struct {
	// Intervals reads the stretches of held time of a run from the database that is watched. nil: nobody is told apart as
	// not begun.
	Intervals func(core.OrgID, core.RunID) []runstate.IntervalRow

	of      map[core.RunShard][]Claim
	unbegun map[stretch]bool
}

// stretch names one stretch of held time: the run, and when it began, in nanoseconds.
type stretch struct {
	run core.RunID
	at  int64
}

// NewClaims returns an empty record.
func NewClaims() *Claims {
	return &Claims{of: map[core.RunShard][]Claim{}, unbegun: map[stretch]bool{}}
}

// Of returns the claims of a shard in the order of their epochs.
func (c *Claims) Of(s core.RunShard) []Claim { return c.of[s] }

// Unbegun reports whether the stretch of a run that began at started was closed, or was to be taken over, while the run had not
// begun (look). No time of such a stretch belongs to anybody.
func (c *Claims) Unbegun(run core.RunID, started time.Time) bool {
	return c != nil && c.unbegun[stretch{run, started.UnixNano()}]
}

// Watch returns a run store that notes its claims here (FG29). quiet is a way to the same database that has no part in the
// schedule: the record must not add a step to what it watches.
func (c *Claims) Watch(s, quiet runstate.Store) runstate.Store { return claiming{s, quiet, c} }

type claiming struct {
	runstate.Store
	quiet runstate.Store
	c     *Claims
}

func (s claiming) ClaimShards(ctx context.Context, by core.CopyID, most int) ([]runstate.ShardGrant, error) {
	grants, err := s.Store.ClaimShards(ctx, by, most)
	if err != nil {
		return grants, err
	}
	leases, err := s.quiet.Leases(context.Background())
	if err != nil {
		return nil, err
	}
	for _, g := range grants {
		one := Claim{ShardGrant: g, Copy: by}
		for _, l := range leases {
			if l.Copy == g.Previous && g.Takeover() {
				one.Before = &l
			}
		}
		s.c.of[g.Shard] = append(s.c.of[g.Shard], one)
	}
	return grants, nil
}

// look writes the open stretch of a run down as unbegun when the run is still placed: nothing was done in it, so whoever
// closes it, it holds no time. BeginRun and CrashInterval leave the stretch of the present holder open or keep its time once the
// run has begun, so for them only a stretch counts that is older than the claim of this holder (anyHolder false). EndRun and
// PauseInterval of a placed run close any stretch (anyHolder true). It looks before the step, because a copy can die right after
// it, and the write stands. The function it returns takes the error of the step: a step that was refused and left the stretch
// open takes the mark back, because the run can still be begun in it.
func (s claiming) look(f core.Fence, org core.OrgID, run core.RunID, anyHolder bool) (after func(error)) {
	after = func(error) {}
	open, ok := s.openPlaced(org, run)
	if !ok {
		return after
	}
	key := stretch{run, open.StartedAt.UnixNano()}
	for _, c := range s.c.of[f.Shard] {
		if c.Epoch != f.Epoch || c.Copy != f.Copy || !anyHolder && !c.TakenAt.After(open.StartedAt) {
			continue
		}
		if s.c.unbegun[key] {
			break
		}
		s.c.unbegun[key] = true
		return func(err error) {
			if still, ok := s.openPlaced(org, run); err != nil && ok && still.StartedAt.Equal(open.StartedAt) {
				delete(s.c.unbegun, key)
			}
		}
	}
	return after
}

// openPlaced returns the open stretch of a run that is still placed.
func (s claiming) openPlaced(org core.OrgID, run core.RunID) (runstate.IntervalRow, bool) {
	if s.c.Intervals == nil {
		return runstate.IntervalRow{}, false
	}
	row, err := s.quiet.Run(context.Background(), org, run)
	list := s.c.Intervals(org, run)
	if err != nil || row.State != core.RunPlaced || len(list) == 0 || !list[len(list)-1].Open() {
		return runstate.IntervalRow{}, false
	}
	return list[len(list)-1], true
}

func (s claiming) BeginRun(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID) (runstate.RunRow, error) {
	after := s.look(f, org, run, false)
	row, err := s.Store.BeginRun(ctx, f, org, run)
	after(err)
	return row, err
}

func (s claiming) PauseInterval(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID, endedAt time.Time) error {
	after := s.look(f, org, run, true)
	err := s.Store.PauseInterval(ctx, f, org, run, endedAt)
	after(err)
	return err
}

func (s claiming) CrashInterval(ctx context.Context, f core.Fence, in runstate.CrashInput) error {
	after := s.look(f, in.Org, in.Run, false)
	err := s.Store.CrashInterval(ctx, f, in)
	after(err)
	return err
}

func (s claiming) EndRun(ctx context.Context, f core.Fence, in runstate.EndInput) (runstate.EndResult, error) {
	after := s.look(f, in.Org, in.Run, true)
	res, err := s.Store.EndRun(ctx, f, in)
	after(err)
	return res, err
}

// files is what is known of the saved files of one run.
type files struct {
	begun int      // saves that were asked for
	acked []string // the names that the broker answered with, in order
	after int      // of begun: those up to the last answer
	seen  map[string]bool
}

// Files watches the saves and the sandboxes of every run (FG39). One Files stands in front of the brokers of an installation.
//
// Its rule: a new sandbox starts from the last save that the broker acknowledged, or from a later one whose answer was lost.
type Files struct {
	of     map[core.RunID]*files
	broken error
	Saves  int // acknowledged
	Next   int // sandboxes that started from saved files
}

// NewFiles returns an empty record.
func NewFiles() *Files { return &Files{of: map[core.RunID]*files{}} }

// Watch returns a broker that notes its saves and its sandboxes here (FG39).
func (f *Files) Watch(b port.SandboxBroker) port.SandboxBroker { return saving{b, f} }

func (f *Files) run(id core.RunID) *files {
	if f.of[id] == nil {
		f.of[id] = &files{seen: map[string]bool{}}
	}
	return f.of[id]
}

// allows returns an error when a run would go on from files older than those it was told are safe.
func (r *files) allows(name string) error {
	if len(r.acked) == 0 {
		return nil
	}
	last := r.acked[len(r.acked)-1]
	if name == last {
		return nil
	}
	for _, old := range r.acked {
		if name == old {
			return fmt.Errorf("it is %s, and the last save was acknowledged as %s", name, last)
		}
	}
	if name == "" || r.begun == r.after {
		return fmt.Errorf("it is %q, which no save made; the last one is %s", name, last)
	}
	return nil // a save whose answer was lost
}

type saving struct {
	port.SandboxBroker
	f *Files
}

func (s saving) Save(ctx context.Context, sb port.SandboxRef, all bool, position uint64) (string, error) {
	r := s.f.run(sb.Run)
	r.begun++
	begun := r.begun
	name, err := s.SandboxBroker.Save(ctx, sb, all, position)
	if err == nil {
		r.acked, r.after = append(r.acked, name), max(r.after, begun)
		s.f.Saves++
	}
	return name, err
}

func (s saving) Bind(ctx context.Context, rc port.RunContext, from string, may bool) (port.SandboxRef, error) {
	r := s.f.run(rc.Run)
	allowed := r.allows(from)
	sb, err := s.SandboxBroker.Bind(ctx, rc, from, may)
	if err != nil || r.seen[sb.ID] {
		return sb, err
	}
	first := len(r.seen) == 0
	r.seen[sb.ID] = true
	if sb.Restored {
		s.f.Next++
	}
	if !first && allowed != nil && s.f.broken == nil {
		s.f.broken = fmt.Errorf("the sandbox %s of run %s starts from other files: %w", sb.ID, rc.Run, allowed)
	}
	return sb, err
}
