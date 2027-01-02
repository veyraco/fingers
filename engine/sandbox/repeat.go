package sandbox

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/internal/halting"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
)

// When a sandbox on a machine that the host may take back is lost, or given back without a save, the commands that changed
// its files since the newest stored ones are run again on a machine that stays, and nobody pays for the time (FG39).
// Invariants:
//
//   - only a sandbox whose machine was taken away, or that the engine gave up itself, is made good. Any other loss ends
//     its calls with words that name the cause: nothing is run again, no time is noted as lost, and the run takes no
//     spare machine again, so what is written off is never run later;
//   - exactly the calls after the position of the stored files are run again, in their order, under their keys, and no model
//     is asked;
//   - a command whose code made a call that changes something or is counted is not run again (journal.MayRepeat). One whose
//     code only read is run again with a door that answers from the record alone (engine.LostWork.ReplayScript); code that
//     asks for anything else than it did the first time gets no answer, and its command is named as lost;
//   - a command without a result is sent once more at most, only after a spare sandbox, and only when the calls of its
//     code allow it, which is asked after the door of the command was cut;
//   - when the sandbox of the repeat is lost, the repeat stops: nothing runs a third time;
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
	listedCalls    = 20              // how many calls of a command's code the notice names

	stoppedRepeat = ^uint64(0) // box.sentRepeat of a repeat whose sandbox an older holder lost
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
	for at, seen := range b.log {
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
	pending := b.repeating || len(b.unanswered) > 0 || len(b.commands) > 0
	b.mu.Unlock()
	if !owed || noted || work == nil {
		return nil
	}
	calls, err := b.lostRecords(ctx, stored)
	if err != nil {
		return err
	}
	if len(calls) == 0 && !pending { // everything was stored: nothing is lost but the machine
		// The journal says it when the machine was taken. A broker that cannot say why leaves no line and holds up nothing.
		// Bind may still fail and bring the run here again, so the line is only owed here.
		cause, err := b.cause(ctx)
		b.mu.Lock()
		b.lineOwed = b.lineOwed || err == nil && cause == port.SandboxCauseMachineTaken
		b.toRepeat, b.selfGone, b.lostAt = false, false, 0
		b.mu.Unlock()
		return nil
	}
	cause, err := b.cause(ctx)
	if err != nil {
		return err
	}
	if cause != port.SandboxCauseMachineTaken {
		return b.writeOff(ctx, work, cause)
	}
	// The time lost so far is stored with the note, so a later holder does not lose it.
	b.mu.Lock()
	b.timeLost()
	now := b.s.d.RT.Steady()
	lost := now - b.lostAt
	b.mu.Unlock()
	if err := work.NoteRepeat(ctx, lost); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.noted, b.steady, b.selfGone, b.lostAt = true, true, false, now
	return nil
}

// cause is why the spare sandbox of the run is lost. One that the engine gave up itself counts as taken away (FG39): its
// machine did not answer, or its code asked for an act that has to run on a machine that stays. So does one whose repeat an
// older holder noted: that holder asked, and the newest sandbox of the run is by now the one of the repeat.
func (b *box) cause(ctx context.Context) (port.SandboxCause, error) {
	b.mu.Lock()
	rc, ours := b.rc, b.selfGone || b.repeating
	b.mu.Unlock()
	if ours {
		return port.SandboxCauseMachineTaken, nil
	}
	var held port.SandboxState
	err := bounded(b.s.d.RT, ctx, askFor, func(ctx context.Context) (err error) {
		held, err = b.s.d.Broker.Find(ctx, rc)
		return err
	})
	return held.Cause, err
}

// writeOff is the end of a spare sandbox that was lost and is not made good. The caller has the turn.
func (b *box) writeOff(ctx context.Context, run engine.LostWork, cause port.SandboxCause) error {
	// The row says that the run takes no spare machine again: a later loss would else run again what is written off here.
	if err := run.NoteStays(ctx); err != nil {
		return err
	}
	file := "engine/tool_result_lost_unknown.txt"
	switch cause {
	case port.SandboxCauseOutOfMemory:
		file = "engine/tool_result_lost_memory.txt"
	case port.SandboxCauseCrashed:
		file = "engine/tool_result_lost_crash.txt"
	case port.SandboxCauseClosed:
		file = "engine/tool_result_lost_closed.txt"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.toRepeat, b.rerun, b.steady, b.news = false, false, true, true
	b.lostAt, b.trouble = 0, 0
	b.endedBy, b.endedIn = file, b.opened
	clear(b.log)
	return nil
}

// endedText returns the text for a call that was sent to the given sandbox, empty when that one was not written off.
func (b *box) endedText(in uint64) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.endedIn != in {
		return ""
	}
	return b.endedBy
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
	// A repeat is not one call's work, so its commands do not run under the context of the call that waits for it. They end
	// with the box, and with the halt of the run, whose cause an adapter needs (port.SandboxBroker.Exec).
	asks, done := follow(work, run)
	defer done()
	rt := b.s.d.RT
	b.mu.Lock()
	if b.lostAt == 0 {
		b.lostAt = rt.Steady()
	}
	stopped := b.sentRepeat != 0 && b.sentRepeat != b.opened
	opened := b.opened
	b.mu.Unlock()
	var recorded time.Duration
	var changed bool
	var lost []string
	covered := stored
	began := rt.Steady()
	for i, call := range calls {
		covered = engine.Position(call.Key)
		if stopped || lost != nil { // the repeat has stopped: the rest is only named
			lost = append(lost, listed(call.Plan, nil))
			continue
		}
		made, err := run.ScriptCalls(call.Key)
		if err != nil {
			return err
		}
		recorded += call.Took
		if !journal.MayRepeat(made) || call.Unplanned || i >= repeatCommands || recorded > repeatLongest || rt.Steady()-began >= repeatLongest {
			lost = append(lost, listed(call.Plan, made))
			continue
		}
		// A halted run sends nothing more, also no command that ran before. The repeat stays owed.
		if cause := haltCause(asks); cause != nil {
			return cause
		}
		end, err := run.ReplayScript(call.Key)
		if err != nil {
			return err
		}
		b.mu.Lock()
		b.sentRepeat = opened
		b.mu.Unlock()
		var result port.ToolResult
		err = bounded(rt, asks, repeatLongest-(rt.Steady()-began), func(ctx context.Context) (err error) {
			result, err = b.s.d.Broker.Exec(ctx, ref, call.Key, b.timed(call.Plan))
			return err
		})
		missed := end()
		if err == nil {
			b.mu.Lock()
			b.heard(&result, opened)
			b.mu.Unlock()
		}
		if err != nil && haltCause(asks) != nil {
			return err // the halt ended the call: that says nothing about the sandbox
		}
		if err != nil {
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
		case missed || call.Exit.Differs(engine.OutcomeOf(result)):
			lost = append(lost, listed(call.Plan, made))
		case call.Body != nil && !bytes.Equal(call.Body, result.Body):
			changed = true
		}
	}
	cut, err := b.cutCommands(work, run, calls, stopped || lost != nil)
	if err != nil {
		return err
	}
	lost = append(lost, cut...)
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
	b.noted, b.repeating, b.lostAt, b.sentRepeat = false, false, 0, 0
	b.troubleOver()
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

// follow returns a context that ends with work, and with the cause of the run when the run is halted.
func follow(work context.Context, run engine.LostWork) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(work)
	off := func() {}
	if r, ok := run.(halting.Run); ok {
		off = r.OnHalt(cancel)
	}
	return ctx, func() {
		off()
		cancel(nil)
	}
}

// haltCause returns the cause when the context ended for a stop of the run or for its loss, nil otherwise.
func haltCause(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, port.ErrStopped) || errors.Is(cause, port.ErrLost) {
		return cause
	}
	return nil
}

// cutCommands decides about the commands that lost their sandbox before they had a result, before the end of the repeat
// is noted: it returns the lines of those that are not run again, because the repeat stopped or because of what their code
// called. The others stay for Exec, which sends them once more. The caller has the turn.
func (b *box) cutCommands(
	ctx context.Context, run engine.LostWork, repeated []engine.SandboxCall, stopped bool,
) (lost []string, err error) {
	type pending struct {
		key  core.ToolKey
		plan port.ToolPlan
	}
	var open []pending
	b.mu.Lock()
	for _, c := range b.commands {
		if c.result != "" || c.kept || c.dropped ||
			slices.ContainsFunc(repeated, func(r engine.SandboxCall) bool { return r.Key == c.key }) {
			continue
		}
		plan := c.plan
		if plan.Tool == "" { // one of an older holder, of which only the name is known
			plan.Tool = c.tool
		}
		open = append(open, pending{c.key, plan})
	}
	b.mu.Unlock()
	for _, c := range open {
		resume, made, err := b.scriptCalls(ctx, run, c.key)
		if err != nil {
			return nil, err
		}
		if stopped || !journal.MayRepeat(made) {
			lost = append(lost, listed(c.plan, made))
			continue
		}
		resume()
	}
	return lost, nil
}

// scriptCalls cuts the door of a command whose sandbox is lost, so that nothing that the code there left is served any
// more, and returns then what its code called. resume opens the door again for the command when it is sent once more.
func (b *box) scriptCalls(
	ctx context.Context, run engine.LostWork, key core.ToolKey,
) (resume func(), made []journal.ScriptCall, err error) {
	if err := bounded(b.s.d.RT, ctx, repeatLongest, func(ctx context.Context) (err error) {
		resume, err = run.CutScript(ctx, key)
		return err
	}); err != nil {
		return nil, nil, err
	}
	made, err = run.ScriptCalls(key)
	return resume, made, err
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
	// The name of a call that failed in planning is whatever the code wrote, so only planned calls are named.
	var names []string
	planned := 0
	for _, c := range made {
		if c.Effect == 0 {
			continue
		}
		if planned++; planned <= listedCalls {
			names = append(names, strconv.Quote(c.Tool))
		}
	}
	if planned > listedCalls {
		names = append(names, "and "+strconv.Itoa(planned-listedCalls)+" more")
	}
	if planned > 0 {
		line += " (its code called: " + strings.Join(names, ", ") + ")"
	}
	return line
}

// sendAgain reports whether a command whose sandbox was lost may be sent once more, and notes that it is. spare says that the
// lost sandbox stood on a machine that may be taken back.
func (b *box) sendAgain(ctx context.Context, c *command, spare bool) bool {
	b.mu.Lock()
	no := !spare || c.again || c.dropped || !b.rerun || b.runner == nil
	work := b.runner
	b.mu.Unlock()
	if no {
		return false
	}
	resume, made, err := b.scriptCalls(ctx, work, c.key)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil || !journal.MayRepeat(made) {
		b.news = true
		return false
	}
	c.again = true
	resume()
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
	} else if rt.Steady()-since >= awayLongest {
		b.giveUpSandbox(ctx, work)
	}
	return nil
}

// giveUpSandbox gives a spare sandbox back without a save, so that the lost commands run again elsewhere. The caller has
// the turn.
func (b *box) giveUpSandbox(ctx, work context.Context) {
	b.mu.Lock()
	b.owe()
	b.steady, b.selfGone = true, true // ours also when the release gets no answer
	b.timeLost()
	b.troubleSince(b.s.d.RT.Steady())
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
