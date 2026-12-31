package sandbox

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
)

// When a sandbox on a machine that the host may take back is lost, or given back without a save, the commands that changed
// its files since the newest stored ones are run again on a machine that stays, and nobody pays for the time (FG39).
// Invariants:
//
//   - exactly the calls after the position of the stored files are run again, in their order, under their keys, and no model
//     is asked;
//   - a command whose code called a tool is not run again (journal.MayRepeat; a command that has ended has no door for its
//     code any more, so one that only read is not run again either);
//   - at most repeatCommands commands and repeatLongest of recorded time; where it stops, the model is told what is lost and
//     the steps that make it good are not counted;
//   - before another sandbox is opened the run's row says that a repeat is owed, so a later holder goes on with it;
//   - while a repeat is owed, the files of the sandbox are not stored: half of it would pass for all.

const (
	repeatCommands = 10
	repeatLongest  = 5 * time.Minute
	awayLongest    = 2 * time.Minute // how long a call of a spare sandbox that got no answer waits before the sandbox is given up
	awayLook       = 5 * time.Second // how often the broker is asked about it in that time
	listedBytes    = 200             // how much of a command's arguments the notice shows
)

// lostRecords reads the calls that changed files after the stored ones: what the journal has, and on top of it what this box
// saw by itself, whose results the journal may not have yet. The caller has the turn.
func (b *box) lostRecords(ctx context.Context, after uint64) ([]engine.SandboxCall, error) {
	b.mu.Lock()
	run := b.runner
	b.mu.Unlock()
	if run == nil {
		return nil, nil
	}
	var calls []engine.SandboxCall
	if err := bounded(b.s.d.RT, ctx, askFor, func(ctx context.Context) (err error) {
		calls, err = run.SandboxCalls(ctx, after)
		return err
	}); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for at, seen := range map[uint64]engine.SandboxCall(nil) {
		if at <= after {
			continue
		}
		if i := slices.IndexFunc(calls, func(c engine.SandboxCall) bool { return engine.Position(c.Key) == at }); i >= 0 {
			calls[i] = seen
		} else {
			calls = append(calls, seen)
		}
	}
	slices.SortFunc(calls, func(x, y engine.SandboxCall) int {
		return int(int64(engine.Position(x.Key)) - int64(engine.Position(y.Key)))
	})
	return calls, nil
}

// owe notes that a repeat is owed. A run whose calls cannot be run again owes none. The caller holds the lock.
func (b *box) owe() { b.toRepeat = b.toRepeat || b.runner != nil }

// beforeAnother is called before a sandbox is opened in place of a lost one. It finds what has to be run again and, when
// something was lost, notes that on the run and keeps the run off machines that may be taken back. The caller has the turn.
func (b *box) beforeAnother(ctx context.Context) error {
	b.mu.Lock()
	owed, noted, stored, work := b.toRepeat, b.noted, b.stored, b.runner
	pending := b.repeating || b.lostAt != 0 || len(b.commands) > 0
	b.mu.Unlock()
	if !owed || noted || work == nil {
		return nil
	}
	calls, err := b.lostRecords(ctx, stored)
	if err != nil {
		return err
	}
	if len(calls) == 0 && !pending { // everything was stored: nothing is lost but the machine
		b.mu.Lock()
		b.toRepeat = false
		b.mu.Unlock()
		return nil
	}
	if err := work.NoteRepeat(ctx); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.noted, b.steady = true, true
	if b.lostAt == 0 {
		b.lostAt = b.s.d.RT.Steady()
	}
	return nil
}

// repeat runs the lost commands again in the sandbox that the run has now, stores the files and notes the lost time. After
// an error the repeat stays owed. The caller has the turn, and no command runs in this sandbox.
func (b *box) repeat(ctx, work context.Context) error {
	b.mu.Lock()
	owed, stored, ref, run := b.toRepeat, b.stored, b.ref, b.runner
	b.mu.Unlock()
	if !owed || run == nil {
		return nil
	}
	calls, err := b.lostRecords(ctx, stored)
	if err != nil {
		return err
	}
	rt := b.s.d.RT
	b.mu.Lock()
	if b.lostAt == 0 {
		b.lostAt = rt.Steady()
	}
	b.mu.Unlock()
	var recorded time.Duration
	var changed bool
	var lost []string
	covered := stored
	began := rt.Steady()
	for i, call := range calls {
		covered = engine.Position(call.Key)
		if lost != nil { // the repeat has stopped: the rest is only named
			lost = append(lost, listed(call.Plan, nil))
			continue
		}
		made, err := run.ScriptCalls(call.Key)
		if err != nil {
			return err
		}
		recorded += call.Took
		if len(made) > 0 || i >= repeatCommands || recorded > repeatLongest || rt.Steady()-began >= repeatLongest {
			lost = append(lost, listed(call.Plan, made))
			continue
		}
		var result port.ToolResult
		if err := bounded(rt, work, repeatLongest-(rt.Steady()-began), func(ctx context.Context) (err error) {
			result, err = b.s.d.Broker.Exec(ctx, ref, call.Key, call.Plan)
			return err
		}); err != nil {
			if errors.Is(err, port.ErrSandboxGone) || work.Err() != nil || rt.Steady()-began < repeatLongest {
				b.mu.Lock()
				b.doubt = true
				b.mu.Unlock()
				return err
			}
			lost = append(lost, listed(call.Plan, nil))
			continue
		}
		switch {
		case call.Exit.Differs(engine.OutcomeOf(result)):
			lost = append(lost, listed(call.Plan, nil))
		case call.Body != nil && !bytes.Equal(call.Body, result.Body):
			changed = true
		}
	}
	b.mu.Lock()
	lossTurn := max(b.lastTurn, core.Turn(covered>>16))
	b.position = max(b.position, covered)
	// Also after a stop: what was not run again is not run again later either.
	b.toRepeat = false
	b.mu.Unlock()
	if len(calls) > 0 {
		b.store(ctx, work)
	}
	var redo core.Turn
	if lost != nil {
		redo = lossTurn + (lossTurn - core.Turn(stored>>16))
	}
	b.mu.Lock()
	lostFor := rt.Steady() - b.lostAt
	b.mu.Unlock()
	if err := run.NoteRepeated(ctx, lostFor, redo); err != nil {
		b.mu.Lock()
		b.toRepeat = true
		b.mu.Unlock()
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.noted, b.repeating, b.lostAt = false, false, 0
	b.rerun = lost == nil
	switch {
	case lost != nil:
		b.news = true
	case len(calls) > 0: // the files are as they were, so there is nothing to tell about another sandbox
		b.news = false
	}
	if lost != nil {
		b.notes = append(b.notes, prompt.SandboxCommandsLost(strings.Join(lost, "\n")))
	}
	if changed {
		b.notes = append(b.notes, prompt.SandboxOutputChanged())
	}
	return nil
}

// takeNotes returns once what the model has to be told after a repeat.
func (b *box) takeNotes() []dialect.Block {
	b.mu.Lock()
	defer b.mu.Unlock()
	notes := b.notes
	b.notes = nil
	return notes
}

// listed is one line of the notice about lost commands.
func listed(p port.ToolPlan, made []journal.ScriptCall) string {
	args := string(p.Canonical)
	if len(args) > listedBytes {
		args = strings.ToValidUTF8(args[:listedBytes], "") + "..."
	}
	line := "- " + p.Tool + " " + args
	if len(made) > 0 {
		names := make([]string, len(made))
		for i, c := range made {
			names[i] = c.Tool
		}
		line += " (its code called: " + strings.Join(names, ", ") + ")"
	}
	return line
}

// mayRunAgain reports whether the command of a key, which lost its spare sandbox before it had a result, may be sent once
// more: the repeat of what came before it did not stop, and its code called nothing that forbids it.
func (b *box) mayRunAgain(key core.ToolKey) bool {
	b.mu.Lock()
	rerun, work := b.rerun, b.runner
	b.mu.Unlock()
	if !rerun || work == nil {
		return false
	}
	made, err := work.ScriptCalls(key)
	if err != nil || !journal.MayRepeat(made) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.news = true
		return false
	}
	return true
}

// lostSpare reports whether the run lost a sandbox on a machine that may be taken back, and a repeat decides what happens
// with the calls that have no result.
func (b *box) lostSpare() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.toRepeat || b.rerun
}

// away is what happens after a call of a spare sandbox got no answer: the broker is asked every awayLook whether the sandbox
// still runs, and after awayLongest it is given up. since is when the call was sent.
func (b *box) away(ctx context.Context, since time.Duration) error {
	rt := b.s.d.RT
	rt.Sleep(awayLook)
	if err := ctx.Err(); err != nil {
		return err
	}
	work := b.during()
	if err := b.turn(ctx); err != nil {
		return err
	}
	defer b.pass()
	b.mu.Lock()
	bound, spare := b.bound, b.ref.Spare
	b.mu.Unlock()
	if !bound || !spare {
		return nil
	}
	if alive, err := b.alive(work); err == nil && !alive {
		b.mu.Lock()
		b.doubt = true
		b.mu.Unlock()
	} else if rt.Steady()-since >= 2*awayLongest {
		b.giveUpSandbox(ctx, work)
	}
	return nil
}

// giveUpSandbox gives a spare sandbox back without a save, so that the lost commands run again elsewhere. The caller has
// the turn.
func (b *box) giveUpSandbox(ctx, work context.Context) {
	b.mu.Lock()
	b.owe()
	b.steady = true
	if b.lostAt == 0 {
		b.lostAt = b.s.d.RT.Steady()
	}
	b.mu.Unlock()
	_, _ = b.abandon(ctx, work) // a copy that lost the run leaves it to the next holder
}

// Abandon implements engine.SpareSandbox.
func (s *Sessions) Abandon(r engine.Run) {
	b := s.known(r)
	if b == nil {
		return
	}
	work := b.during()
	s.spawn("sandbox/abandon", func() {
		if b.turn(work) != nil {
			return
		}
		defer b.pass()
		b.mu.Lock()
		spare := b.bound && b.ref.Spare
		b.mu.Unlock()
		if spare {
			b.giveUpSandbox(work, work)
		}
	})
}
