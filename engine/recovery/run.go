package recovery

import (
	"context"
	"errors"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// errHere means that the engine has not let go of the run yet: the copy found out itself that somebody else ran it before.
var errHere = errors.New("recovery: the engine still has the run")

// look looks after one run until that is done. A run for which it does not succeed is left as it is: the engine finds it in
// progress and without a task ten seconds after the takeover, and asks for recovery again.
func (t *takeover) look(row runstate.RunRow) {
	for try := 1; ; try++ {
		err := t.handle(&row)
		if err == nil || t.leaving() {
			return // of a run that is given away only the held time is of interest, and that comes before any error
		}
		// A position that stays taken has an entry that does not count and cannot be replaced: no end of the run can be
		// written behind what is left of its journal.
		if errors.Is(err, errJournal) || errors.Is(err, journal.ErrBody) || try == runTries && errors.Is(err, journal.ErrTaken) {
			err = t.parkUnread(&row)
		}
		switch {
		case err == nil, errors.Is(err, engine.ErrLost):
			return
		case try == runTries:
			t.r.count(func(s *Stats) { s.LeftOver++ })
			return
		}
		if t.pause(try) != nil {
			return
		}
	}
}

// handle does what one run needs, in the order in which a second death in the middle does the least harm. After an error it
// is begun anew, and what was done already stays as it is then.
func (t *takeover) handle(row *runstate.RunRow) error {
	h := newHeld(t, row)
	unread := h.read()
	if unread == nil && t.broken(h) && asks(row, h.entries) {
		if err := t.wait(); err != nil {
			return err
		}
	}
	if err := t.closeInterval(row, h.entries); err != nil {
		return err
	}
	switch {
	case t.leaving(): // the next holder does the rest
		return nil
	case errors.Is(unread, journal.ErrChain):
		changes, err := t.changes(row)
		if err != nil {
			return err
		}
		return t.restart(h, changes)
	case unread != nil:
		return unread
	}

	settled, err := t.r.d.Lifecycle.Settle(t.ctx, t.f, *row, h.entries)
	if errors.Is(err, runstate.ErrState) {
		settled, err = true, t.fail(h, engine.Cause{Kind: engine.CauseStop})
	}
	if err != nil {
		return err
	}
	if settled {
		t.r.count(func(s *Stats) { s.Settled++ })
		return nil
	}

	changes, err := t.changes(row)
	if err != nil {
		return err
	}
	lost, err := t.lost(h, changes)
	if err != nil {
		return err
	}
	if lost {
		return t.restart(h, changes)
	}
	return t.handOver(h)
}

// handOver opens the epoch in the journal and gives the run to the engine. A run without an entry has nothing that an entry
// could name: the engine begins it.
func (t *takeover) handOver(h *held) error {
	if len(h.entries) > 0 && h.last.Epoch != t.f.Epoch {
		if err := h.open(); err != nil {
			return err
		}
	}
	if err := t.e.TakeOver(engine.Taken{Row: *h.row, Entries: h.entries, Last: h.last}); err != nil {
		if lost := t.holds(); lost != nil {
			return lost
		}
		return errHere
	}
	t.r.count(func(s *Stats) { s.TakenOver++ })
	return nil
}

// broken reports whether the work on the run ended in the middle: its holder died, or the holder before this one had not come
// to it yet after a death. After a hand-over a run goes on where its turn ended, and asks nobody again.
func (t *takeover) broken(h *held) bool {
	return t.grant.Takeover() || h.last.Epoch < t.grant.PreviousEpoch
}

// asks reports whether a model is asked as soon as the run goes on. It is not when the journal ends with an answer, whose
// calls or whose proof come first, or with the entry of a park or an end that the row does not show yet.
func asks(row *runstate.RunRow, entries []journal.Entry) bool {
	for i := len(entries) - 1; i >= 0; i-- {
		switch entries[i].Kind {
		case journal.KindOpen:
			continue
		case journal.KindAnswer, journal.KindClose:
			return false
		case journal.KindPark:
			return !noted(row).Before(entries[i].Pos)
		}
		return true
	}
	return true
}

// noted is the last entry that the row of a run names. It is written when the run parks.
func noted(row *runstate.RunRow) journal.Pos {
	return journal.Pos{Epoch: row.LastEpoch, Number: row.LastNumber}
}

// wait waits for the slot of the next question to a model. The held time of the holder before is closed after it, so the
// wait belongs to nobody: it is no fault of the job that others were hurt too.
func (t *takeover) wait() error {
	rt := t.r.d.RT
	for at := t.r.pace.slot(); !t.leaving(); {
		left := at - rt.Steady()
		if left <= 0 {
			break
		}
		rt.Sleep(min(left, lookAgain))
		if err := t.holds(); err != nil {
			return err
		}
	}
	return nil
}

// changes returns the change rows of this run.
func (t *takeover) changes(row *runstate.RunRow) (own []runstate.ChangeRow, err error) {
	err = t.write(func(ctx context.Context) error {
		all, err := t.r.d.State.ChangesOfOrder(ctx, row.Org, row.Order)
		own = nil
		for i := range all {
			if all[i].Key.Run == row.ID {
				own = append(own, all[i])
			}
		}
		return err
	})
	return own, err
}

// lost reports whether entries are gone that were confirmed, although what is left is a chain:
//
//   - the row names a later entry than the last one that is there;
//   - the run has change rows, and its journal does not say that it began;
//   - a call started, and its answer is not there. An answer is confirmed before its first call starts. Only the loop of the
//     engine writes answers: a run whose loop is somewhere else is not looked at in this way.
//
// It reports true as well when nobody can rule this out for a change that must not be made twice: its answer is not there,
// and its owner says nothing. No answer never means that nothing happened.
//
// On the way it closes the key of every call whose answer is not there. Such a call was only planned, and normally nobody
// will ever make it. But the answer may still be on its way: the holder before wrote the row, stood still, and will go on as
// if nothing had happened.
func (t *takeover) lost(h *held, changes []runstate.ChangeRow) (bool, error) {
	if h.last.Before(noted(h.row)) {
		return true, nil
	}
	begun, answered := false, core.Turn(0)
	for _, e := range h.entries {
		if e.Kind != journal.KindOpen && e.Kind != journal.KindAnswer {
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return false, err
		}
		switch m := body.(type) {
		case *journalv1.Open:
			begun = begun || m.GetStart() != nil
		case *journalv1.Answer:
			answered = max(answered, core.Turn(m.GetTurn()))
		}
	}
	if !begun {
		return len(changes) > 0, nil
	}
	if h.row.Loop != core.LoopEngine {
		return false, nil
	}
	for i := range changes {
		c := &changes[i]
		if c.Key.Turn <= answered || c.State == core.ChangeRefused {
			continue
		}
		if c.State == core.ChangePlanned {
			state, answer, err := t.closeKey(h, c)
			switch {
			case err != nil:
				return false, err
			case answer == noReply && c.Effect != core.EffectRepeatable:
				return true, nil // restart asks once more, and writes that nobody knows
			case answer != replied:
				continue // a change that may be repeated, or a call in the sandbox: the run goes on, and the engine settles the row
			}
			if err := t.settle(c, state); err != nil {
				return false, err
			}
		}
		if c.State != core.ChangeRefused {
			return true, nil
		}
	}
	return false, nil
}

// reply says whether the owner of a tool answered for a key.
type reply uint8

const (
	notAsked reply = iota // the call works in the sandbox, or the shard is lost
	noReply               // the owner gave no answer, or cannot be asked
	replied               // the state is what the owner knows, which can be that nobody knows
)

// closeKey asks the owner of a tool what became of a call and closes its key for ever (FG59, RC26). Without an answer the
// state is unknown.
func (t *takeover) closeKey(h *held, c *runstate.ChangeRow) (core.ChangeState, reply, error) {
	if err := h.know(); err != nil {
		return core.ChangeUnknown, notAsked, err
	}
	if sandbox, err := t.worksInSandbox(h, c); err != nil || sandbox {
		return core.ChangeUnknown, notAsked, err
	}
	var out port.CloseOutcome
	answered, err := t.tools(h, "recovery/close-key", func(ctx context.Context) (err error) {
		out, err = t.r.d.Tools.CloseKey(ctx, h.rc, c.Tool, c.Key)
		return err
	})
	switch {
	case err != nil:
		return core.ChangeUnknown, notAsked, err
	case !answered:
		return core.ChangeUnknown, noReply, nil
	case out.State == port.CloseRefused:
		return core.ChangeRefused, replied, nil
	case out.State == port.CloseDone:
		switch out.Result.Status {
		case port.ToolOK, port.ToolReplayed, port.ToolError:
			return core.ChangeDone, replied, nil
		} // any other status is no answer of the tool, so it does not say that the change was made
	}
	return core.ChangeUnknown, replied, nil
}

// worksInSandbox reports whether a call works in the sandbox. The tool gateway is never asked to close the key of such a
// call: it does not know it, and would say of a command that may have run that it did not. The row does not tell, so a call
// of the same tool is planned once more. Its arguments may be lost, and planning runs nothing, so it has none. When that
// gives no plan, only a change in an outside system is taken for one that the gateway knows.
func (t *takeover) worksInSandbox(h *held, c *runstate.ChangeRow) (bool, error) {
	var plan port.ToolPlan
	planned, err := t.tools(h, "recovery/plan", func(ctx context.Context) (err error) {
		plan, err = t.r.d.Tools.Plan(ctx, h.rc, port.ToolCall{
			Number: c.Key.Call, ProviderID: "recovery", Tool: c.Tool, Arguments: []byte("{}"), Origin: port.OriginEngineLoop,
		})
		return err
	})
	if !planned {
		return c.Scope != core.ScopeOutside, err
	}
	return plan.Sandbox, err
}

// tools asks the tool gateway a few times, and reports whether it answered. The error is that of a lost shard.
func (t *takeover) tools(h *held, point string, fn func(ctx context.Context) error) (bool, error) {
	for try := 0; try < closeTries && h.rc.Manifest.Doc != nil; try++ {
		if t.once(point, fn) == nil {
			return true, nil
		}
		if err := t.pause(try); err != nil {
			return false, err
		}
	}
	return false, nil
}

// settle writes what became of a call to its row.
func (t *takeover) settle(c *runstate.ChangeRow, state core.ChangeState) error {
	err := t.write(func(ctx context.Context) error {
		return t.r.d.State.SettleChange(ctx, t.f, c.Key.Org, c.Key, state, "")
	})
	if errors.Is(err, runstate.ErrState) { // the row says so already
		err = nil
	}
	c.State = state
	return err
}

// parkUnread parks a run whose journal does not answer, or cannot be read or written any more. There is no entry about it,
// because none can be written.
func (t *takeover) parkUnread(row *runstate.RunRow) error {
	err := t.r.d.Lifecycle.Park(t.ctx, newHeld(t, row), core.ParkJournalUnavailable, time.Time{}, "")
	if err == nil {
		t.r.count(func(s *Stats) { s.Parked++ })
	}
	return err
}
