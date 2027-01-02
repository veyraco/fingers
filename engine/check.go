package engine

import (
	"context"
	"errors"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// leaseLook is how often a run that waits for the lease of its copy looks again. No task can wait for a lease.
const leaseLook = 250 * time.Millisecond

// NoteRightsUnknown is the note of the park entry of a run whose rights the host could not tell (port.RightsNotKnown).
// The park has the reason core.ParkServiceDown, which is used for other services too: the note tells its parks from
// theirs. A life cycle that counts parks for a service of its own leaves these out.
const NoteRightsUnknown = "the rights of the run cannot be read"

// proved returns when the lease of the copy can be proved: before that no model call and no change starts (FG29).
func (a *actor) proved() error {
	for {
		if err := a.holds(); err != nil {
			return err
		}
		if err := a.halt.err(); err != nil {
			return err
		}
		if a.e.d.Lease.Valid() {
			return nil
		}
		if err := a.halt.sleep(a.e.d.RT, leaseLook); err != nil {
			return err
		}
	}
}

// allowed reports whether the run may take its next step here: the lease, a hand-over, an emergency stop and the access of
// the person it acts for.
func (a *actor) allowed() error {
	if err := a.proved(); err != nil {
		return err
	}
	if a.leaving() {
		return ErrLost // the turn has ended, and the next holder begins the next one (FG29)
	}
	return a.granted()
}

// granted implements host: an emergency stop and the access of the person the run acts for (AD21, RC93). It is asked at the
// start of a turn, twice for each call of a tool, and before each try of a model step, also of one that a compaction makes (Ready).
// The emergency stop lies in memory. The host may wait before it answers about the access (askRights), so the stop is looked at
// again after it. An emergency stop goes first when both hold.
//
// Only port.RightsAllowed lets the run go on. port.RightsRefused parks it for a person. Every other answer, the zero
// value and a number without a name among them, says that nobody can tell: the run parks for the service
// (NoteRightsUnknown) with a due time, which settle sets on the task of the run, and no person is asked. The run that
// has a place again asks before its first step.
//
// Here the run that grew above its approved size stops too (journal.SignalSizeGrew, RC80): what runs ends, nothing new starts,
// and the run parks until a person has answered the new quote. Whether the shard goes to another copy is not asked
// here: a turn that began ends in the copy that leaves. The one exception is a wait for the answer about the access: when it
// is still open at the first look (250 ms) at a shard that leaves, it ends with ErrLost, inside a turn too.
func (a *actor) granted() error {
	if stopped, why := a.e.d.Defs.Stopped(a.rc.Manifest); stopped {
		return parks(core.ParkEmergencyStop, why)
	}
	may, why, err := a.askRights()
	if err != nil {
		return err
	}
	if stopped, stop := a.e.d.Defs.Stopped(a.rc.Manifest); stopped { // it came during the wait
		return parks(core.ParkEmergencyStop, stop)
	}
	switch may {
	case port.RightsAllowed:
		return a.overSize()
	case port.RightsRefused:
		return parks(core.ParkNeedsApprovalAgain, why)
	}
	return parks(core.ParkServiceDown, NoteRightsUnknown)
}

// overSize is the reason to park of a run that grew above its approved size and has not waited for its quote yet.
func (a *actor) overSize() error {
	a.box.mu.Lock()
	grown := a.box.grown
	a.box.mu.Unlock()
	if grown {
		return parks(core.ParkQuote, "the work is larger than approved: a person has to answer")
	}
	return nil
}

// check is step 1. Everything in it is in memory, except the entry for a message that arrived and the question about the
// rights, for which the host may wait.
func (a *actor) check(ctx context.Context, first bool, waiting []message) ([]message, error) {
	if err := a.allowed(); err != nil {
		return nil, err
	}
	turns := a.loop.turn
	if first {
		turns-- // the first turn has begun already
	}
	near, err := a.limits(turns)
	if err != nil {
		return nil, err
	}
	steers, err := a.steer(ctx)
	if err != nil {
		return nil, err
	}
	kept := a.kept
	a.kept = nil
	// Steer messages come first and notices behind them, because the journal has them in this order (history).
	return slices.Concat(kept, waiting, steers, a.takeInjected(), near), nil
}

// use is how much of one limit the run used.
type use struct {
	name    prompt.Limit
	end     Limit
	share   float64
	reached bool
}

// limits checks what the run used in the turns up to now, and returns the notices about limits that are near (FG45). Each
// limit is told once.
//
// A script asks with the turn less one, also in a turn of the host: one that stands behind the model's last step would
// otherwise end its own script with the limit of turns.
func (a *actor) limits(turns core.Turn) ([]message, error) {
	c := &a.e.c
	most := a.stepLimit()
	turns -= a.host.turns                               // the calls of the host are no steps of the model
	a.host.atLimit = int(turns) >= most && a.hostNext() // move applies it when the model is asked after all
	uses := []use{{prompt.TurnLimit, LimitTurns, float64(turns) / float64(most), int(turns) >= most && !a.host.atLimit}}
	for _, t := range a.times() {
		if t.most > 0 {
			uses = append(uses, use{prompt.TimeLimit, LimitTime, float64(t.used) / float64(t.most), t.used >= t.most})
		}
	}
	money := func(name prompt.Limit, end Limit, u port.LimitUse) {
		if u.Set {
			uses = append(uses, use{name, end, float64(u.Used), u.Reached()})
		}
	}
	money(prompt.TokenLimit, LimitTokens, a.usage.Limits.Tokens)
	money(prompt.BudgetLimit, LimitMoney, a.usage.Limits.Money)
	money(prompt.BudgetLimit, LimitCredits, a.usage.Limits.Credits)

	for _, u := range uses {
		if u.reached {
			return nil, &ending{limit: u.end}
		}
	}
	var near []message
	for _, u := range uses {
		if u.share*100 < float64(c.NoticeAt) || a.told[u.name] {
			continue
		}
		a.told[u.name] = true
		near = append(near, a.notice(prompt.LimitNotice(u.name, c.NoticeAt), journalv1.NoticeKind_NOTICE_KIND_LIMIT_NEAR))
	}
	return near, nil
}

// spentTime is one limit of time.
type spentTime struct{ used, most time.Duration }

// times returns the held time of the order over all attempts, and that of this run (FG41, FG45). Both run on the steady
// clock from the moment the run got its place here; calls that run together count once, because the place is what counts.
// Time that was lost through a machine of the platform is taken out of both (runstate.SpareRecord.FaultSeconds).
func (a *actor) times() [2]spentTime {
	here := a.e.d.RT.Steady() - a.began
	own := here
	if a.row.Attempt == 1 {
		own += a.spent // every closed interval of the order is one of this run
	}
	longest := time.Duration(a.order.LongestRunSeconds) * time.Second
	if a.answers() && (longest <= 0 || longest > answerTime) {
		longest = answerTime
	}
	return [2]spentTime{
		{max(a.spent+here-time.Duration(a.lost.Load()), 0), time.Duration(a.order.CapActiveSeconds) * time.Second},
		{max(own-time.Duration(a.ranLost.Load()), 0), longest},
	}
}

// left returns the held time that the run may still use.
func (a *actor) left() time.Duration {
	left := time.Duration(math.MaxInt64)
	for _, t := range a.times() {
		if t.most > 0 {
			left = min(left, max(t.most-t.used, 0))
		}
	}
	return left
}

// Left implements Run.
func (a *actor) Left() time.Duration { return a.left() }

// notice makes a message that code adds for the model.
func (a *actor) notice(b dialect.Block, kind journalv1.NoticeKind) message {
	a.notes++
	return message{id: a.noteID(), block: b, notice: kind}
}

// Inject implements Run.
func (a *actor) Inject(b dialect.Block) error {
	if b.Kind != dialect.BlockNotice || len(b.Text) == 0 {
		return errNoNotice
	}
	kind := noticeKind(b.Text)
	a.returned = a.returned || kind == journalv1.NoticeKind_NOTICE_KIND_PROOF_MISSING
	a.injected = append(a.injected, a.notice(b, kind))
	return nil
}

func (a *actor) takeInjected() []message {
	out := a.injected
	a.injected = nil
	return out
}

// mailbox is what other tasks leave for a run. The run's task looks into it at step 1 and at the end of a turn.
type mailbox struct {
	mu      sync.Mutex
	asked   int32             // the signals up to this number were asked for
	listed  int32             // and up to this one the list was read
	seen    map[[16]byte]bool // signals that are in waiting, in stop or in the journal
	waiting []heard
	stop    *journal.Signal
	stopAt  time.Duration // when the stop was read
	asks    *core.Digest  // the call that the run waits for a yes to while it keeps its place
	yes     *port.Yes     // the yes that was given for it
	idle    time.Duration // since when the run only waits; negative while it does something
	dropped bool          // the conversation was given up in the meantime
	// The size of a run is asked about once (RC80): quoted says that the question was raised, and every later
	// journal.SignalSizeGrew is nothing. grown says that the run has still to park for it, and grownID names the signal as
	// long as no entry of the journal does; while it does, the row does not count the signal as applied (acknowledge).
	quoted, grown bool
	grownID       [16]byte
}

// heard is a signal that waits for the end of the turn: a steer message, or the answer to keep the approved size.
type heard struct {
	kind uint8
	id   [16]byte
	text []byte
}

// listen reads the signals of the run when its row counts more of them than were read (S-072). A stop takes effect here
// and now; steer messages wait for the end of the turn. When something cannot be read, the next sweep asks again.
func (a *actor) listen(seq int32) {
	a.box.mu.Lock()
	known := seq <= a.box.asked
	a.box.asked = max(a.box.asked, seq)
	a.box.mu.Unlock()
	if known {
		return
	}
	a.e.d.RT.Go("engine/signals", func() {
		if err := guarded(func() error { return a.hear(seq) }); err != nil {
			a.box.mu.Lock()
			a.box.asked = min(a.box.asked, a.box.listed)
			a.box.mu.Unlock()
		}
	})
}

// hear reads the list of signals. seq was read from the row before, so the list has all signals up to it.
func (a *actor) hear(seq int32) error {
	var signals []journal.Signal
	err := bounded(a.e.d.RT, a.halt.write, callFor, func(ctx context.Context) (err error) {
		signals, err = a.e.d.Signals.List(ctx, a.ref)
		return err
	})
	if err != nil {
		return err
	}
	return a.sort(signals, seq)
}

// sort puts signals into the box. One that cannot be opened is left out, and the error says so: a stop behind it must not
// wait for it.
func (a *actor) sort(signals []journal.Signal, seq int32) (failed error) {
	stop := false
	for _, s := range signals {
		a.box.mu.Lock()
		seen := a.box.seen[s.ID]
		a.box.mu.Unlock()
		if seen {
			continue
		}
		var text []byte
		if s.Kind == journal.SignalSteer || s.Kind == journal.SignalFinishSmaller {
			var err error
			if text, err = journal.OpenSignal(a.e.d.Sealer, a.ref, s.Body); err != nil {
				failed = err
				continue
			}
		}
		a.box.mu.Lock()
		switch {
		case a.box.seen[s.ID]: // another list was faster
		case s.Kind == journal.SignalStop:
			if a.box.stop == nil {
				a.box.stop, a.box.stopAt = &s, a.e.d.RT.Steady()
			}
			stop = true
		case s.Kind == journal.SignalSteer || s.Kind == journal.SignalFinishSmaller:
			a.box.waiting = append(a.box.waiting, heard{s.Kind, s.ID, text})
		case s.Kind == journal.SignalSizeGrew && !a.box.quoted: // nothing halts: the call that runs ends first
			a.box.quoted, a.box.grown, a.box.grownID = true, true, s.ID
		}
		a.box.seen[s.ID] = true
		a.box.mu.Unlock()
	}
	if stop {
		a.halt.set(byStop)
	}
	if failed == nil {
		a.box.mu.Lock()
		a.box.listed = max(a.box.listed, seq)
		a.box.mu.Unlock()
	}
	return failed
}

// proofStep asks the life cycle for the proof that the job is done (Lifecycle.Finish, FG12). When the answer sends the run
// back to the model, the signals of the run are read once before anything of that happens: a host may store a stop with the
// answer of its check, and the wake for it comes later, so a model call could begin in front of it (FG54, S-072). With a
// stop the run ends as stopped. The notice that the life cycle injected then reaches nobody and no entry, so it is not
// counted as a return.
//
// Only a stop is taken from that read; a message of a person keeps its way (listen). A read that fails changes nothing: the
// run goes back to the model, and the stop comes on the ways that bring every stop.
func (a *actor) proofStep(ctx context.Context) (Verdict, error) {
	verdict, err := a.e.h.Lifecycle.Finish(ctx, a)
	if err != nil || verdict != Continue {
		return verdict, err
	}
	if a.halt.err() == nil {
		var signals []journal.Signal
		if err := bounded(a.e.d.RT, a.halt.write, callFor, func(ctx context.Context) (err error) {
			signals, err = a.e.d.Signals.List(ctx, a.ref)
			return err
		}); err == nil {
			// Zero: the list counts as read for no signal, so a message in it is still read on its own way. A stop needs no
			// body, so nothing here can fail to open.
			_ = a.sort(slices.DeleteFunc(signals, func(s journal.Signal) bool { return s.Kind != journal.SignalStop }), 0)
		}
	}
	a.box.mu.Lock()
	stop := a.box.stop != nil // a read beside this one may have noted it and not halted the run yet
	a.box.mu.Unlock()
	if stop {
		a.halt.set(byStop)
	}
	if err := a.halt.err(); err != nil {
		return Ended, err
	}
	return Continue, nil
}

// steer implements host. The messages are written before the model sees them, and only then does the row say that they
// were applied: whoever comes in between finds them in the journal (journal.Unapplied).
func (a *actor) steer(ctx context.Context) ([]message, error) {
	a.box.mu.Lock()
	if a.box.stop != nil { // it came at this very moment
		a.box.mu.Unlock()
		a.halt.set(byStop)
		return nil, ErrStopped
	}
	waiting, listed := a.box.waiting, a.box.listed
	a.box.waiting = nil
	a.box.mu.Unlock()

	var out []message
	if len(waiting) > 0 {
		entry := &journalv1.Steer{}
		for _, h := range waiting {
			entry.Signals = append(entry.Signals, &journalv1.AppliedSignal{
				SignalId: h.id[:], Kind: uint32(h.kind), Text: h.text,
			})
			switch {
			case h.kind == journal.SignalSteer:
				out = append(out, message{id: core.FormatID(h.id), block: messageBlock(dialect.BlockSteer, h.text, nil)})
			case len(h.text) > 0:
				out = append(out, message{id: core.FormatID(h.id), block: prompt.FinishSmaller(string(h.text))})
			}
		}
		if _, err := a.append(journal.KindSteer, entry); err != nil {
			return nil, err
		}
		if len(out) > 0 { // the model has to read it: the step is not forced to be the one without tools
			a.host.heard, a.host.forming = true, false
		}
	}
	return out, a.acknowledge(ctx, listed)
}

// acknowledge says in the row of the run which signals were applied.
func (a *actor) acknowledge(ctx context.Context, listed int32) error {
	a.box.mu.Lock()
	unwritten := a.box.grown && a.box.grownID != [16]byte{} // the journal does not name the signal yet: a crash must not lose it
	a.box.mu.Unlock()
	if unwritten || listed <= a.acked {
		return nil
	}
	if err := a.state.AckSignals(ctx, a.fence, a.ref.Org, a.ref.Run, listed); err != nil {
		return err
	}
	a.acked = listed
	return nil
}

// recordGrown writes into the journal, in front of the park entry, that the run heard that it grew. From there on the
// journal keeps the question, so that no copy raises it a second time and none goes on without its answer (history, catchUp).
func (a *actor) recordGrown() error {
	a.box.mu.Lock()
	id := a.box.grownID
	a.box.grown, a.box.grownID = false, [16]byte{}
	a.box.mu.Unlock()
	if id == [16]byte{} {
		return nil
	}
	_, err := a.append(journal.KindSteer, &journalv1.Steer{Signals: []*journalv1.AppliedSignal{
		{SignalId: id[:], Kind: uint32(journal.SignalSizeGrew)},
	}})
	return err
}

// recordStop writes the stop into the journal. Messages that still wait stay where they are: nobody reads them any more
// (DV-02). The row does not say that the stop was applied: the open signal is what brings a parked run to the next holder
// when this copy dies before the run has ended, and a run that has ended needs nobody.
func (a *actor) recordStop() error {
	a.box.mu.Lock()
	stop := a.box.stop
	a.box.stop = nil
	a.box.mu.Unlock()
	if stop == nil {
		return nil
	}
	_, err := a.append(journal.KindSteer, &journalv1.Steer{Signals: []*journalv1.AppliedSignal{
		{SignalId: stop.ID[:], Kind: uint32(journal.SignalStop)},
	}})
	return err
}

// Approve implements Run.
func (a *actor) Approve(digests ...core.Digest) {
	yeses := make([]port.Yes, len(digests))
	for i, digest := range digests {
		yeses[i].Digest = digest
	}
	a.ApproveUntil(yeses...)
}

// YesRun is a Run that takes yeses with their ends (GR667). The engine's runs are.
type YesRun interface {
	Run
	// ApproveUntil is Run.Approve for yeses that have an end. None lets a call start from its end on.
	ApproveUntil(yeses ...port.Yes)
}

var _ YesRun = (*actor)(nil)

// ApproveUntil implements YesRun.
func (a *actor) ApproveUntil(yeses ...port.Yes) {
	if a.unused != nil {
		yeses = a.unused(yeses)
	}
	a.loop.tools.ApproveUntil(yeses...)
}

// approved takes a yes, when it is about the call that the run waits for at this moment. Any other yes comes through
// Lifecycle.Resume: one that is left here could let another call pass that looks the same. A yes whose end has come is none.
// Of several for the call the one that ends first is taken (toolcall.EndsFirst), and it keeps its end: whether it still
// counts is decided when the call starts.
func (a *actor) approved(yeses []port.Yes) bool {
	now := a.e.d.RT.Now()
	a.box.mu.Lock()
	var taken *port.Yes
	if a.box.asks != nil {
		for _, yes := range yeses {
			if yes.Digest != *a.box.asks || !yes.Until.IsZero() && !now.Before(yes.Until) {
				continue
			}
			if taken == nil || toolcall.EndsFirst(yes.Until, taken.Until) < 0 {
				taken = &yes
			}
		}
	}
	if taken != nil {
		a.box.asks, a.box.yes = nil, taken
	}
	a.box.mu.Unlock()
	if taken != nil {
		a.bell.Put(nil)
	}
	return taken != nil
}

// approve implements host. The call waits for a yes and the run keeps its place for a while (S-101): people who sit in
// front of the task answer soon, a connection can be back in a moment, and a run that keeps its place goes on at once.
// It returns the yes that came, with its end. The approval of the plan says whose yes it is. A call that only the host
// holds has a phase, a line and a park reason of its own, because nobody is asked to approve it; every other one reads and
// parks as a call that a person has to approve. The host may give its own yes on the word of that phase, so it is written
// only when no person is needed (U18), and only after the run has begun to listen: a yes that comes at once is heard.
//
// When the call waits because of what an earlier attempt did, an unrepeated payment or another change to the same outside
// target, the run parks at once. While it keeps its place, a host sees only that a call needs approval, and the yes of a rule
// could come in (Engine.Approve) before anybody knows what the wait is about. So the park names the earlier changes first, and
// the only way for a yes is Lifecycle.Resume.
func (a *actor) approve(_ context.Context, p toolcall.Planned, earlier runstate.EarlierChanges, payment bool) (port.Yes, error) {
	if earlier.Count > 0 {
		why, note := core.ParkApproval, "an earlier attempt changed the same target: a person has to approve a call of "
		if payment {
			why, note = core.ParkEarlierPayment, "a payment of an earlier attempt is not repeated: a person has to approve a call of "
		}
		a.update(p, port.UpdateRequest, "Needs approval")
		return port.Yes{}, &ending{park: why, note: note + p.Plan.Tool, earlier: earlier}
	}
	phase, line, why, note := port.UpdateRequest, "Needs approval", core.ParkApproval, "a person has to approve a call of "
	if p.Plan.Approval == port.ApprovalHostHolds {
		phase, line, why, note = port.UpdateHostHolds, "Waiting", core.ParkHostHolds, "the host holds a call of "
	}
	a.box.mu.Lock()
	a.box.asks, a.box.yes = &p.Plan.Digest, nil
	a.box.mu.Unlock()
	a.update(p, phase, line)
	come := func() bool {
		a.box.mu.Lock()
		defer a.box.mu.Unlock()
		return a.box.yes != nil
	}
	a.rest(come)
	err := a.wait(min(a.e.c.HoldLongest, a.left()/time.Duration(a.e.c.HoldPart)), come)
	a.box.mu.Lock()
	a.box.asks = nil
	yes := a.box.yes
	a.box.mu.Unlock()
	if yes != nil && errors.Is(err, ErrLost) && a.halt.err() == nil {
		// The shard began to leave when the yes was taken. Whoever gave it was told that it is used, so nobody gives it to the
		// next holder: the call runs here, and the turn ends as usual.
		err = a.idle(func() error { return nil }) // reads the conversation again when the sweep took it
	}
	switch {
	case err == nil && yes == nil:
		return port.Yes{}, &ending{park: why, note: note + p.Plan.Tool}
	case err != nil:
		return port.Yes{}, err
	}
	return *yes, nil
}

// wait waits for d, and shorter when come reports true, when the run is halted or when its shard goes to another copy: a
// run that only waits need not wait here.
func (a *actor) wait(d time.Duration, come func() bool) error {
	rt := a.e.d.RT
	until := rt.Steady() + d
	return a.idle(func() error {
		for {
			if err := a.halt.err(); err != nil {
				return err
			}
			if a.leaving() {
				return ErrLost
			}
			left := until - rt.Steady()
			if left <= 0 || come() {
				return nil
			}
			a.bell.Take(left)
		}
	})
}

// idle runs fn, which only waits. When the copy is short of memory, the sweep takes the conversation of a run that waits
// for long; it is read from the journal again before the run goes on (FG55). After an error of fn it stays away, and the next
// idle that ends well brings it back.
func (a *actor) idle(fn func() error) error {
	a.box.mu.Lock()
	a.box.idle = a.e.d.RT.Steady()
	a.box.mu.Unlock()
	err := fn()
	a.box.mu.Lock()
	dropped := a.box.dropped
	a.box.idle = -1
	if err == nil {
		a.box.dropped = false
	}
	a.box.mu.Unlock()
	if err != nil || !dropped {
		return err
	}
	p, err := a.conversation()
	if err != nil {
		return err
	}
	return a.rebuild(p.blocks)
}

// dropPieces takes the conversation of a run that has waited for at least that long. It is called by the sweep.
func (a *actor) dropPieces(after time.Duration) {
	a.box.mu.Lock()
	defer a.box.mu.Unlock()
	if a.box.idle >= 0 && !a.box.dropped && a.pieces != nil && a.e.d.RT.Steady()-a.box.idle >= after {
		a.pieces, a.box.dropped = nil, true
	}
}
