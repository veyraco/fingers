package recovery

import (
	"context"
	"errors"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/internal/unanswered"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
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
		switch {
		case errors.Is(err, runstate.ErrHandle): // the owners of its calls cannot be asked, now or ever
			err = t.parkNoHandle(&row)
		case errors.Is(err, errJournal) || errors.Is(err, journal.ErrBody) || try == runTries && errors.Is(err, journal.ErrTaken):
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

// lookAlone looks after a run that is taken up alone: it waits until nothing else is waiting on this copy, and keeps the
// next such run waiting until this one has got further, has parked or has ended, at the latest for aloneFor. Only the run
// in hand is counted, so a death of the copy adds nothing to the others. When the turn comes, a new interval of held time
// opens, before anything of the journal is read.
//
// The store does not give the one row of a run that has not ended and whose job handle does not open (runstate.ErrHandle,
// also ErrHandleLost). A park for that handle ends the turn all the same, so such a run is looked for in the list of the
// shard, which carries no handle (listed). Every other failure to read the row keeps the next run waiting.
func (t *takeover) lookAlone(row runstate.RunRow) {
	rt := t.r.d.RT
	for t.r.line.length() > 0 && !t.leaving() && t.holds() == nil {
		rt.Sleep(lookAgain)
	}
	if !t.leaving() && t.holds() == nil {
		_ = t.closeInterval(&row, nil) // it fails only with the shard; a run that has no place any more stays as it is
	}
	t.look(row)
	for until := rt.Steady() + aloneFor; !t.leaving() && t.holds() == nil && rt.Steady() < until; rt.Sleep(lookAgain) {
		var now runstate.RunRow
		err := t.once("recovery/state", func(ctx context.Context) (err error) {
			now, err = t.r.d.State.Run(ctx, row.Org, row.ID)
			return err
		})
		if errors.Is(err, runstate.ErrHandle) {
			now, err = t.listed(row.Org, row.ID)
		}
		if err == nil && (now.State != core.RunRunning || now.Tries == 0) {
			return
		}
	}
}

// listed returns a run as the list of its shard shows it, without its job handle. A run that is not listed needs no holder
// (runstate.Store.RunsOfShard): it is not running, and the zero row says so. The pages are searched until the run is found,
// so nothing depends on the order of the list. Each page is asked for once.
func (t *takeover) listed(org core.OrgID, run core.RunID) (runstate.RunRow, error) {
	var after runstate.RunCursor
	for {
		var page []runstate.RunRow
		if err := t.once("recovery/state", func(ctx context.Context) (err error) {
			page, err = t.r.d.State.RunsOfShard(ctx, t.f, after, pageOfRuns)
			return err
		}); err != nil {
			return runstate.RunRow{}, err
		}
		for _, row := range page {
			if row.Org == org && row.ID == run {
				return row, nil
			}
		}
		if len(page) < pageOfRuns {
			return runstate.RunRow{}, nil
		}
		after = runstate.RunCursor{Org: page[len(page)-1].Org, Run: page[len(page)-1].ID}
	}
}

// The engine finds this gate by the method (engine/api.go, oneAtATime) and goes on without one when it does not fit.
var _ interface {
	Alone(int16, func() func() bool)
} = (*Recovery)(nil)

// Alone gives a run that the engine is about to begin its turn among the runs that are taken up alone, in the same line as
// those that were taken over. It does not wait: start is called when the turn comes, and the next run waits until over
// reports true, or for aloneFor. The order of the run is not known here, so it goes with the background work of its number.
func (r *Recovery) Alone(tries int16, start func() (over func() bool)) {
	rt := r.d.RT
	rt.Go("recovery/alone", func() {
		r.alone.each(1, func(int) core.Priority { return aloneTurn(tries, core.PriorityBackground) }, func(int) {
			for r.line.length() > 0 {
				rt.Sleep(lookAgain)
			}
			over := start()
			for until := rt.Steady() + aloneFor; !over() && rt.Steady() < until; {
				rt.Sleep(lookAgain)
			}
		})
	})
}

// count counts the takeover of a run before anything of it is read, and reports whether the run is spent. After a planned
// hand-over nothing is counted.
func (t *takeover) count(row *runstate.RunRow) (spent bool, err error) {
	if !t.grant.Takeover() {
		return row.Tries >= runstate.MaxTries, nil
	}
	err = t.write(func(ctx context.Context) error {
		tries, over, err := t.r.d.State.CountTry(ctx, t.f, row.Org, row.ID)
		if err == nil {
			row.Tries, spent = tries, over
		}
		return err
	})
	return spent, err
}

// parkNoProgress parks a run that was taken over too often without getting further. Its journal is not read, so there is
// no entry about it, and its rows stay as they are. The held time of the holder before ends first.
func (t *takeover) parkNoProgress(row *runstate.RunRow) error {
	if err := t.closeInterval(row, nil); err != nil {
		return err
	}
	h := newHeld(t, row)
	if err := h.takeHandle(); errors.Is(err, engine.ErrLost) { // a park needs no handle
		return err
	}
	err := t.r.d.Lifecycle.Park(t.ctx, h, core.ParkNoProgress, time.Time{}, "")
	if errors.Is(err, runstate.ErrState) { // the order was closed: nobody would wake the run
		gone := newHeld(t, row)
		gone.rc.Handle = h.rc.Handle
		_, err = t.r.d.Lifecycle.Fail(t.ctx, gone, engine.Cause{Kind: engine.CauseStop, Unread: true})
		return err
	}
	if err == nil {
		t.r.count(func(s *Stats) { s.NoProgress++ })
	}
	return err
}

// parkNoHandle parks a run whose job handle did not open in the tries that recovery makes (takeHandle). There is no entry
// about it (core.ParkHandleUnavailable), and its rows stay as they are. The held time of the holder before has ended by now.
func (t *takeover) parkNoHandle(row *runstate.RunRow) error {
	err := t.r.d.Lifecycle.Park(t.ctx, newHeld(t, row), core.ParkHandleUnavailable, time.Time{}, "")
	if errors.Is(err, runstate.ErrState) { // the order was closed: nobody would wake the run
		_, err = t.r.d.Lifecycle.Fail(t.ctx, newHeld(t, row), engine.Cause{Kind: engine.CauseStop, Unread: true})
		return err
	}
	if err == nil {
		t.r.count(func(s *Stats) { s.NoHandle++ })
	}
	return err
}

// handle does what one run needs, in the order in which a second death in the middle does the least harm. After an error it
// is begun anew, and what was done already stays as it is then.
func (t *takeover) handle(row *runstate.RunRow) error {
	switch spent, err := t.count(row); {
	case errors.Is(err, runstate.ErrState) || errors.Is(err, runstate.ErrNotFound): // the run is in progress no more
		return nil
	case err != nil:
		return err
	case spent:
		return t.parkNoProgress(row)
	}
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
		case journal.KindOpen, journal.KindScriptCalls: // code made these calls while the last answer had an open one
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
//   - a holder before found so and was cut off before it had written the end of the attempt: its open entry carries the mark
//     (journal.LostPart);
//   - the row names a later entry than the last one that is there;
//   - the run has change rows, and its journal does not say that it began;
//   - a call started, and its answer is not there. An answer is confirmed before its first call starts. This holds for a run with
//     an external loop too: the engine writes an answer for each of its calls (engine/external.go).
//
// It reports true as well when nobody can rule this out for a change that must not be made twice: its answer is not there,
// and its owner says nothing. No answer never means that nothing happened. The rule about such a call is that of the package
// unanswered, and the engine follows it too.
//
// On the way it closes the key of every call whose answer is not there. Such a call was only planned, and normally nobody
// will ever make it. But the answer may still be on its way: the holder before wrote the row, stood still, and will go on as
// if nothing had happened.
func (t *takeover) lost(h *held, changes []runstate.ChangeRow) (bool, error) {
	if marked, err := journal.LostPart(h.entries); err != nil || marked {
		return marked, err
	}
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
	for i := range changes {
		c := &changes[i]
		if c.Key.Turn <= answered || c.State == core.ChangeRefused {
			continue
		}
		owners, err := t.owners(h)
		if err != nil {
			return false, err
		}
		fate, err := owners.Fate(c)
		if err != nil {
			return false, err
		}
		if fate.Said {
			if err := t.settle(c, fate); err != nil {
				return false, err
			}
		}
		if !fate.GoesOn {
			return true, nil // where nobody said anything, restart asks once more
		}
		// A row that nobody said anything about stays planned. The engine writes that nobody knows once the run goes on: here
		// everything may be done anew, and the row would then say that a call started.
	}
	return false, nil
}

// owners asks the owners of the tools about the calls of a run.
func (t *takeover) owners(h *held) (unanswered.Owners, error) {
	err := h.takeHandle() // no owner is asked without the handle
	if err == nil {
		err = h.know()
	}
	return unanswered.Owners{Tools: t.r.d.Tools, Run: h.rc, Try: func(what string, fn func(ctx context.Context) error) (bool, error) {
		return t.tools(h, "recovery/"+what, fn)
	}}, err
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

// settle writes what became of a call to its row, with what the owner said of a change that it made outside (FG58).
func (t *takeover) settle(c *runstate.ChangeRow, fate unanswered.Fate) error {
	err := t.write(func(ctx context.Context) error {
		return t.r.d.State.SettleChange(ctx, t.f, c.Key.Org, c.Key, fate.State, fate.Result)
	})
	if errors.Is(err, runstate.ErrState) { // the row says so already
		err = nil
	}
	c.State = fate.State
	return err
}

// parkUnread parks a run whose journal does not answer, or cannot be read or written any more. There is no entry about it,
// because none can be written.
func (t *takeover) parkUnread(row *runstate.RunRow) error {
	h := newHeld(t, row)
	if err := h.takeHandle(); errors.Is(err, engine.ErrLost) { // a park needs no handle
		return err
	}
	err := t.r.d.Lifecycle.Park(t.ctx, h, core.ParkJournalUnavailable, time.Time{}, "")
	if err == nil {
		t.r.count(func(s *Stats) { s.Parked++ })
	}
	return err
}
