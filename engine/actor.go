package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine/internal/unanswered"
	"github.com/veyraco/fingers/engine/script"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// actor is one run of a job in this copy. Its task is the single writer of the run (FG7): nobody else changes what is
// here, except the mailbox, which has a lock, and halt.
type actor struct {
	e     *Engine
	shard *shardRuns
	halt  *halt
	box   mailbox
	bell  core.Queue // rung when something came that a waiting run may want to know
	taken *Taken     // set when recovery hands the run over

	// The calls of the run that may be made again and that were sent before it came here. Nobody knows what became of them.
	doubtful []core.ToolKey
	// The rows that were planned before the run came here, have no result yet and are left for their first keys: those of the
	// commands of the sandbox, and those of changes outside it that this epoch planned. Those in doubtful may have been sent.
	// See reconcile, answered and closeCommands.
	commands []*runstate.ChangeRow

	// What the sandbox session is told (spare.go).
	takenUp bool        // an older holder had the run; set before the loop starts
	acted   atomic.Bool // the order has a row of an act outside, or one is about to be written
	// The call of script__run that asked a question row of commands, by the key of the row; no entry for a question that
	// stands in no journal entry (see scriptOver).
	parents map[core.ToolKey]uint16
	// The tool of a question that may have been sent, that its script did not ask again and of which nobody can say whether
	// it was made. The run parks behind the entry with the result of script__run (closeQuestion, results).
	doubtOf string

	// While the life cycle resumes the run: picks those of the yeses it gives that no call has used.
	unused func(yes []port.Yes) []port.Yes
	// The digests under which the journal holds the calls of this turn and the questions of its scripts, by number.
	entered map[uint16]core.Digest
	// The questions of scripts of this turn that were asked before the run came here and have no result, by the call of
	// script__run and their number, each with its digest. What script__run leaves of them uses up its yes (answered).
	begun map[uint16]map[uint16]core.Digest

	earlier runstate.EarlierChanges // see Run.Earlier; set while the run parks

	// The orders that results of the run named and that no notice has told about since; see waitsFor (FG49).
	awaits []core.OrderID

	row   runstate.RunRow
	order runstate.OrderRow
	// carded is the turn in which a call of an answer became a card; zero: none.
	carded core.Turn
	host   moving // the procedure of the host
	rc     port.RunContext
	fence  core.Fence
	ref    journal.Ref
	state  store
	loop   loop
	live   live

	conn   port.ConnectionRef
	pools  map[port.ConnectionRef]port.PoolRecord // the pool behind a pair, where one is known; replaced, never written to
	model  dialect.ModelRecord
	prefix *prompt.Prefix
	pieces *prompt.Pieces // nil while a waiting run gave them up; nothing else holds the conversation
	core   []byte         // the memory core, read once at the start (FG25)

	// The run keeps no run waiting that is taken up alone any more: it got further, or its task ended.
	through atomic.Bool

	last     journal.Pos
	shut     error          // why the journal takes no entry any more; set only for a parked run
	acked    int32          // the signals that the row says were applied
	first    []message      // what the conversation begins with
	injected []message      // notices that are not in the conversation yet
	returned bool           // the work was given back to the model because its proof failed (effort)
	lostTold []lostQuestion // see actor.settleQuestion
	kept     []message      // notices that are in it and in the journal, and that no event has told about
	unsaved  []message      // notices that are in it, and in no entry yet
	images   map[string]bool
	told     map[prompt.Limit]bool
	notes    int
	changes  int   // the changing calls of the run that the task was told about, and those past the cap
	changed  int   // how many of them were there when they were summed up last
	broken   error // the conversation could not be read or built for a hook
	context  any   // what the context hook keeps about the run

	usage  port.Usage
	stop   dialect.StopReason
	totals *journalv1.Totals
	// What the run has read (Flags). Only its own task replaces it, and nobody changes what it points to.
	flagsRead atomic.Pointer[runstate.Flags]

	began time.Duration // when the run got its place here, on the steady clock
	// byRow says that a stop ends the run by its row alone: its journal is not read and no entry is written.
	byRow  bool
	leaves bool          // the run saw its shard leaving; the lock of the engine guards it
	spent  time.Duration // the closed intervals of the order
	// Time that was lost through a machine of the platform (runstate.SpareRecord.FaultSeconds), in nanoseconds: of spent
	// over all attempts, and of this run. A repeat adds to both from the task of a tool (repeat.go).
	lost, ranLost atomic.Int64
	repeating     atomic.Bool   // what the newest note of the run says about a repeat (runstate.SpareRecord.Repeating)
	redo          atomic.Uint32 // model steps of turns up to this one make good what was lost (port.StepRequest.Redo)
	spareUsed     atomic.Bool   // no sandbox of the run stands on a machine that may be taken back any more
	replaced      atomic.Uint32 // machines that were replaced and that no line of the journal says yet (FG39)
	// noting holds one token: whoever notes something about spare machines on the row has it from the look at spareUsed to
	// the end of the write, so that a note cannot overtake another one (repeat.go).
	noting     core.Queue
	replayed   atomic.Pointer[replayDoor] // the door of a command that is run again (command.go)
	call       core.CallID                // the model call of the turn
	asked      time.Duration
	retryUntil time.Duration
	sentPool   string // the pool that the request of the model call in flight was built for
	moves      int    // the moves of the route that the model call of the turn has met
	// renewed is the connection that answered the model call of the turn with a renewed credential; it is repeated once.
	renewed port.ConnectionRef
	// named holds, for each connection whose last answer in this turn was busy and named a time, that time.
	named map[port.ConnectionRef]time.Time
	spans turnTimes
}

func newActor(e *Engine, s *shardRuns, row runstate.RunRow, f core.Fence) *actor {
	a := &actor{
		e: e, shard: s, row: row, fence: f, ref: journal.Ref{Org: row.Org, Run: row.ID}, halt: newHalt(context.Background()),
		bell: e.d.RT.NewQueue(1), images: map[string]bool{}, totals: &journalv1.Totals{}, began: e.d.RT.Steady(),
		rc: port.RunContext{Org: row.Org, Run: row.ID, Order: row.Order, Attempt: uint16(row.Attempt), Shard: row.RunShard},
	}
	a.noting = e.d.RT.NewQueue(1)
	a.noting.Put(struct{}{})
	a.box.seen, a.box.idle, a.acked = map[[16]byte]bool{}, -1, row.SignalApplied
	a.state = store{Store: e.d.State, a: a}
	a.live = live{rt: e.d.RT, to: e.d.Live, run: row.ID, length: e.c.LiveFrame}
	a.halt.on(func(halted) { a.bell.Put(nil) })
	return a
}

// Context implements Run.
func (a *actor) Context() port.RunContext { return a.rc }

// Fence implements Run.
func (a *actor) Fence() core.Fence { return a.fence }

// Row implements Run.
func (a *actor) Row() runstate.RunRow { return a.row }

// Turn implements Run.
func (a *actor) Turn() core.Turn { return a.loop.turn }

// Pieces implements Run.
func (a *actor) Pieces() *prompt.Pieces { return a.pieces }

// LastUsage implements Run.
func (a *actor) LastUsage() port.Usage { return a.usage }

// LastStop implements Run.
func (a *actor) LastStop() dialect.StopReason { return a.stop }

// Flags implements Run.
func (a *actor) Flags() runstate.Flags {
	f := a.flags()
	return runstate.Flags{PrivateRead: f.PrivateRead, Hosts: slices.Clone(f.Hosts)}
}

// flags is Flags without a copy of the hosts. Its caller must not change them.
func (a *actor) flags() runstate.Flags {
	if f := a.flagsRead.Load(); f != nil {
		return *f
	}
	return runstate.Flags{}
}

// SentBefore implements Run: reconcile noted the commands of older holders that may have been sent.
func (a *actor) SentBefore(key core.ToolKey) bool { return slices.Contains(a.doubtful, key) }

// Earlier implements Run.
func (a *actor) Earlier() runstate.EarlierChanges { return a.earlier }

// Totals implements Run.
func (a *actor) Totals() *journalv1.Totals { return proto.CloneOf(a.totals) }

// Connection implements Run.
func (a *actor) Connection() port.ConnectionRef { return a.conn }

// Progress implements Run.
func (a *actor) Progress(call uint16, text []byte) { a.loop.progress(call, text) }

func (a *actor) noteID() string { return fmt.Sprintf("notice-%d-%d", a.fence.Epoch, a.notes) }

// leaving reports whether the shard goes to another copy, and notes a yes: a run that ends because of a yes to this
// question has only left its place, also when the shard is kept before its task is over (gone). A later question never
// takes the note back: a task that goes on, for example until the other calls of its step are over, asks again.
func (a *actor) leaving() bool {
	a.e.mu.Lock()
	defer a.e.mu.Unlock()
	a.leaves = a.leaves || a.shard.leaving
	return a.shard.leaving
}

// life is the task of the run. A panic in it ends the attempt of this run and nothing else (DV-10).
func (a *actor) life() {
	defer a.e.gone(a)
	defer a.through.Store(true)
	defer a.halt.close()
	var verdict Verdict
	err := guarded(func() (err error) {
		verdict, err = a.play()
		return err
	})
	switch {
	case err != nil:
		a.e.caught(err)
		cause := err
		err = guarded(func() (err error) {
			verdict, err = a.settle(cause)
			return err
		})
		a.e.caught(err)
	case verdict == Parked || verdict == Ended:
		a.release()
	}
	a.e.count(func(s *Stats) {
		switch {
		case err == nil && verdict == Continue: // it was a look at a parked run
		case verdict == Lost || errors.Is(err, ErrLost) || a.halt.lost():
			s.Lost++
		case err != nil:
			s.Unsettled++
		case verdict == Parked:
			s.Parked++
		default:
			s.Ended++
		}
	})
}

// play is the run from its place to its end. An error is a reason to end or to park that settle carries out.
func (a *actor) play() (Verdict, error) {
	if a.row.State == core.RunParked {
		return a.visit()
	}
	if err := a.begin(); err != nil {
		if errors.Is(err, errOldRow) {
			return Continue, nil
		}
		return Ended, err
	}
	if a.rc.Loop == core.LoopSDK { // the number is reserved: the engine has one loop of its own, and no other one runs a job
		return Ended, notBuilt("the loop of a provider's SDK")
	}
	return a.loop.run(a.halt.write)
}

// settle ends or parks the run for a reason. When the journal takes no entry any more the run parks without one: its
// journal ends where it could last be written, and it goes on from there.
func (a *actor) settle(why error) (Verdict, error) {
	a.endTimes()
	if errors.Is(why, ErrLost) || a.halt.lost() {
		return Lost, ErrLost
	}
	a.release()
	ctx, l := a.halt.write, a.e.h.Lifecycle
	if !a.halt.stopped() { // a stop ends the run, whatever else happened
		why = a.parkUndefined(why)
	}
	fail := func(cause Cause) (Verdict, error) {
		if err := a.closeCommands(); err != nil {
			return Ended, err
		}
		cause.Incomplete = errors.Is(a.shut, journal.ErrChain) // a parked run whose journal lost entries (actor.unread)
		return l.Fail(ctx, a, cause)
	}
	if end, ok := errors.AsType[*ending](why); a.answers() && (ok && end.park != 0 || errors.Is(why, ErrNotBuilt)) {
		why = fmt.Errorf("engine: an answer does not wait: %v", why) // not wrapped: nothing below may take it for a park
	}
	verdict, err := Parked, error(nil)
	end, onPurpose := errors.AsType[*ending](why)
	switch {
	case errors.Is(why, errJournal):
		err = why
	// By the row alone: the journal is not read.
	case a.halt.stopped() && (a.byRow || a.row.ParkReason == core.ParkNoProgress || a.row.ParkReason == core.ParkHandleUnavailable):
		if verdict, err = fail(Cause{Kind: CauseStop, Unread: true}); err == nil {
			a.stopDone()
		}
	case a.halt.stopped():
		err = a.recordStop()
		if errors.Is(err, errJournal) && a.row.State == core.RunParked { // the life cycle ends it without an entry
			a.shut, err = err, nil
		}
		if err == nil {
			verdict, err = fail(Cause{Kind: CauseStop})
			a.stopDone()
		}
	case onPurpose && end.park != 0:
		a.earlier = end.earlier
		if end.note == NoteRightsUnknown { // here, on the task of the run, which reads the journal
			end.due = a.dueAfter(NoteRightsUnknown)
		}
		if end.park == core.ParkQuote {
			err = a.recordGrown()
		}
		if err == nil {
			err = l.Park(ctx, a, end.park, end.due, end.note)
		}
		if errors.Is(err, runstate.ErrState) {
			// Somebody closed the order in the meantime. Nobody would wake the run any more, so it ends.
			verdict, err = fail(Cause{Kind: CauseStop, Unread: a.byRow})
		} else if err == nil && end.park == core.ParkEarlierPayment {
			a.e.count(func(s *Stats) { s.EarlierPayments++ })
		} else if err == nil && end.park == core.ParkHandleUnavailable {
			a.e.count(func(s *Stats) { s.HandleParks++ })
		}
		a.earlier = runstate.EarlierChanges{}
	case onPurpose:
		verdict, err = fail(Cause{Kind: CauseLimit, Limit: end.limit})
	case errors.Is(why, ErrNotBuilt):
		err = l.Park(ctx, a, core.ParkAnswer, time.Time{}, why.Error())
	default:
		verdict, err = fail(Cause{Kind: CauseError, Err: why})
	}
	if errors.Is(err, errJournal) && a.row.State != core.RunParked {
		return Parked, l.Park(ctx, a, core.ParkJournalUnavailable, time.Time{}, "")
	}
	return verdict, err
}

// release gives the sandbox of the run back, if it has one. The run ends or parks whatever comes of it. A life cycle that has
// done it before, so that the end could name the files, loses nothing: the second time nothing happens. The name of the files is
// for the life cycle alone.
func (a *actor) release() {
	a.e.caught(guarded(func() error {
		a.foldUpdates()
		return nil
	}))
	a.e.caught(guarded(func() error {
		_, err := a.e.h.Sandbox.Release(a.halt.write, a)
		return err
	}))
}

func (a *actor) stopDone() {
	a.box.mu.Lock()
	at := a.box.stopAt
	a.box.mu.Unlock()
	a.e.count(func(s *Stats) {
		s.StopsApplied++
		if at > 0 {
			s.LongestStop = max(s.LongestStop, a.e.d.RT.Steady()-at)
		}
	})
}

// turnLook is how often a run looks whether its turn among the runs that are taken up alone has come.
const turnLook = 250 * time.Millisecond

// alone waits for the turn of a run that was taken over so often that it is taken up alone (FG30). The row is not moved
// meanwhile, so a death of the copy counts nothing for a run that waits. Its open interval is closed and none is opened: the
// wait is nobody's time (runstate.Store.PauseInterval), and the clock of the engine starts when the turn comes. A stop does
// not wait for the turn: the run is not begun and ends by its row alone (a.byRow). A hand-over of the shard leaves the run
// placed for the next holder.
func (a *actor) alone() error {
	gate, ok := a.e.h.Recovery.(oneAtATime)
	if !ok || a.row.Tries < runstate.AloneFrom {
		return nil
	}
	err := a.state.try(a.halt.write, func(ctx context.Context) error {
		return a.e.d.State.PauseInterval(ctx, a.fence, a.ref.Org, a.ref.Run, time.Time{})
	})
	if errors.Is(err, runstate.ErrState) || errors.Is(err, runstate.ErrNotFound) {
		return errOldRow // the run has no place any more
	}
	if err != nil {
		return err
	}
	var turn atomic.Bool
	gate.Alone(a.row.Tries, func() func() bool {
		turn.Store(true)
		return a.through.Load
	})
	for !turn.Load() && !a.halt.stopped() {
		if err := a.holds(); err != nil {
			return err
		}
		if a.e.Leaving(a.fence.Shard) {
			return errOldRow
		}
		a.e.d.RT.Sleep(turnLook)
	}
	if !turn.Load() && a.halt.stopped() {
		a.byRow = true
		return ErrStopped
	}
	a.began = a.e.d.RT.Steady()
	return nil
}

// errOldRow means that there is nothing left to do: the row of the run was read before the run parked or ended, the run is
// left for the next holder of the shard before it was begun, or its journal holds its close entry and the run was ended by it.
var errOldRow = errors.New("engine: the run has parked or ended")

// errNoHandle says why nothing is written into the journal of a run whose job handle does not open.
var errNoHandle = errors.New("engine: the job handle does not open, so the journal is not written")

// begin takes the run up: a new one, one that was parked, or one that recovery hands over. A run whose journal holds a close
// entry is not taken up: it is ended by that entry (actor.endByEntry) before anything is written into its journal, a step is
// taken or a call is made. So it is also when every confirmation of the entry was lost and a person says go on.
func (a *actor) begin() error {
	ctx, before := a.halt.write, a.row.State
	if before == core.RunPlaced {
		if err := a.alone(); err != nil {
			return err
		}
	}
	row, err := a.state.BeginRun(ctx, a.fence, a.ref.Org, a.ref.Run)
	switch {
	case errors.Is(err, runstate.ErrState):
		return errOldRow
	case errors.Is(err, runstate.ErrHandle): // the run gives its place back and nothing of its journal is written
		a.byRow, a.shut = true, errNoHandle
		return parks(core.ParkHandleUnavailable, "")
	case err != nil:
		return err
	}
	a.row = row
	var entries []journal.Entry
	if a.taken != nil {
		entries, a.last, a.taken.Entries = a.taken.Entries, a.taken.Last, nil
	} else {
		entries, a.last, err = a.read()
		lost := false
		if err == nil {
			lost, err = lostEntries(entries, a.last, row)
		}
		if lost || errors.Is(err, journal.ErrChain) {
			return a.lostJournal()
		}
		if err != nil {
			return err
		}
		if before == core.RunRunning && len(entries) > 0 && a.last.Epoch != a.fence.Epoch {
			a.e.recoverAgain(a.shard, a)
			return ErrLost // another copy ran it, and what became of its last calls is for recovery to find out
		}
	}
	// Before know: what fails from here on closes the run, and no second close entry is written behind the first.
	if o, closed, err := closeOf(entries); err != nil {
		return unavailable(err)
	} else if closed {
		if _, err := a.endByEntry(o, entries); err != nil {
			return err
		}
		return errOldRow
	}
	if err := a.know(ctx); err != nil {
		return err
	}
	p, err := history(entries, a.get)
	if err != nil {
		return unavailable(err)
	}
	// Whoever takes the run up from here may park or end it, and asks for them then (FG51).
	a.flagsRead.Store(&runstate.Flags{PrivateRead: p.private, Hosts: p.hosts})
	if a.awaits, err = waitsFor(entries); err != nil {
		return unavailable(err)
	}
	if a.answers() { // a card of the copy before ends this run too: it gets one step without tools and no other card
		if _, a.carded, err = cardsOf(entries); err != nil {
			return err
		}
	}
	if err := a.catchUp(ctx, entries, p); err != nil {
		return err
	}
	// The change rows of earlier attempts stand for calls of this one (FG58).
	var rows []runstate.ChangeRow
	if err := a.state.try(ctx, func(ctx context.Context) (err error) {
		rows, err = a.e.d.State.ChangesOfOrder(ctx, a.ref.Org, a.row.Order)
		return err
	}); err != nil {
		return err
	}
	if a.taken == nil && !p.begun && slices.ContainsFunc(rows, func(c runstate.ChangeRow) bool { return c.Key.Run == a.ref.Run }) {
		return a.lostJournal()
	}
	if p.begun {
		goesOn, err := a.unanswered(p, rows)
		if err != nil {
			return err
		}
		if !goesOn {
			return a.lostJournal()
		}
	}
	a.takenUp = a.taken != nil || p.begun
	if slices.ContainsFunc(rows, actsOutside) {
		a.acted.Store(true)
	}
	a.prepareLoop(rows)
	for _, digest := range p.repeated {
		a.loop.tools.Repeated(a.ref.Run, rows, digest)
	}
	if !p.begun { // nothing was written, or no more than that somebody had the run
		return a.start(ctx)
	}
	return a.goOn(ctx, p, rows)
}

// lostEntries reports whether confirmed entries of a journal that reads as a chain are gone: the row of the run names a
// later entry than the last one, or the journal says so itself, because an end that was written for this was cut off.
func lostEntries(entries []journal.Entry, last journal.Pos, row runstate.RunRow) (bool, error) {
	if last.Before(journal.Pos{Epoch: row.LastEpoch, Number: row.LastNumber}) {
		return true, nil
	}
	return journal.LostPart(entries)
}

// lostJournal gives a run to recovery whose journal has lost entries that were confirmed. The run must not go on, and it must
// not begin again: its new calls would not be compared with the changes that it made already (FG58).
func (a *actor) lostJournal() error {
	if _, missing := a.e.h.Recovery.(noRecovery); missing {
		return unavailable(journal.ErrChain) // it parks, until there is somebody who can end it
	}
	a.e.recoverAgain(a.shard, a)
	return ErrLost
}

// unanswered applies the rule of the package unanswered to the change rows of the run whose answer is not in its journal,
// whatever way the run came back: recovery has asked already for a run that it hands over, and nobody has for a run that was
// parked. It reports false when the run must not go on under its own id. A row that nobody said anything about stays as it
// is, and reconcile looks after it when the run goes on.
func (a *actor) unanswered(p *past, rows []runstate.ChangeRow) (goesOn bool, err error) {
	owners := unanswered.Owners{Tools: a.e.d.Tools, Run: a.rc, Try: a.ask}
	for i := range rows {
		row := &rows[i]
		if row.Key.Run != a.ref.Run || row.Key.Turn <= p.turn {
			continue
		}
		fate, err := owners.Fate(row)
		if err != nil {
			return false, err
		}
		if fate.Said {
			if err := a.settleRow(row.Key, fate.State, fate.Result); err != nil {
				return false, err
			}
			row.State = fate.State
		}
		if !fate.GoesOn {
			return false, nil
		}
	}
	return true, nil
}

// handleTries is how often the job handle of a parked run is read before the run goes on without it.
const handleTries = 3

// parkedHandle reads the job handle of a parked run. Such a run is here by its row from a list, which carries none
// (runstate.Store), and it is not begun. A store may be unable to open the handle, and a person's stop has to be applied all
// the same: after handleTries reads the run goes on without it. The error is that of a lost shard.
func (a *actor) parkedHandle(ctx context.Context) error {
	rt := a.e.d.RT
	for try := range handleTries {
		err := core.PointErr(rt, "engine/state")
		if err == nil {
			err = bounded(rt, ctx, callFor, func(ctx context.Context) error {
				one, err := a.e.d.State.Run(ctx, a.ref.Org, a.ref.Run)
				if err == nil {
					a.row.JobHandle = one.JobHandle
				}
				return err
			})
		}
		if err == nil {
			return nil
		}
		if err := a.pause(try); err != nil {
			return err
		}
	}
	return nil
}

// know reads what does not change while the run is here.
func (a *actor) know(ctx context.Context) error {
	if a.row.State == core.RunParked {
		if err := a.parkedHandle(ctx); err != nil {
			return err
		}
	}
	var line core.RunLine
	err := a.state.try(ctx, func(ctx context.Context) (err error) {
		if a.order, err = a.e.d.State.Order(ctx, a.ref.Org, a.row.Order); err != nil {
			return err
		}
		line, err = runstate.LineOf(a.ref.Run, a.order, func(id core.OrderID) (runstate.OrderRow, error) {
			return a.e.d.State.Order(ctx, a.ref.Org, id)
		})
		if err != nil {
			return err
		}
		seconds, err := a.e.d.State.SpentSeconds(ctx, a.ref.Org, a.row.Order)
		a.spent = time.Duration(seconds) * time.Second
		if err != nil {
			return err
		}
		// What earlier attempts lost through a machine of the platform. The first attempt is the only run of its order.
		lost := a.row.FaultSeconds
		if a.row.Attempt > 1 {
			lost, err = a.e.d.State.FaultSeconds(ctx, a.ref.Org, a.row.Order)
		}
		a.lost.Store(int64(time.Duration(lost) * time.Second))
		a.ranLost.Store(int64(time.Duration(a.row.FaultSeconds) * time.Second))
		a.repeating.Store(a.row.Repeating)
		a.redo.Store(uint32(a.row.RedoThrough))
		a.spareUsed.Store(a.row.SpareUsed)
		return err
	})
	if err != nil {
		return err
	}
	manifest := new(port.Manifest)
	if err := json.Unmarshal(a.row.Manifest, manifest); err != nil {
		return fmt.Errorf("engine: the manifest of the run: %w", err)
	}
	if len(manifest.Models) == 0 {
		return errors.New("engine: the manifest of the run names no model")
	}
	o := &a.order
	a.rc = port.RunContext{
		Org: a.ref.Org, Run: a.ref.Run, Order: a.row.Order, RootOrder: o.RootOrder, Line: line,
		Attempt: uint16(a.row.Attempt), Kind: o.RunKind, OrderKind: o.Kind, Priority: o.Priority, Loop: a.row.Loop,
		StartedBy: o.StartedBy, Depth: uint8(o.Depth),
		Shard: a.row.RunShard, DataShard: a.row.ShardID, Task: o.TaskID, Installation: o.AgentInstallation,
		Handle: a.row.JobHandle, Principal: o.PrincipalRef,
		Manifest: port.ManifestRef{Org: a.ref.Org, Hash: a.row.ManifestHash, Doc: manifest},
	}
	a.conn = manifest.Models[0]
	a.manifestPools(manifest)
	return nil
}

// catchUp reads the signals that came before the run was here (S-072). Those that the journal names were applied, and none
// of them is applied again: not when a later signal brings the whole list back, and not when a sweep listed them while the
// journal was still being read.
func (a *actor) catchUp(ctx context.Context, entries []journal.Entry, p *past) error {
	a.box.mu.Lock()
	for id := range p.applied {
		a.box.seen[id] = true
	}
	a.box.waiting = slices.DeleteFunc(a.box.waiting, func(h heard) bool { return p.applied[h.id] })
	if p.quote != quoteNone {
		// The run heard that it grew. It parks, or parks again, when a copy died in front of the park entry, or behind it
		// and in front of the row. Only the row says that the run waited: one that noted the park entry, or a later one, has
		// its answer. An entry that says the run went on is no proof of that, because the park entry may have landed without
		// this copy ever learning it: then the run parked by its row alone, and nobody was asked.
		a.box.quoted, a.box.grownID = true, [16]byte{}
		noted := journal.Pos{Epoch: a.row.LastEpoch, Number: a.row.LastNumber}
		a.box.grown = p.quote == quoteAsked || noted.Before(p.quoteAt)
	}
	if a.box.stop != nil && p.applied[a.box.stop.ID] {
		a.box.stop = nil
	}
	a.box.mu.Unlock()
	if p.stopped {
		a.halt.set(byStop)
	}
	seq := a.row.SignalSeq
	if seq <= a.row.SignalApplied {
		a.box.mu.Lock()
		a.box.asked, a.box.listed = max(a.box.asked, seq), max(a.box.listed, seq)
		a.box.mu.Unlock()
		return nil
	}
	var all []journal.Signal
	if err := a.patiently("engine/signals", func(ctx context.Context) (err error) {
		all, err = a.e.d.Signals.List(ctx, a.ref)
		return err
	}); err != nil {
		return unavailable(err)
	}
	open, err := journal.Unapplied(all, entries)
	if err != nil {
		return unavailable(err)
	}
	if err := a.sort(open, seq); err == nil { // otherwise the next sweep asks again
		a.box.mu.Lock()
		a.box.asked = max(a.box.asked, seq)
		a.box.mu.Unlock()
	}
	return nil
}

func (a *actor) prepareLoop(rows []runstate.ChangeRow) {
	l := &a.loop
	l.rt, l.h, l.halt, l.watch, l.caught = a.e.d.RT, a, a.halt, a.observe, a.e.caught
	l.rc, l.fence, l.earlier, l.grace, l.margin = a.rc, a.fence, rows, a.e.c.StopGrace, a.e.c.ToolMargin
	var scripts func(context.Context, toolcall.Planned) (port.ToolResult, error)
	if a.e.d.Scripts != nil {
		scripts = a.script
	}
	var state runstate.Store = a.state
	if a.answers() {
		state = noRows{state}
	}
	l.bind(toolcall.Deps{
		State: state, Limits: a.e.c.Tools, Script: scripts,
		Flags: a.flags, Outside: a.outside,
		Entered: func(number uint16) core.Digest { return a.entered[number] },
		SandboxExec: func(ctx context.Context, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
			result, err := a.e.h.Sandbox.Exec(ctx, a, p, key)
			a.loop.noRoom(err)
			return result, err
		},
	}, a.e.d.Tools)
	for _, row := range rows {
		if row.Key.Run == a.ref.Run {
			l.used = max(l.used, row.Key.Turn)
		}
	}
}

// start begins an attempt: the memory core and the order go into the journal, and from there every later holder reads the
// same bytes (FG17, FG25).
func (a *actor) start(ctx context.Context) error {
	a.told = map[prompt.Limit]bool{}
	memory := a.readMemory()
	var parts []dialect.ContentPart
	err := a.patiently("engine/order-message", func(ctx context.Context) (err error) {
		parts, err = a.e.d.Orders.Message(ctx, a.rc)
		return err
	})
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return errors.New("engine: the order has no message")
	}
	if parts, err = a.keepImages(parts); err != nil {
		return err
	}
	order := messageBlock(dialect.BlockOrder, nil, parts)
	start := &journalv1.StartContext{
		OrderMessage: order.Text, OrderContent: partsBody(order.Content), GapSeconds: a.rc.Manifest.Doc.GapSeconds,
	}
	// An attempt begins with what the attempts and sub-jobs of its order have read already (FG51).
	flags := a.order.Flags.Join(runstate.Flags{})
	a.flagsRead.Store(&flags)
	start.PrivateRead, start.Hosts = flags.PrivateRead, flags.Hosts
	start.MemoryCore, start.MemoryLate = memory()
	a.core = start.MemoryCore
	opening, err := a.readOpening(ctx)
	if err != nil {
		return err
	}
	if len(opening) > 0 {
		opening, start.OpeningCut = prompt.CutOpening(opening)
		start.Opening = openingBody(opening)
	}
	if len(start.Opening) > 0 { // it holds what people said and what is remembered: private data
		flags.PrivateRead, start.PrivateRead = true, true
	}
	if err := a.openEpoch(journalv1.OpenReason_OPEN_REASON_START, start); err != nil {
		return err
	}
	a.e.count(func(s *Stats) { s.Started++ })
	if flags.PrivateRead || len(flags.Hosts) > 0 { // the broker has them before the first command
		if err := a.e.h.Sandbox.Flags(ctx, a, flags.PrivateRead, flags.Hosts); err != nil {
			return err
		}
	}
	if err := a.connect(a.conn); err != nil {
		return err
	}
	a.pieces = prompt.NewPieces(a.prefix, a.core)
	// It goes to the pieces here and not with the messages of the first turn, so that no event carries it.
	if b, ok := openingBlock(start); ok {
		if err := a.pieces.Add(b); err != nil {
			return err
		}
	}
	if start.MemoryLate { // the entry says so, therefore the notice needs no place in another one
		a.first = append(a.first, message{id: "memory-late", block: prompt.MemoryLate()})
	}
	a.first = append(a.first, message{id: a.rc.Order.String(), block: order})
	if a.asks() {
		a.host.due = port.MomentStart
	}
	return nil
}

// readOpening asks the host, once for an attempt, for what stands before the order.
func (a *actor) readOpening(ctx context.Context) (parts []port.OpeningPart, err error) {
	if a.e.d.Opening == nil {
		return nil, nil
	}
	err = a.patiently("engine/opening", func(ctx context.Context) (err error) {
		parts, err = a.e.d.Opening.Open(ctx, a.rc)
		return err
	})
	return parts, err
}

// readMemory asks for the memory core, and returns a function that waits for it. A job never waits for long: without the
// core it goes on, and the model is told once (FG25).
func (a *actor) readMemory() func() (core []byte, late bool) {
	rt := a.e.d.RT
	until := rt.Steady() + a.e.c.MemoryWait
	answers := rt.NewQueue(1)
	ctx, cancel := context.WithCancel(a.halt.work)
	rt.Go("engine/memory", func() {
		var data []byte
		if err := guarded(func() (err error) {
			data, err = a.e.d.Memory.Read(ctx, a.rc)
			return err
		}); err != nil {
			answers.Put(err)
			return
		}
		answers.Put(data)
	})
	return func() ([]byte, bool) {
		defer cancel()
		v, _ := answers.Take(max(until-rt.Steady(), 0))
		data, ok := v.([]byte)
		return data, !ok
	}
}

// goOn takes a run up where its journal ends.
func (a *actor) goOn(ctx context.Context, p *past, rows []runstate.ChangeRow) error {
	a.told, a.totals, a.core = toldLimits(p.notices, a.e.c.NoticeAt), p.totals, p.core
	a.returned = returned(p.notices)
	a.changes, a.changed = int(p.totals.GetChanges()), int(p.totals.GetChanges())
	a.usage, a.stop, a.host = p.usage, p.stop, p.host
	if a.host.made == 0 && p.answer == nil && a.asks() {
		a.host.due = port.MomentStart
	}
	if a.taken == nil {
		if err := a.openEpoch(journalv1.OpenReason_OPEN_REASON_RESUME, nil); err != nil {
			return err
		}
	}
	// A run that still owes its question about the size parks for it before anything else can park it: an emergency stop or
	// a change of which nobody knows the outcome would move the row behind the park entry for the quote, and the next holder
	// would take the question for answered. A stop goes first: it ends the run, and reconcile looks after its changes.
	if err := a.overSize(); err != nil && !a.halt.stopped() {
		return err
	}
	a.e.count(func(s *Stats) { s.Resumed++ })
	// The hook may be new here, and the flags stay with the run (FG51). A run without any is named to it too: the hook may have
	// ended its work for the run before, and nothing else tells it that the run is back until a call or the end of a turn.
	if err := a.e.h.Sandbox.Flags(ctx, a, p.private, p.hosts); err != nil {
		return err
	}
	last, err := a.resumeLast(ctx, p)
	if err != nil {
		return err
	}
	if err := a.connect(last); err != nil {
		return err
	}
	if err := a.rebuild(p.blocks); err != nil {
		return err
	}
	a.loop.turn, a.call = p.turn, p.call
	// A hand over is carried out when the run parked for it: the row then names the park entry or a later one. Else the run
	// parks again.
	if m := a.host.pending; m != nil && port.MoveKind(m.GetKind()) == port.MoveHandOver && p.handedAt != (journal.Pos{}) &&
		!(journal.Pos{Epoch: a.row.LastEpoch, Number: a.row.LastNumber}).Before(p.handedAt) {
		a.host.pending = nil
	}
	if err := a.reconcile(ctx, p, rows); err != nil {
		return err
	}
	a.loop.open = p.open()
	if a.halt.stopped() {
		return nil
	}
	if !p.waits() { // calls that have no result run first; with their results the run waits again
		if err := a.tellSubJobs(ctx); err != nil {
			return err
		}
	}
	a.entered, a.begun = p.entered(), p.unanswered()
	a.unused = p.unused // the copy before may have used some of the yeses that come now
	defer func() { a.unused = nil }()
	return a.e.h.Lifecycle.Resume(ctx, a)
}

// resumeLast returns the pair that the run is taken up with. When that is the pair of the last answer, it uses the pool of
// that answer; a pair that stands in for one that was not found stays as the manifest says. The error is one about
// definitions (lastPair).
func (a *actor) resumeLast(ctx context.Context, p *past) (port.ConnectionRef, error) {
	last, found, err := a.lastPair(ctx, p)
	if found {
		a.resumePool(last, p.pool)
	}
	return last, err
}

// lastPair finds the pair of the manifest that gave the last answer, and reports whether it did. Without it, it returns
// the pair that the run has. A pair whose record cannot be had because the definitions are away or unreadable is an
// error: it may be the one, and the run does not go on with another.
func (a *actor) lastPair(ctx context.Context, p *past) (port.ConnectionRef, bool, error) {
	for _, c := range a.rc.Manifest.Doc.Models {
		if c.Connection != p.model.Connection {
			continue
		}
		m, err := a.recordOf(ctx, c)
		if undefined(err) {
			return a.conn, false, err
		}
		if err == nil && m.Model == p.model.Model {
			return c, true, nil
		}
	}
	return a.conn, false, nil
}

// reconcile looks after the changes that were begun and have no result (FG59). A row under the key of another epoch, or one
// of which nobody knew what came of it, is settled: what was made gets its result, and the rest may run again under a new
// key. A row of this epoch is good for asking again.
//
// What a change that was made returned is taken from its row when the row has it, and nobody is asked. A change that a
// person said was not made gets a result that says so (FG33). When nobody can say what became of one change, or what one
// that was made returned, the results that are known are written first, and the run parks. A row of the second kind is
// marked first (runstate.ChangeRow.ResultLost), so that a person can answer: then its call gets a result that says that it
// is lost, and neither the owner of the tool nor the call is asked again.
//
// A command of the sandbox is not settled here, whatever its row says. No owner knows its key, and the sandbox finds the command
// under it: so the call goes on under the same key, and its row gets the outcome (toolcall, firstEpoch). Only a command whose
// row has its result is not sent again: the holder before stored it when the sandbox was lost (engine/sandbox, keepResults).
func (a *actor) reconcile(ctx context.Context, p *past, rows []runstate.ChangeRow) error {
	var results []callResult
	var unknown string // the tool of a change of which nobody knows whether it was made
	add := func(row *runstate.ChangeRow, c *journalv1.ToolCall, result port.ToolResult) {
		number := row.Key.Call
		origin := p.answer.origin()
		r := callResult{
			ToolCall: port.ToolCall{Number: number, ProviderID: c.GetProviderId(), Tool: c.GetTool(), Origin: origin},
			result:   result, sent: true,
		}
		r.plan.Call, r.plan.Key = r.ToolCall, row.Key
		r.plan.Plan = port.ToolPlan{Tool: row.Tool, Target: row.Target, Effect: row.Effect, Scope: row.Scope, Origin: origin}
		results = append(results, r)
		p.answered(number, c)
	}
	for i := range rows {
		row := &rows[i]
		key := row.Key
		// A person who refused the row said that the change was not made. A row that the engine refused is of a call that did
		// not run, and the call runs again under a new key.
		notMade := row.State == core.ChangeRefused && row.ByPerson
		if key.Run != a.ref.Run || row.State == core.ChangeRefused && !notMade {
			continue
		}
		if key.Turn > p.turn {
			// Its answer is not in the journal, and the run goes on although nobody said what became of the call (begin):
			// making the change again does no harm, or the call works in the sandbox.
			if !notMade {
				if err := a.settleRow(key, core.ChangeUnknown, ""); err != nil {
					return err
				}
			}
			continue
		}
		if key.Turn == p.turn && int(key.Call) >= script.FirstNumber {
			doubt, err := a.settleQuestion(ctx, p, row, notMade && latest(rows, key))
			if err != nil {
				return err
			}
			if doubt {
				unknown = cmp.Or(unknown, row.Tool)
			}
			continue
		}
		c := p.calls[key.Call]
		if key.Turn != p.turn || c == nil || p.answer.have[key.Call] {
			continue
		}
		if notMade {
			if latest(rows, key) { // a call that went on under a later key is that one's
				add(row, c, *errorResult(texts.Get("engine/change_not_made.txt")))
			}
			continue
		}
		if row.State == core.ChangeDone && row.ResultLost && row.ByPerson { // a person said: go on without the result
			add(row, c, lostResult(row.Tool))
			continue
		}
		// A run parks between two calls, so in front of its park entry a call that is only planned was never sent. The entry
		// says this only for the calls of its own epoch: a copy can also park a run that another one was in the middle of. And it
		// says nothing when the run parked by its row alone before in that epoch (past.parkShows).
		sent := row.State != core.ChangePlanned || !p.parkShows(key.Epoch)
		if row.State == core.ChangeDone {
			if made, ok := toolcall.ReadStoredResult(row.ResultRef); ok {
				add(row, c, made)
				continue
			}
		}
		if row.Sandbox {
			a.commands = append(a.commands, row)
			if sent {
				a.doubtful = append(a.doubtful, key)
			}
			continue
		}
		if key.Epoch == a.fence.Epoch && row.State != core.ChangeUnknown {
			// No row of an ended run stays planned: it is closed if the call never runs under this key, as unknown when it
			// may have been sent.
			a.commands = append(a.commands, row)
			if sent {
				a.doubtful = append(a.doubtful, key)
			}
			continue
		}
		state, made, err := a.settleCall(row.Tool, row.Scope, key, false, sent)
		switch {
		case err != nil:
			return err
		case made != nil:
			add(row, c, *made)
		case state == core.ChangeUnknown && row.Effect == core.EffectRepeatable: // making it again is no harm
			a.doubtful = append(a.doubtful, key)
		case state != core.ChangeRefused || row.State == core.ChangeDone:
			if row.State == core.ChangeDone {
				if err := a.loseRow(key); err != nil {
					return err
				}
			}
			unknown = cmp.Or(unknown, row.Tool)
		}
	}
	if len(results) > 0 {
		slices.SortFunc(results, func(a, b callResult) int { return cmp.Compare(a.Number, b.Number) })
		// The wait for sub-jobs comes after the calls that have no result yet (goOn).
		if err := a.results(ctx, p.answer, results); err != nil && !waitsForSubJobs(err) {
			return err
		}
	}
	if unknown != "" {
		return parks(core.ParkChangeUnknown, "nobody can say whether the change by "+unknown+" was made")
	}
	return nil
}

// settleQuestion looks after the change row of a question of a script. A question is in no answer, so a row that nobody
// settled is settled here, before the script is replayed. A change that was made and whose result the holder before did not
// write gets it now, as scriptHost writes it: it counts, the run waits for what it placed, and the replay is answered with it.
// So does a change that a person said was not made (notMade). unknown means that the run has to park and ask a person:
// nobody can say whether the change was made, or the row says that it was made and nobody knows any more what it returned.
//
// A row that is only planned was never sent when the question stands in no entry, because the entry is written before the call
// goes out, or when the run parked after it in the epoch of the row (see reconcile). The replay asks it again.
//
// In the epoch of the row the replay asks every planned question without a result under the same key, also one that may have
// been sent: a run that parked by its row alone has no park entry. The owner gives the first result then. So the row stays
// planned; it is closed if the script does not ask it any more (closeQuestions, closeCommands), as unknown when it may have
// been sent. In a later epoch the row of a call that was never sent is refused, and the replay has a new key.
func (a *actor) settleQuestion(
	ctx context.Context, p *past, row *runstate.ChangeRow, notMade bool,
) (unknown bool, err error) {
	q := p.asked[[2]uint32{uint32(row.Key.Turn), uint32(row.Key.Call)}]
	done := row.State == core.ChangeDone
	open := row.State == core.ChangePlanned || row.State == core.ChangeUnknown
	missing := q != nil && !q.answered
	planned := questionOf(row)
	unsent := row.State == core.ChangePlanned && (q == nil || missing && p.parkShows(row.Key.Epoch))
	switch {
	case row.State == core.ChangePlanned && row.Key.Epoch == a.fence.Epoch && (q == nil || missing):
		a.commands = append(a.commands, row)
		if q != nil {
			if a.parents == nil {
				a.parents = map[core.ToolKey]uint16{}
			}
			a.parents[row.Key] = q.parent
		}
		if !unsent {
			a.doubtful = append(a.doubtful, row.Key)
		}
		return false, nil
	case notMade && missing:
		p.useOf(q)
		return false, a.recordScript(ctx, row.Key.Turn, q.parent,
			[]toolcall.Result{{Planned: planned, Result: *errorResult(texts.Get("engine/change_not_made.txt"))}}, nil, false, 0)
	case unsent:
		_, _, err = a.settleCall(row.Tool, row.Scope, row.Key, row.Sandbox, false)
		return false, err
	case !open && !(done && missing):
		return false, nil
	}
	// A person said: go on without the result. The model learns it with the result of script__run (actor.script).
	decided := done && row.ResultLost && row.ByPerson
	if decided && missing {
		a.lostTold = append(a.lostTold, lostQuestion{turn: row.Key.Turn, parent: q.parent, tool: row.Tool})
	}
	var made *port.ToolResult
	if done {
		if stored, ok := toolcall.ReadStoredResult(row.ResultRef); ok {
			made = &stored
		}
	}
	if made == nil && !decided {
		var state core.ChangeState
		if state, made, err = a.settleCall(row.Tool, row.Scope, row.Key, row.Sandbox, true); err != nil {
			return false, err
		}
		unknown = !done && made == nil && state == core.ChangeUnknown && row.Effect != core.EffectRepeatable
	}
	// The row says that it was made, and nobody knows any more what it returned. It is not answered with an empty success:
	// the run would not wait for a sub-job that it placed. A person is asked, as for a call of the model in this state, and
	// the journal keeps once that the change was made, so that it counts, also when the parked run is stopped.
	lost := made == nil && done
	if lost && !q.lost {
		made = &port.ToolResult{Status: port.ToolUnknown, Label: port.LabelOutsideContent}
	}
	ask := lost && !decided
	if ask {
		if err := a.loseRow(row.Key); err != nil {
			return false, err
		}
	}
	if made == nil || !missing {
		return unknown || ask, nil
	}
	p.useOf(q) // the yes that comes with the run now may be the one of this question
	return ask, a.recordScript(ctx, row.Key.Turn, q.parent, []toolcall.Result{{Planned: planned, Result: *made}},
		map[uint16]bool{row.Key.Call: true}, q.lost, 0)
}

// lostQuestion is a question of a script whose change was made, whose result is lost, and about which a person said that the
// run goes on (FG33).
type lostQuestion struct {
	turn   core.Turn
	parent uint16
	tool   string
}

// lostResult is what the model is told about such a change: it was made, its result is not known, and a job that it placed
// is not known to run (FG33, FG58).
func lostResult(tool string) port.ToolResult {
	return port.ToolResult{Status: port.ToolUnknown, Label: port.LabelInside, Body: []byte(lostText(tool))}
}

func lostText(tool string) string {
	return strings.ReplaceAll(texts.Get("engine/change_result_lost.txt"), "{{name}}", tool)
}

// latest reports whether no row of the run stands for the same call under a later key than key.
func latest(rows []runstate.ChangeRow, key core.ToolKey) bool {
	return !slices.ContainsFunc(rows, func(c runstate.ChangeRow) bool {
		k := c.Key
		return k.Run == key.Run && k.Turn == key.Turn && k.Call == key.Call && k.Epoch > key.Epoch
	})
}

// waitsFor returns the orders that results of a journal named and that no notice has told about since (FG49). The entries have
// plain bodies.
func waitsFor(entries []journal.Entry) (orders []core.OrderID, err error) {
	for _, e := range entries {
		switch e.Kind {
		case journal.KindOpen, journal.KindAnswer, journal.KindResults, journal.KindScriptCalls, journal.KindMove:
		default:
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return nil, fmt.Errorf("engine: entry %s: %w", e.Pos, err)
		}
		if m, ok := body.(interface{ GetNotices() []*journalv1.Notice }); ok {
			if slices.ContainsFunc(m.GetNotices(), func(n *journalv1.Notice) bool {
				return n.GetKind() == journalv1.NoticeKind_NOTICE_KIND_SUB_JOB_ENDED
			}) {
				orders = nil
			}
		}
		if m, ok := body.(interface {
			GetResults() []*journalv1.CallResult
		}); ok {
			for _, r := range m.GetResults() {
				if id := r.GetWaitFor(); len(id) == len(core.OrderID{}) {
					orders = append(orders, core.OrderID(id))
				}
			}
		}
	}
	return orders, nil
}

// subJobs returns those of the awaited orders that are sub-jobs of the order of this run, and forgets the others: a call can
// make the run wait for no other order (FG49).
func (a *actor) subJobs(ctx context.Context) (out []runstate.OrderRow, err error) {
	for _, id := range a.awaits {
		var o runstate.OrderRow
		err := a.state.try(ctx, func(ctx context.Context) (err error) {
			o, err = a.e.d.State.Order(ctx, a.ref.Org, id)
			return err
		})
		switch {
		case errors.Is(err, runstate.ErrNotFound):
		case err != nil:
			return nil, err
		case o.ParentOrder == a.row.Order:
			out = append(out, o)
		}
	}
	a.awaits = a.awaits[:0]
	for _, o := range out {
		a.awaits = append(a.awaits, o.ID)
	}
	return out, nil
}

// parkForSubJobs parks the run when results of the turn name sub-jobs of its order. The store makes a run due at once whose
// sub-jobs have all ended, so a sub-job that ends before the park is not missed.
func (a *actor) parkForSubJobs(ctx context.Context) error {
	subs, err := a.subJobs(ctx)
	if err != nil || len(subs) == 0 {
		return err
	}
	return parks(core.ParkSubJob, "the run waits for the jobs that it placed")
}

// tellSubJobs is for a run that goes on: while one of its sub-jobs has not ended it waits again, and when all have ended the
// model is told once. Their results are not copied here: the model reads them with its tool.
func (a *actor) tellSubJobs(ctx context.Context) error {
	subs, err := a.subJobs(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(subs, func(o runstate.OrderRow) bool { return runstate.KeepsWaiting(a.row.Order, o) }) {
		return parks(core.ParkSubJob, "the run waits for the jobs that it placed")
	}
	a.awaits = nil
	if len(subs) > 0 {
		b := dialect.Block{Kind: dialect.BlockNotice, Text: []byte(texts.Get("engine/sub_job_ended.txt"))}
		a.injected = append(a.injected, a.notice(b, journalv1.NoticeKind_NOTICE_KIND_SUB_JOB_ENDED))
	}
	return nil
}

// waitsForSubJobs reports whether an error is the park of a run that waits for its sub-jobs.
func waitsForSubJobs(err error) bool {
	end, ok := errors.AsType[*ending](err)
	return ok && end.park == core.ParkSubJob
}

// closeQuestions closes the rows that were left planned for the replay of a script (settleQuestion) and that it did not run:
// the loop is over, so nobody asks them any more. A row that the replay ran has its end state already, which stays.
func (a *actor) closeQuestions() error {
	var rest []*runstate.ChangeRow
	for _, row := range a.commands {
		if int(row.Key.Call) < script.FirstNumber {
			rest = append(rest, row)
		} else if err := a.closeCommand(row.Key); err != nil {
			return err
		}
	}
	a.commands = rest
	return nil
}

// closeCommands writes what is known of the calls that were left for their first keys and have no result, because the attempt ends
// now: commands of the sandbox, and changes outside it that were planned. Nobody is asked: a call that was never sent did not
// run, and of one that may have been sent (doubtful) nobody knows it.
func (a *actor) closeCommands() error {
	for _, row := range a.commands {
		if err := a.closeCommand(row.Key); err != nil {
			return err
		}
	}
	a.commands = nil
	return nil
}

func (a *actor) closeCommand(key core.ToolKey) error {
	state := core.ChangeRefused
	if slices.Contains(a.doubtful, key) {
		state = core.ChangeUnknown
	}
	return a.settleRow(key, state, "")
}

// answered looks after the rows of a call that was left for its first key and has a result now (see closeCommands). The row under
// which the call went on says already what became of it. When the call went on under another key, because the tool gateway gave no
// plan or another one than the first time, nobody comes back to its first row, so that is written here as closeCommands does it.
//
// A question of its script that had no result when the run came here, and that the script did not ask again, uses up its yes:
// it may have begun, and the next holder counts it so too (past.scriptOver).
func (a *actor) answered(ctx context.Context, r *callResult) error {
	for _, digest := range a.begun[r.Number] {
		a.loop.tools.UseUp(digest)
	}
	delete(a.begun, r.Number)
	var rest, over []*runstate.ChangeRow
	for _, row := range a.commands {
		switch {
		case a.scriptOver(row.Key, r):
			over = append(over, row)
		case row.Key.Call != r.Number:
			rest = append(rest, row)
		case row.Key != r.plan.Key || row.Digest != r.plan.Plan.Digest:
			if err := a.closeCommand(row.Key); err != nil {
				return err
			}
		}
	}
	a.commands = rest
	for _, row := range over { // recording a result comes back here, so the list stands first
		if err := a.closeQuestion(ctx, row, r); err != nil {
			return err
		}
	}
	return nil
}

// closeQuestion closes the row of a question that the script of the call r did not ask again. When the question may have been
// sent and the run goes on, its owner is asked first: a change that was made counts and is recorded as settleQuestion does,
// and when nobody can say whether it was made, a person is asked (FG33).
func (a *actor) closeQuestion(ctx context.Context, row *runstate.ChangeRow, r *callResult) error {
	if r.aborted || !slices.Contains(a.doubtful, row.Key) {
		return a.closeCommand(row.Key)
	}
	state, made, err := a.settleCall(row.Tool, row.Scope, row.Key, row.Sandbox, true)
	switch {
	case err != nil:
		return err
	case made != nil:
		return a.recordScript(ctx, row.Key.Turn, r.Number, []toolcall.Result{{Planned: questionOf(row), Result: *made}},
			map[uint16]bool{row.Key.Call: true}, false, 0)
	case state == core.ChangeUnknown && row.Effect != core.EffectRepeatable:
		a.doubtOf = cmp.Or(a.doubtOf, row.Tool)
	}
	return nil
}

// questionOf returns a question of a script as it was planned, from its row. A row does not keep who asked, and it can be a
// script or the code of a command, so the origin stays port.OriginNotKnown. Only a result is written from what it returns; the
// entry of the question, which has the origin, stands already.
func questionOf(row *runstate.ChangeRow) toolcall.Planned {
	return toolcall.Planned{
		Call: port.ToolCall{Number: row.Key.Call, Tool: row.Tool},
		Plan: port.ToolPlan{Tool: row.Tool, Target: row.Target, Effect: row.Effect, Scope: row.Scope},
		Key:  row.Key,
	}
}

// scriptOver reports whether key is that of a question of a script whose call r has a result now. Nobody runs that script
// again, so its row is closed here, while the engine still knows whether the question may have been sent: a later holder
// looks only at the questions of the turn that it takes up (FG33). A question that stands in no entry is of the script that
// is running, since no other runs beside it.
func (a *actor) scriptOver(key core.ToolKey, r *callResult) bool {
	if int(key.Call) < script.FirstNumber || key.Turn != a.loop.turn {
		return false
	}
	if parent, journaled := a.parents[key]; journaled {
		return parent == r.Number
	}
	return r.plan.Plan.Script
}

// visit looks at a parked run for which signals came (FG54). A stop ends it without a place. Other messages stay where they
// are: the run applies them when somebody gives it a place again.
func (a *actor) visit() (Verdict, error) {
	if a.row.ParkReason == core.ParkNoProgress || a.row.ParkReason == core.ParkHandleUnavailable {
		return a.visitUnread()
	}
	// The reading may be what killed the copies before, so it is counted before it is made (FG30), and the count is taken
	// back once it is over and the copy lives. A run that stands at runstate.MaxTries is looked at as one that parked with
	// core.ParkNoProgress: by its row and the signals of the kind stop alone. Its park reason stays.
	var spent bool
	switch err := a.state.try(a.halt.write, func(ctx context.Context) (err error) {
		_, spent, err = a.e.d.State.CountTry(ctx, a.fence, a.ref.Org, a.ref.Run)
		return err
	}); {
	case errors.Is(err, runstate.ErrState) || errors.Is(err, runstate.ErrNotFound): // it waits no more
		return Continue, nil
	case err != nil:
		return Ended, err
	case spent:
		a.byRow = true
		return a.visitUnread()
	}
	defer func() { // it fails only with the shard
		_ = a.state.try(a.halt.write, func(ctx context.Context) error {
			return a.e.d.State.ReturnTry(ctx, a.fence, a.ref.Org, a.ref.Run)
		})
	}()
	entries, last, err := a.read()
	if err == nil {
		var lost bool
		if lost, err = lostEntries(entries, last, a.row); lost {
			err = unavailable(journal.ErrChain) // confirmed entries are gone: nothing may be written in their place
		}
	}
	if err != nil {
		return Ended, a.unread(err)
	}
	a.last = last
	// Before know and history: a run that is over ends by its entry, whatever an engine wrote behind it, and no failure
	// may write a second close entry behind the first.
	switch o, closed, err := closeOf(entries); {
	case err != nil:
		return Ended, a.unread(unavailable(err))
	case closed:
		return a.closed(o, entries)
	}
	if err := a.know(a.halt.write); err != nil {
		return Ended, err
	}
	p, err := history(entries, a.get)
	if err != nil {
		return Ended, a.unread(unavailable(err))
	}
	a.flagsRead.Store(&runstate.Flags{PrivateRead: p.private, Hosts: p.hosts})
	a.totals = p.totals
	if err := a.catchUp(a.halt.write, entries, p); err != nil {
		return Ended, err
	}
	if a.halt.stopped() {
		return Ended, ErrStopped
	}
	a.box.mu.Lock()
	listed := a.box.listed
	a.box.mu.Unlock()
	a.e.visited(a.shard, a.ref, listed)
	return Continue, nil
}

// errNotRead says why nothing is written into the journal of a run that is looked at by its row alone.
var errNotRead = errors.New("engine: the journal of this run is not read")

// visitUnread looks at a run that parked with core.ParkNoProgress or core.ParkHandleUnavailable, or whose journal was read
// too often. Its journal is not read: reading it may be what killed the copies before, and it may be closed by the same
// cause as the handle. Only the stop of a person is looked for; every other signal waits until the run has a place again.
func (a *actor) visitUnread() (Verdict, error) {
	a.shut = errNotRead
	var all []journal.Signal
	if err := a.patiently("engine/signals", func(ctx context.Context) (err error) {
		all, err = a.e.d.Signals.List(ctx, a.ref)
		return err
	}); err != nil {
		return Continue, nil // the next sweep looks again
	}
	_ = a.sort(slices.DeleteFunc(all, func(s journal.Signal) bool { return s.Kind != journal.SignalStop }), 0)
	if a.halt.stopped() {
		return Ended, ErrStopped
	}
	a.e.visited(a.shard, a.ref, a.row.SignalSeq)
	return Continue, nil
}

// unread looks whether a parked run was stopped whose journal lost entries or cannot be read: a person's stop never waits for a
// journal. The objects with its large results are a part of it. Nothing is written into this journal: the next entry has no
// place in it, or nobody knows what stands in front of it. Without a stop the run stays parked, and the error says why.
func (a *actor) unread(why error) error {
	a.shut = why
	var all []journal.Signal
	if err := a.patiently("engine/signals", func(ctx context.Context) (err error) {
		all, err = a.e.d.Signals.List(ctx, a.ref)
		return err
	}); err == nil {
		_ = a.sort(slices.DeleteFunc(all, func(s journal.Signal) bool { return s.Kind != journal.SignalStop }), 0)
	}
	if a.halt.stopped() {
		return ErrStopped
	}
	return why
}

// closeOf reports whether the journal holds the close entry of the run, and the outcome that it says. It is the end of the
// run (RC70): what may stand behind it changes nothing.
func closeOf(entries []journal.Entry) (o core.Outcome, closed bool, err error) {
	i := slices.IndexFunc(entries, func(e journal.Entry) bool { return e.Kind == journal.KindClose })
	if i < 0 {
		return 0, false, nil
	}
	body, err := journal.DecodeBody(journal.KindClose, entries[i].Body)
	if err != nil {
		return 0, false, fmt.Errorf("engine: entry %s: %w", entries[i].Pos, err)
	}
	m, ok := body.(*journalv1.Close)
	if !ok {
		return 0, false, fmt.Errorf("engine: entry %s: %T is no close entry", entries[i].Pos, body)
	}
	return core.Outcome(m.GetOutcome()), true, nil
}

// closed looks at a parked run whose journal holds its close entry. Either the row was read before the run ended, or the
// copy that closed the run died before it ended it, or it never heard that the entry landed and parked the run by its row
// alone. The run is over whatever brought the look, a stop or another signal: it is ended by the entry, so a run that had
// finished ends as finished, and the signals that were counted by then are seen. A stop by the row alone reads no journal
// and does not come here (actor.visitUnread).
func (a *actor) closed(o core.Outcome, entries []journal.Entry) (Verdict, error) {
	ended, err := a.endByEntry(o, entries)
	if err != nil {
		return Lost, err
	}
	if ended { // a sweep that read the row before the end does not take the run up again
		a.e.visited(a.shard, a.ref, a.row.SignalSeq)
	}
	return Continue, nil
}

// endByEntry ends a run by the close entry of its journal: the life cycle makes the end again, as recovery does
// (Lifecycle.Settle), without a second entry, so the row, the totals and the reason come from the entry. A run that has ended
// stays as it is. ended reports that the end is made. An error means that the run is lost. After any other failure the run is
// as it was, and it is looked at again.
func (a *actor) endByEntry(o core.Outcome, entries []journal.Entry) (ended bool, _ error) {
	settled, err := a.e.h.Lifecycle.Settle(a.halt.write, a.fence, a.row, entries)
	if err == nil && !settled { // what stands in for a missing life cycle settles nothing
		if p, bad := history(entries, a.get); bad == nil {
			a.flagsRead.Store(&runstate.Flags{PrivateRead: p.private, Hosts: p.hosts})
		}
		_, err = a.state.EndRun(a.halt.write, a.fence, runstate.EndInput{
			Org: a.ref.Org, Run: a.ref.Run, Order: a.row.Order, Outcome: o, OrderState: core.OrderNotFinished,
			LastEpoch: a.last.Epoch, LastNumber: a.last.Number, Flags: a.Flags(),
		})
	}
	if errors.Is(err, ErrLost) {
		return false, err
	}
	a.e.caught(err) // the run is closed, so nothing else is written; a sweep looks at it again when it did not end
	return err == nil, nil
}

// opening implements host.
func (a *actor) opening(context.Context) ([]message, error) {
	out := a.first
	a.first = nil
	return out, nil
}

// add implements host. The block is encoded once and then belongs to the pieces.
func (a *actor) add(_ context.Context, messages []message) ([]message, error) {
	for _, m := range messages {
		if m.kept {
			continue
		}
		if err := a.pieces.Add(m.block); err != nil {
			return nil, err
		}
		if m.notice != 0 {
			a.unsaved = append(a.unsaved, m)
		}
	}
	return messages, nil
}

// record implements host: journal write 1. The change rows are written at the same moment by toolcall.
func (a *actor) record(_ context.Context, an *answer, planned []toolcall.Planned) error {
	if an.recorded {
		return nil
	}
	body := answerBody(a.loop.turn, an, a.call, a.conn, planned, noticesBody(a.unsaved))
	if body.Pool = a.sentPool; an.host != 0 { // no model was asked
		body.CallId, body.ConnectionId, body.Pool, body.HostMove = nil, nil, "", an.host
	} else {
		a.spans.model = a.e.d.RT.Steady() - a.asked
	}
	if _, err := a.append(journal.KindAnswer, body); err != nil {
		return err
	}
	an.recorded, a.unsaved = true, nil
	a.entered, a.begun = map[uint16]core.Digest{}, nil
	for _, c := range planned {
		a.entered[c.Call.Number] = c.Plan.Digest
	}
	if err := a.further(); err != nil {
		return err
	}
	if len(an.parts) > 0 {
		if err := a.pieces.Add(*an.block()); err != nil {
			return err
		}
	}
	count(a.totals, an)
	if an.host != 0 {
		a.host.pending, a.host.last = nil, true
		a.host.turns++
		return nil
	}
	a.host.pending, a.host.last, a.host.heard = nil, false, false
	a.usage, a.stop = an.usage, an.stop
	a.turnRecord(an)
	a.host.ended, a.host.formed, a.host.forming = len(an.callIDs()) == 0, a.host.forming, false
	a.host.text = nil
	if a.host.ended {
		a.host.answered, a.host.text = true, textOf(an)
	}
	return nil
}

// results implements host: journal write 2.
func (a *actor) results(ctx context.Context, an *answer, results []callResult) error {
	if a.spans.first >= 0 {
		a.spans.tools += a.e.d.RT.Steady() - a.spans.first
		a.spans.first = -1
	}
	if len(results) == 0 {
		return a.parkForSubJobs(ctx)
	}
	a.shorten(results)
	entry := &journalv1.Results{Turn: uint32(a.loop.turn)}
	block := dialect.Block{Kind: dialect.BlockResults}
	flagged := false
	for i := range results {
		r := &results[i]
		if r.aborted && !r.settled && r.plan.Key != (core.ToolKey{}) && r.plan.Plan.Effect.Changes() {
			// The model reads that the call was aborted. The row says what became of it: it may have been made (GR685).
			sent := r.sent || slices.Contains(a.doubtful, r.plan.Key) // not here, but before the run came here
			if _, _, err := a.settleCall(r.Tool, r.plan.Plan.Scope, r.plan.Key, r.plan.Plan.Sandbox, sent); err != nil {
				return err
			}
		}
		if err := a.answered(ctx, r); err != nil {
			return err
		}
		var err error
		if r.result.Content, err = a.keepImages(r.result.Content); err != nil {
			return err
		}
		if order := r.result.WaitFor; !order.IsZero() {
			a.awaits = append(a.awaits, order)
		}
		entry.Results = append(entry.Results, resultBody(r))
		block.Results = append(block.Results, resultBlock(r.ToolCall, r.result))
		flagged = a.flag(r.result) || flagged
	}
	if flagged {
		f := a.flags()
		entry.PrivateRead, entry.Hosts = f.PrivateRead, f.Hosts
	}
	notices := a.takeInjected()
	entry.Notices = noticesBody(notices)
	if err := a.keepResults(entry); err != nil {
		return err
	}
	if err := a.further(); err != nil {
		return err
	}
	if a.pieces != nil { // a run that was stopped while it waited may have given them up
		if err := a.pieces.Add(block); err != nil {
			return err
		}
		for i := range notices {
			if err := a.pieces.Add(notices[i].block); err != nil {
				return err
			}
			notices[i].kept = true
		}
		a.kept = append(a.kept, notices...)
	}
	for i := range results {
		r := &results[i]
		a.callRecord(r)
		if questionChanged(r.plan.Plan.Effect, r.result.Status, r.reused) {
			a.totals.Changes++
		}
		if r.sent && !r.aborted {
			did := "Done"
			if r.result.Status == port.ToolError {
				did = "Failed"
			}
			a.update(r.plan, port.UpdateResult, did)
		}
	}
	if flagged {
		f := a.flags()
		if err := a.e.h.Sandbox.Flags(ctx, a, f.PrivateRead, f.Hosts); err != nil {
			return err
		}
	}
	// The entry with the result of script__run is written first: the run that goes on finds the row of the question, asks its
	// owner again and does not run the script a second time.
	if tool := a.doubtOf; tool != "" && !a.halt.stopped() {
		a.doubtOf = ""
		return parks(core.ParkChangeUnknown, "nobody can say whether the change by "+tool+" was made")
	}
	return a.parkForSubJobs(ctx)
}

// flag notes what a result says about the run, and reports whether that is new (FG51, W10).
func (a *actor) flag(r port.ToolResult) (changed bool) {
	f := a.flags()
	if r.Private && !f.PrivateRead {
		f.PrivateRead, changed = true, true
	}
	for _, host := range r.Hosts {
		if !slices.Contains(f.Hosts, host) {
			f.Hosts, changed = append(slices.Clip(f.Hosts), host), true
		}
	}
	if changed {
		a.flagsRead.Store(&f)
	}
	return changed
}

// before implements host: the lease first, then an emergency stop and a right that was taken away, then the hook (GR615). So
// nobody is asked for a yes to a call that may not run.
func (a *actor) before(ctx context.Context, p toolcall.Planned) (*Refusal, error) {
	if err := a.proved(); err != nil {
		return nil, err
	}
	if err := a.granted(); err != nil {
		return nil, err
	}
	if a.answers() {
		if refused := a.answerRule(p); refused != nil {
			return refused, nil
		}
	}
	if _, missing := a.e.h.Sandbox.(noSandbox); missing && p.Plan.Sandbox {
		return nil, parks(core.ParkAnswer, "the sandbox is not built, and "+p.Plan.Tool+" works in it")
	}
	return a.e.h.Calls.Before(ctx, a, p)
}

// starting implements host.
func (a *actor) starting(p toolcall.Planned) {
	a.box.mu.Lock()
	if a.spans.first < 0 {
		a.spans.first, a.spans.worked = a.e.d.RT.Steady(), true
	}
	a.box.mu.Unlock()
	if p.Plan.Effect.Changes() { // it runs alone, so this is the task of the run
		a.update(p, port.UpdateStart, "Started")
	}
}

// after implements host.
func (a *actor) after(ctx context.Context, p toolcall.Planned, r port.ToolResult, _ time.Duration) (port.ToolResult, error) {
	r, err := a.e.h.Calls.After(ctx, a, p, r)
	if err == nil && a.answers() {
		r = answerResult(r)
	}
	return r, err
}

// turned implements host.
func (a *actor) turned(ctx context.Context, an *answer) (going, error) {
	a.endTimes()
	if an.failed() || a.halt.stopped() { // after a stop no compaction starts (DV-02), and the sandbox is given back next
		return goAsUsual, nil
	}
	if an.cut() && an.halves > 0 {
		text := texts.Get("engine/output_limit_notice.txt")
		a.injected = append(a.injected, a.notice(dialect.Block{Kind: dialect.BlockNotice, Text: []byte(text)}, journalv1.NoticeKind_NOTICE_KIND_OTHER))
	}
	if cutShort(an.stop, an.usage.Output, a.model.MaxOutput) {
		// Nothing failed, so what the hook says about another try does not count. It may compact.
		if _, _, err := a.modelError(port.ErrTooLong{Started: true}, 1); err != nil {
			return goAsUsual, err
		}
	}
	if an.host != 0 && len(an.callIDs()) > 0 && a.asks() {
		a.host.due = port.MomentCallsDone
	}
	if a.answers() && a.carded != 0 { // behind a card, of this step or of a copy before, the run ends
		return goDone, a.e.h.Sandbox.EndOfTurn(ctx, a)
	}
	return goAsUsual, a.e.h.Sandbox.EndOfTurn(ctx, a)
}

// done implements host. What Finish wants to tell the model waits in the injected notices, which check adds. Messages
// that it returns came while the host was asked about the answer; the next turn begins with them.
func (a *actor) done(ctx context.Context, _ bool) ([]message, Verdict, error) {
	if a.leaving() {
		return nil, Lost, ErrLost // the next holder asks for the proof
	}
	if err := a.closeQuestions(); err != nil {
		return nil, Ended, err
	}
	if a.formDue() {
		text := texts.Get("engine/final_form.txt")
		a.injected = append(a.injected, a.notice(dialect.Block{Kind: dialect.BlockNotice, Text: []byte(text)}, journalv1.NoticeKind_NOTICE_KIND_OTHER))
		a.host.forming = true
		return nil, Continue, nil
	}
	// An answer of the model goes to the host first. Behind calls of the host, and behind its check, the proof is next.
	if !a.host.last && a.asks() {
		m, err := a.nextMove(port.MomentAnswer)
		if err != nil {
			return nil, Ended, err
		}
		if err := a.shows(m); err != nil {
			return nil, Ended, err
		}
		switch port.MoveKind(m.GetKind()) {
		case port.MoveCheck, port.MoveNothingToDo: // carried out here
			a.host.pending = nil
		default: // the next turn carries it out
			return nil, Continue, nil
		}
		// A person may have written while the host was asked. The model reads that before the run ends.
		messages, err := a.steer(ctx)
		if err != nil {
			return nil, Ended, err
		}
		if len(messages) > 0 {
			return messages, Continue, nil
		}
	}
	verdict, err := a.proofStep(ctx)
	return nil, verdict, err
}

// textOf is the text of an answer.
func textOf(an *answer) (out []byte) {
	for _, p := range an.parts {
		if p.Kind == dialect.AnswerText {
			out = append(out, p.Text...)
		}
	}
	return out
}
