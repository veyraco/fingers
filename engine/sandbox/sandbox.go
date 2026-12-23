// Package sandbox binds a run to its sandbox: it opens one at the first call that needs it, keeps it between calls,
// saves its files and gives it back (FG2, FG38 to FG40, FG51, S-071, S-101).
//
//	sandbox.go  Sessions, which implements engine.SandboxSession for every run of one engine copy
//	box.go      the sandbox of one run: who may use it, how it is opened, saved, replaced and given back
//
// The sandbox is where some tools work, never the place of the loop. docs/architecture/sandbox.md states the rules.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
)

// Deps is what the sessions of one engine copy work with.
type Deps struct {
	RT     core.Runtime
	Broker port.SandboxBroker
	State  runstate.Store
	Lease  engine.LeaseView

	// HoldLongest and HoldPart say how long a sandbox without a running command is kept: HoldLongest, and never more than
	// one part in HoldPart of the time that the run has left (FG38). Zero takes the default of engine.Config: 3 min and 10.
	HoldLongest time.Duration
	HoldPart    int
}

// Stats counts what happened to the sandboxes of a copy since it started.
type Stats struct {
	Opened      uint64 // sandboxes that this copy was given, those of a run that it took over among them
	Replaced    uint64 // sandboxes that were lost while their run was here
	GivenBack   uint64
	Idle        uint64 // of GivenBack: after the hold time, while the run went on
	Saves       uint64
	FailedSaves uint64 // saves that did not succeed however often they were tried
	Kept        uint64 // ends of runs whose sandbox stayed with the broker: not saved, no answer in time, or no proved lease
	Unnoted     uint64 // sandboxes whose seconds are missing in the run store
	NotRepeated uint64 // calls that did not run again after their sandbox was lost
	Panics      uint64
	LastPanic   string
}

// Sessions holds the sandboxes of the runs of one engine copy. It implements engine.SandboxSession.
type Sessions struct {
	d Deps

	mu    sync.Mutex // guards what follows; never held while something waits
	boxes map[place]*box
	stats Stats
}

var _ engine.SandboxSession = (*Sessions)(nil)

// place names a run. Two runs never share a sandbox.
type place struct {
	org core.OrgID
	run core.RunID
}

// New returns the sessions of one engine copy.
func New(d Deps) *Sessions {
	if d.HoldLongest <= 0 {
		d.HoldLongest = 3 * time.Minute
	}
	if d.HoldPart <= 0 {
		d.HoldPart = 10
	}
	return &Sessions{d: d, boxes: map[place]*box{}}
}

// Stats returns the counters.
func (s *Sessions) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

func (s *Sessions) count(fn func(*Stats)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.stats)
}

// Exec implements engine.SandboxSession. The first call opens the sandbox. A call whose sandbox is lost runs again in the
// next one when that does no harm; any other gets a result that says that it did not run again, because it may have done
// something outside its files before the sandbox was lost.
func (s *Sessions) Exec(ctx context.Context, r engine.Run, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	if err := ctx.Err(); err != nil { // a call that was given up does not bring its run back
		return port.ToolResult{}, err
	}
	b, err := s.box(r)
	if err != nil {
		return port.ToolResult{}, err
	}
	changes, asked := p.Effect.Changes(), key
	if changes {
		if key, err = b.firstKey(ctx, key, p.Digest); err != nil {
			return port.ToolResult{}, err
		}
	}
	var (
		started bool   // the broker was asked to run the call
		in      uint64 // the sandbox it was asked for, counted by box.opened
		until   time.Duration
	)
	for try := 0; ; try++ {
		u, err := b.enter(ctx, changes)
		switch {
		case err != nil && changes && !started && key == asked && ctx.Err() == nil:
			// Nothing ran, so nobody has to find out what became of the call.
			return says("engine/tool_service_failed.txt", p.Tool), nil
		case err != nil:
			return port.ToolResult{}, err
		case started && u.opened != in && changes && p.Effect != core.EffectRepeatable:
			b.leave(u, false)
			s.count(func(c *Stats) { c.NotRepeated++ })
			return says("engine/tool_result_dropped.txt", p.Tool), nil
		}
		started, in = true, u.opened
		began := s.d.RT.Steady()
		result, err := b.run(ctx, u, key, p)
		if err == nil {
			result.Label = port.LabelOutsideContent // whatever the broker says: a job's code wrote it (FG51)
			return result, nil
		}
		if ctx.Err() != nil {
			return port.ToolResult{}, ctx.Err()
		}
		now := s.d.RT.Steady()
		if until == 0 || now-began > tryFor {
			until, try = now+tryFor, 0
		}
		if now >= until {
			return port.ToolResult{}, err
		}
		s.d.RT.Sleep(pause(try))
	}
}

// says is a result in the engine's own words.
func says(file, tool string) port.ToolResult {
	text := strings.ReplaceAll(texts.Get(file), "{{name}}", tool)
	return port.ToolResult{Status: port.ToolError, Label: port.LabelInside, Body: []byte(text)}
}

// Flags implements engine.SandboxSession. It never opens a sandbox. The flags are kept for as long as the run is here, and no
// command starts in a sandbox whose broker does not have them; so an answer that is missing is no error of the run.
func (s *Sessions) Flags(_ context.Context, r engine.Run, private bool, hosts []string) error {
	b, err := s.box(r)
	if err != nil {
		return err
	}
	b.flag(private, hosts)
	return nil
}

// EndOfTurn implements engine.SandboxSession. It tells the model about a new sandbox, once, and saves the changed files. The
// save goes on in the background: the next model step does not wait for it, the next command does. The engine never calls it
// after the Release of the same end, so a run whose sandbox stayed with the broker is back, also without a call.
func (s *Sessions) EndOfTurn(_ context.Context, r engine.Run) error {
	s.mu.Lock()
	b := s.find(r)
	if b != nil {
		b.back(r.Context(), leftOf(r))
	}
	s.mu.Unlock()
	if b == nil {
		return nil
	}
	if b.takeNews() {
		if err := r.Inject(prompt.SandboxReplaced()); err != nil {
			return err
		}
	}
	b.saveLater()
	return nil
}

// Release implements engine.SandboxSession. It saves all files and gives the sandbox back; a second call for the same end does
// nothing. A broker that does not answer cannot keep the run from ending: Release takes endFor at most, and what fails is counted
// and no error. The sandbox stays open when its files could not be saved, and when this copy lost the run or cannot prove that it
// still has it.
func (s *Sessions) Release(ctx context.Context, r engine.Run) error {
	b := s.known(r)
	if b == nil {
		return nil
	}
	return b.end(ctx)
}

// Checkpoint returns the name of the newest saved files of a run, empty when it has none. After Release it is what belongs
// into the entry and the row that park or end the run (FG39). When the last save failed it names older files.
func (s *Sessions) Checkpoint(r engine.Run) string {
	if b := s.known(r); b != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.checkpoint
	}
	return r.Row().CheckpointRef
}

// known returns the box of a run under the epoch of its fence, nil when there is none.
func (s *Sessions) known(r engine.Run) *box {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.find(r)
}

// find is known for a caller that holds the lock.
func (s *Sessions) find(r engine.Run) *box {
	rc := r.Context()
	if b := s.boxes[place{rc.Org, rc.Run}]; b != nil && b.fence == r.Fence() {
		return b
	}
	return nil
}

// box returns the box of a run and makes it when there is none. What was known under an older epoch is gone: another copy
// may have had the run in between.
func (s *Sessions) box(r engine.Run) (*box, error) {
	rc, fence := r.Context(), r.Fence()
	at := place{rc.Org, rc.Run}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.boxes[at]
	if b != nil && b.fence.Epoch > fence.Epoch {
		return nil, fmt.Errorf("%w: the run has a newer epoch here", engine.ErrLost)
	}
	if b == nil || b.fence != fence {
		if b != nil {
			b.cancel()
		}
		b = &box{s: s, at: at, fence: fence, checkpoint: r.Row().CheckpointRef}
		b.ctx, b.cancel = context.WithCancel(context.Background())
		b.work, b.stop = context.WithCancel(b.ctx)
		s.boxes[at] = b
		b.mu.Lock()
		b.startTimer()
		b.mu.Unlock()
	}
	b.back(rc, leftOf(r))
	return b, nil
}

// drop forgets a box. When it is not forced, a box whose run came back in the meantime stays.
func (s *Sessions) drop(b *box, forced bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	b.mu.Lock()
	ended := b.ended
	b.mu.Unlock()
	if !forced && !ended {
		return false
	}
	b.cancel()
	if s.boxes[b.at] == b {
		delete(s.boxes, b.at)
	}
	return true
}

// timed is the part of a run that says how much held time it has left. It is not in engine.Run yet.
type timed interface{ Left() time.Duration }

func leftOf(r engine.Run) func() time.Duration {
	if t, ok := r.(timed); ok {
		return t.Left
	}
	return func() time.Duration { return math.MaxInt64 }
}

// spawn starts a task of its own that cannot take the process down with it.
func (s *Sessions) spawn(name string, fn func()) { s.d.RT.Go(name, func() { s.guard(fn) }) }

// guard counts a panic of fn and ends it here.
func (s *Sessions) guard(fn func()) {
	defer func() {
		if value := recover(); value != nil {
			s.count(func(c *Stats) { c.Panics, c.LastPanic = c.Panics+1, fmt.Sprint(value) })
		}
	}()
	fn()
}

// The bounds of what is asked of the broker. docs/built/FX-28.md says which of them are guesses.
const (
	tryFor    = 30 * time.Second       // how long something that failed is tried again
	pauseFrom = 100 * time.Millisecond // the first wait between two tries; each next one is twice as long
	pauseTo   = 2 * time.Second

	askFor  = 10 * time.Second // the longest one call may take that moves no files
	moveFor = time.Minute      // the longest one call may take that opens a sandbox or saves files

	endFor  = time.Minute     // the longest that all of it may take when a run parks or ends
	endRest = 5 * time.Second // of endFor: what remains when the broker is not asked any more, to notice it and to note the seconds

	look         = time.Second      // how often a wait for the sandbox or for the lease looks again
	forgetFor    = 10 * time.Minute // how long the box of a run that stopped here, or has no sandbox, is kept
	releaseTries = 5
)

func pause(try int) time.Duration { return min(pauseFrom<<min(try, 10), pauseTo) }

// lasting returns a context that ends after d, and what has to be called when nobody needs it any more.
func lasting(rt core.Runtime, parent context.Context, d time.Duration) (ctx context.Context, done func()) {
	ctx, cancel := context.WithCancel(parent)
	disarm := rt.After(d, cancel)
	return ctx, func() {
		disarm()
		cancel()
	}
}

// bounded calls fn with a context that ends after d.
func bounded(rt core.Runtime, parent context.Context, d time.Duration, fn func(context.Context) error) error {
	ctx, done := lasting(rt, parent, d)
	defer done()
	return fn(ctx)
}

var (
	// errNotOurs means that this copy may not touch the sandbox of the run any more.
	errNotOurs = errors.New("sandbox: the run belongs to another copy")
	// errKept means that the sandbox was not given back, so that its files are not lost.
	errKept = errors.New("sandbox: the sandbox stays with the broker")
)
