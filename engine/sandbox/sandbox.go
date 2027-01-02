// Package sandbox binds a run to its sandbox: it opens one at the first call that needs it, keeps it between calls,
// saves its files and gives it back (FG2, FG38 to FG40, FG51, S-071, S-101).
//
//	sandbox.go  Sessions, which implements engine.SandboxSession for every run of one engine copy
//	box.go      the sandbox of one run: who may use it, how it is opened, saved, replaced and given back
//	spare.go    how a run leaves a machine that the host may take back
//	repeat.go   how lost commands are run again after such a machine was taken
//
// What a copy knows of the sandbox of a run ends with the copy. So it asks the broker once, under each epoch it did not know,
// before it gives the run a sandbox or gives one back (port.SandboxBroker.Find, FG39).
// The sandbox is where some tools work, never the place of the loop. docs/architecture/sandbox.md states the rules.
package sandbox

import (
	"context"
	"errors"
	"fmt"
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
	Left        uint64 // of GivenBack: at the end of a step, because the sandbox was about to go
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
// something outside its files before the sandbox was lost. That holds within one copy, and also for a command that an older
// holder of the run sent: the broker says which sandbox the run had then. The row of such a command says so before the run gets
// another sandbox, so the next holder does not send it either when this copy dies (box.keepResults).
func (s *Sessions) Exec(ctx context.Context, r engine.Run, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	if err := ctx.Err(); err != nil { // a call that was given up does not bring its run back
		return port.ToolResult{}, err
	}
	b, err := s.box(r)
	if err != nil {
		return port.ToolResult{}, err
	}
	changes := p.Effect.Changes()
	// An older holder planned the command and may have sent it, so it may run under this key (FG59).
	sent := key.Epoch != r.Fence().Epoch && r.SentBefore(key)
	var in uint64 // the sandbox the call was last sent to, counted by box.opened
	dropped := func() (port.ToolResult, error) {
		s.count(func(c *Stats) { c.NotRepeated++ })
		// No dropped result hands the engine a refusal for lack of room, so none leaves its 5 minutes for a later call. A
		// wait that another call has open keeps its own.
		b.mu.Lock()
		if !b.waiting {
			b.refused = false
		}
		b.mu.Unlock()
		file := b.endedText(in)
		if file == "" {
			file = "engine/tool_result_dropped.txt"
		}
		return says(file, p.Tool), nil
	}
	var c *command
	if once(p.Effect) {
		c = b.command(key, p.Tool, sent)
		b.mu.Lock()
		c.plan = p
		b.mu.Unlock()
	}
	if sent && c != nil {
		switch gone, err := b.gone(ctx); {
		case err != nil && b.giveUp(c) && ctx.Err() == nil:
			return dropped()
		case err != nil:
			return port.ToolResult{}, err
		case gone && !b.lostSpare(): // a spare sandbox: the repeat decides
			return dropped()
		}
	}
	var (
		started bool // the broker was asked to run the call
		until   time.Duration
		silent  time.Duration // since when the call to a spare sandbox has had no answer
		spare   bool          // the sandbox of the last try stands on a machine that may be taken back
		token   uint64        // the key of this call in box.unanswered
	)
	defer func() {
		b.mu.Lock()
		delete(b.unanswered, token)
		b.mu.Unlock()
	}()
	for try := 0; ; try++ {
		b.mu.Lock()
		b.lastTurn = max(b.lastTurn, key.Turn)
		b.mu.Unlock()
		u, err := b.enter(ctx, changes, c)
		switch {
		case errors.Is(err, port.ErrStopped), errors.Is(err, port.ErrLost):
			// A halt that ended a wait for room: the run goes no further, and no text of a failure is made up for it.
			return port.ToolResult{}, err
		case noRoom(err) && (c == nil || !started && !sent):
			// Nothing of this call ran, so the run parks and the call is made when it has its place again.
			return port.ToolResult{}, err
		case noRoom(err):
			// It may have run in the sandbox that is gone, and a park would say that it was never sent.
			b.giveUp(c)
			return dropped()
		case err != nil && changes && !started && !sent && ctx.Err() == nil:
			// Nothing ran, so nobody has to find out what became of the call.
			return says("engine/tool_service_failed.txt", p.Tool), nil
		case err != nil && b.giveUp(c) && ctx.Err() == nil:
			return dropped()
		case err != nil:
			return port.ToolResult{}, err
		case (started && u.opened != in || !started && sent && u.moved) && b.endedText(in) != "",
			c != nil && started && u.opened != in && !b.sendAgain(ctx, c, spare),
			c != nil && !started && sent && u.moved && !b.sendAgain(ctx, c, u.movedSpare):
			b.leave(u, false)
			return dropped()
		}
		started, in, spare = true, u.opened, u.ref.Spare
		began := s.d.RT.Steady()
		if spare && token == 0 {
			b.mu.Lock()
			b.calls++
			token = b.calls
			if b.unanswered == nil {
				b.unanswered = map[uint64]time.Duration{}
			}
			b.unanswered[token] = began
			b.mu.Unlock()
		}
		result, err := b.run(ctx, u, key, p, c)
		if err == nil {
			return result, nil
		}
		if ctx.Err() != nil {
			b.giveUp(c)
			return port.ToolResult{}, ctx.Err()
		}
		if u.ref.Spare {
			lostCall := s.d.RT.Steady()
			// A try that stayed attached for longer than the door waits by itself had an answer in between, so the time
			// without one counts anew.
			if silent == 0 || lostCall-began > tryFor+awayLook {
				silent = lostCall
			}
			b.mu.Lock()
			if b.runner != nil {
				b.troubleSince(lostCall)
			}
			b.mu.Unlock()
			if !errors.Is(err, port.ErrSandboxGone) {
				if err := b.away(ctx, silent); err != nil {
					b.giveUp(c)
					return port.ToolResult{}, err
				}
				continue
			}
		}
		now := s.d.RT.Steady()
		if until == 0 || now-began > tryFor {
			until, try = now+tryFor, 0
		}
		if now >= until {
			if b.giveUp(c) {
				return dropped()
			}
			return port.ToolResult{}, err
		}
		s.d.RT.Sleep(pause(try))
	}
}

// Lost implements engine.SpareSandbox.
func (s *Sessions) Lost(r engine.Run) time.Duration {
	b := s.known(r)
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.trouble == 0 {
		return b.troubled
	}
	return b.troubled + s.d.RT.Steady() - b.trouble
}

// once reports whether a command may not run twice: it may have reached something outside its files.
func once(e core.EffectKind) bool { return e.Changes() && e != core.EffectRepeatable }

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

// EndOfTurn implements engine.SandboxSession. The results of the turn are in the journal by now. It tells
// the model about a new sandbox, once, and saves the changed files. The save goes on in the background: the next model step does
// not wait for it, the next command does. The engine never calls it after the Release of the same end, so a run whose sandbox stayed with the broker is back, also without a call.
func (s *Sessions) EndOfTurn(_ context.Context, r engine.Run) error {
	s.mu.Lock()
	b := s.find(r)
	if b != nil {
		b.back(r)
	}
	s.mu.Unlock()
	if b == nil {
		return nil
	}
	b.forget()
	if b.takeNews() {
		if err := r.Inject(prompt.SandboxReplaced()); err != nil {
			return err
		}
	}
	for _, note := range b.takeNotes() {
		if err := r.Inject(note); err != nil {
			return err
		}
	}
	if b.stepEnded() {
		b.moveLater()
	} else {
		b.saveLater()
	}
	return nil
}

// Release implements engine.SandboxSession. It saves all files and gives the sandbox back; a second call for the same end does
// nothing. A sandbox that an older holder left open is found through the broker and given back too, so a run that is parked or
// ended from outside, by recovery or for another copy, keeps none. A broker that does not answer cannot keep the run from
// ending: Release takes endFor at most, and what fails is counted and no error. The sandbox stays open when its files could not
// be saved, and when this copy lost the run or cannot prove that it still has it. The name is that of the newest files that were
// saved; when the last save failed it names older ones.
func (s *Sessions) Release(ctx context.Context, r engine.Run) (checkpoint string, err error) {
	b := s.known(r)
	if b == nil {
		// A run that was taken up here was named to this copy (Flags), so it is known. One with a conversation that is not
		// is new and has called no tool of a sandbox. Without a conversation the run is not run here, and only the broker
		// knows what it has.
		if r.Pieces() != nil {
			return r.Row().CheckpointRef, nil
		}
		if b, err = s.box(r); err != nil {
			return r.Row().CheckpointRef, err
		}
	}
	err = b.end(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checkpoint, err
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
			b.cancel(port.ErrLost) // the box is of an older epoch: what still runs for it belongs to the next holder
		}
		row := r.Row()
		b = &box{s: s, at: at, fence: fence, checkpoint: row.CheckpointRef, parked: row.LastNumber != 0}
		b.ctx, b.cancel = context.WithCancelCause(context.Background())
		b.work, b.stop = context.WithCancel(b.ctx)
		s.boxes[at] = b
		b.mu.Lock()
		b.startTimer()
		b.mu.Unlock()
		if row.Repeating { // an older holder began to run lost commands again and did not end
			b.toRepeat, b.repeating, b.steady = true, true, true
		}
	}
	b.back(r)
	return b, nil
}

// drop forgets a box. It is forced when this copy does not have the run any more. When it is not forced, a box whose run
// came back in the meantime stays.
func (s *Sessions) drop(b *box, forced bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	b.mu.Lock()
	ended := b.ended
	b.mu.Unlock()
	if !forced && !ended {
		return false
	}
	var cause error
	if forced {
		cause = port.ErrLost
	}
	b.cancel(cause)
	if s.boxes[b.at] == b {
		delete(s.boxes, b.at)
	}
	return true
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
