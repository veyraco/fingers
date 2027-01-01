package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

const (
	callFor   = 10 * time.Second       // the longest a store may take for one try
	pauseFrom = 100 * time.Millisecond // the first wait between two tries; each next one is twice as long
	pauseTo   = 2 * time.Second
)

// errJournal means that the journal took no entry for as long as the engine tries. The run stops before its next change.
var errJournal = errors.New("engine: the journal cannot be written")

// holds returns ErrLost when the copy does not hold the shard of the run any more under the epoch of the run.
func (a *actor) holds() error {
	if f, ok := a.e.d.Lease.Fence(a.fence.Shard); !ok || f.Epoch != a.fence.Epoch {
		a.halt.set(byLoss)
	}
	if a.halt.lost() {
		return ErrLost
	}
	return nil
}

// pause waits before the next try of something that must happen, after a stop too. It ends with a loss.
func (a *actor) pause(try int) error {
	d := pauseFrom << min(try, 10)
	a.e.d.RT.Sleep(min(d, pauseTo))
	return a.holds()
}

// patiently calls fn until it succeeds, for as long as the engine tries a journal entry. final says which errors are not
// tried again; nor is port.ErrUnreadable.
func (a *actor) patiently(point string, fn func(ctx context.Context) error, final ...error) error {
	rt := a.e.d.RT
	until := rt.Steady() + a.e.c.JournalFor
	for try := 0; ; try++ {
		if err := a.holds(); err != nil {
			return err
		}
		err := core.PointErr(rt, point)
		if err == nil {
			err = bounded(rt, a.halt.write, callFor, fn)
		}
		if err == nil {
			return nil
		}
		for _, f := range final {
			if errors.Is(err, f) {
				return err
			}
		}
		if isA[port.ErrUnreadable](err) {
			return err
		}
		if a.halt.lost() {
			return ErrLost
		}
		if rt.Steady() >= until {
			return err
		}
		if err := a.pause(try); err != nil {
			return err
		}
	}
}

// Append implements Run. The first entry of an epoch opens it.
func (a *actor) Append(kind journal.Kind, plain []byte) (journal.Pos, error) {
	if a.shut != nil {
		return journal.Pos{}, a.shut
	}
	if kind != journal.KindOpen && a.last.Epoch != a.fence.Epoch {
		if err := a.openEpoch(journalv1.OpenReason_OPEN_REASON_TAKEOVER, nil); err != nil {
			return journal.Pos{}, err
		}
	}
	if kind != journal.KindOpen { // the line stands behind the open entry of the holder that writes it
		if err := a.writeReplaced(); err != nil {
			return journal.Pos{}, err
		}
	}
	body, err := a.seal(kind, plain)
	if err != nil {
		return journal.Pos{}, err
	}
	return a.write(kind, body)
}

// writeReplaced writes the line "machine replaced", which support reads: a flags entry that holds only the number of the
// machines. It stands in front of the next entry that the run writes, the results of tools included, and so is not the
// last one of a journal, except when a holder dies between the two. A holder that dies before that entry leaves no line.
func (a *actor) writeReplaced() error {
	n := a.replaced.Swap(0)
	if n == 0 {
		return nil
	}
	plain, err := journal.EncodeBody(journal.KindFlags, &journalv1.Flags{MachinesReplaced: n})
	if err != nil {
		return err
	}
	body, err := a.seal(journal.KindFlags, plain)
	if err != nil {
		return err
	}
	_, err = a.write(journal.KindFlags, body)
	return err
}

func (a *actor) append(kind journal.Kind, m proto.Message) (journal.Pos, error) {
	plain, err := journal.EncodeBody(kind, m)
	if err != nil {
		return journal.Pos{}, err
	}
	return a.Append(kind, plain)
}

func (a *actor) openEpoch(why journalv1.OpenReason, start *journalv1.StartContext) error {
	open := &journalv1.Open{
		CopyId: a.e.d.Copy[:], Reason: why, Attempt: uint32(a.row.Attempt), ManifestHash: a.row.ManifestHash[:], Start: start,
		LastAccepted: &journalv1.Position{Epoch: uint32(a.last.Epoch), Number: uint32(a.last.Number)},
	}
	if a.last == (journal.Pos{}) { // the first entry of a run starts it, also when it failed before it knew its order
		open.Reason, open.LastAccepted = journalv1.OpenReason_OPEN_REASON_START, nil
	}
	_, err := a.append(journal.KindOpen, open)
	return err
}

func (a *actor) next() journal.Pos {
	return journal.Pos{Epoch: a.fence.Epoch, Number: a.last.Number + 1}
}

// seal seals the body of the next entry.
func (a *actor) seal(kind journal.Kind, plain []byte) (body []byte, err error) {
	err = a.patiently("engine/seal", func(context.Context) error {
		body, err = a.e.d.Sealer.Seal(a.ref.Org, a.ref, a.next(), kind, plain)
		return err
	}, journal.ErrTooLarge, journal.ErrBody)
	if errors.Is(err, journal.ErrTooLarge) || errors.Is(err, journal.ErrBody) {
		return nil, err
	}
	return body, unavailable(err)
}

// unavailable marks an error of the journal, or of the objects that belong to it, as one that lasted.
func unavailable(err error) error {
	if err == nil || errors.Is(err, ErrLost) {
		return err
	}
	return fmt.Errorf("%w: %w", errJournal, err)
}

// write appends the sealed entry. Every try has the same bytes, so a try whose answer was lost does no harm.
func (a *actor) write(kind journal.Kind, body []byte) (journal.Pos, error) {
	e := journal.Entry{Pos: a.next(), Kind: kind, At: a.e.d.RT.Now(), Body: body}
	err := a.patiently("engine/journal", func(ctx context.Context) error {
		return a.e.d.Journal.Append(ctx, a.ref, e)
	}, journal.ErrTaken, journal.ErrTooLarge)
	switch {
	case err == nil:
		a.last = e.Pos
		a.e.d.RT.Point("engine/journaled")
		return e.Pos, nil
	case errors.Is(err, journal.ErrTaken): // somebody else writes this run under the epoch of this copy
		a.halt.set(byLoss)
		return journal.Pos{}, ErrLost
	case errors.Is(err, journal.ErrTooLarge):
		return journal.Pos{}, err
	}
	return journal.Pos{}, unavailable(err)
}

// further notes in the run store that the run got further, after the journal took an entry of real work: an answer of the
// model, a result of a tool or an answer to a question of a script (runstate.Store.ClearTries). The entry of a takeover, an
// intent and a replayed answer are none. It writes only when the run was taken over since it got further the last time.
func (a *actor) further() error {
	if a.row.Tries == 0 {
		return nil
	}
	err := a.state.try(a.halt.write, func(ctx context.Context) error {
		return a.e.d.State.ClearTries(ctx, a.fence, a.ref.Org, a.ref.Run)
	})
	if err == nil {
		a.row.Tries = 0
		a.through.Store(true)
	}
	return err
}

// read returns the accepted entries of the run with open bodies. A journal that cannot be read counts as one that cannot be
// written: the next entry would have no place in it.
func (a *actor) read() (entries []journal.Entry, last journal.Pos, err error) {
	err = a.patiently("engine/read", func(ctx context.Context) error {
		entries, last, err = journal.Load(ctx, a.e.d.Journal, a.e.d.Sealer, a.ref)
		return err
	}, journal.ErrChain, journal.ErrBody)
	return entries, last, unavailable(err)
}

// keepResults is journal write 2. The largest results move into objects until the entry is small enough: what the sealer
// says about its size counts (GR670).
func (a *actor) keepResults(m *journalv1.Results) error {
	if err := a.writeReplaced(); err != nil { // in front of the sealing, which binds the position of the entry
		return err
	}
	for {
		plain, err := journal.EncodeBody(journal.KindResults, m)
		if err != nil {
			return err
		}
		body, err := a.seal(journal.KindResults, plain)
		if errors.Is(err, journal.ErrTooLarge) {
			if err := a.moveLargest(m); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		_, err = a.write(journal.KindResults, body)
		return err
	}
}

// moveLargest makes the entry smaller: it puts the largest result into an object. Details that are larger than every result
// go first: they are for people, and the model never had them.
func (a *actor) moveLargest(m *journalv1.Results) error {
	var large, detailed *journalv1.CallResult
	most, details := 0, 0
	for _, r := range m.GetResults() {
		if n := len(r.GetBody()) + proto.Size(r.GetParts()); n > most && r.GetObjectKey() == "" {
			large, most = r, n
		}
		if n := len(r.GetDetails()); n > details {
			detailed, details = r, n
		}
	}
	if most < details {
		detailed.Details = nil
		return nil
	}
	if large == nil {
		return fmt.Errorf("%w: the results of turn %d without their content", journal.ErrTooLarge, m.GetTurn())
	}
	key := fmt.Sprintf("org/%s/runs/%s/results/%d-%d", a.ref.Org, a.ref.Run, m.GetTurn(), large.GetNumber())
	data := large.GetBody()
	if parts := large.GetParts(); parts != nil {
		key += partsObject
		var err error
		if data, err = proto.Marshal(parts); err != nil {
			return err
		}
	}
	if err := a.put(key, data); err != nil {
		return err
	}
	large.Content = &journalv1.CallResult_ObjectKey{ObjectKey: key}
	return nil
}

func (a *actor) put(key string, data []byte) error {
	return unavailable(a.patiently("engine/object", func(ctx context.Context) error {
		return a.e.d.Objects.Put(ctx, a.ref.Org, key, bytes.NewReader(data))
	}))
}

func (a *actor) get(key string) (data []byte, err error) {
	err = a.patiently("engine/object", func(ctx context.Context) error {
		r, err := a.e.d.Objects.Get(ctx, a.ref.Org, key)
		if err != nil {
			return err
		}
		defer r.Close()
		data, err = io.ReadAll(r)
		return err
	})
	return data, unavailable(err)
}

func imageKey(ref journal.Ref, i dialect.ImageRef) string {
	return fmt.Sprintf("org/%s/runs/%s/images/%x", ref.Org, ref.Run, i.Hash)
}

// keepImages stores the images of a message that nobody keeps yet, once per run and image (DV-16). The parts then say where
// the bytes are, and still hold them for the request.
func (a *actor) keepImages(parts []dialect.ContentPart) ([]dialect.ContentPart, error) {
	copied := false
	for i := range parts {
		p := parts[i]
		if p.Kind != dialect.ContentImage || p.Image.Locator != "" || p.Image.Data == nil {
			continue
		}
		key := imageKey(a.ref, p.Image)
		if !a.images[key] {
			if err := a.put(key, p.Image.Data); err != nil {
				return nil, err
			}
			a.images[key] = true
		}
		if !copied {
			parts, copied = append([]dialect.ContentPart(nil), parts...), true
		}
		parts[i].Image.Locator = key
	}
	return parts, nil
}

// withImages gives the images of blocks from the journal their bytes back, for a model that takes images.
func (a *actor) withImages(blocks []dialect.Block) error {
	if !a.model.Images {
		return nil
	}
	fill := func(parts []dialect.ContentPart) (err error) {
		for i := range parts {
			image := &parts[i].Image
			if parts[i].Kind != dialect.ContentImage || image.Data != nil {
				continue
			}
			key := image.Locator
			if key == "" {
				key = imageKey(a.ref, *image)
			}
			if image.Data, err = a.get(key); err != nil {
				return err
			}
		}
		return nil
	}
	for i := range blocks {
		if err := fill(blocks[i].Content); err != nil {
			return err
		}
		for j := range blocks[i].Results {
			if err := fill(blocks[i].Results[j].Content); err != nil {
				return err
			}
		}
	}
	return nil
}

// store is the run store as the calls and the life cycle of a run see it. A write is tried again until it is written, or
// until the copy has lost the shard: a run whose rows are not written must not go on. Only a write whose own context has
// ended is given up, as the plan of an answer is after a stop.
type store struct {
	runstate.Store
	a *actor
}

func (s store) try(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.tryUnless(ctx, fn, nil)
}

// tryUnless is try with one more way out: after a failed try that would be made again, stop says whether the write is
// given up, and with which error. A nil stop never gives up.
func (s store) tryUnless(ctx context.Context, fn func(ctx context.Context) error, stop func(try int, err error) error) error {
	rt := s.a.e.d.RT
	for try := 0; ; try++ {
		err := core.PointErr(rt, "engine/state")
		if err == nil { // toolcall writes the rows of an answer in a task of its own, so a panic must not leave this one
			err = guarded(func() error { return bounded(rt, ctx, callFor, fn) })
		}
		switch {
		case isA[*fault](err):
			return err
		case errors.Is(err, runstate.ErrFenced):
			s.a.halt.set(byLoss)
			return fmt.Errorf("%w: %w", ErrLost, err)
		case err == nil, errors.Is(err, runstate.ErrInput), errors.Is(err, runstate.ErrState), errors.Is(err, runstate.ErrNotFound):
			return err
		}
		if ended := ctx.Err(); ended != nil { // every further try would fail with it
			if err := s.a.holds(); err != nil {
				return err
			}
			return ended
		}
		if stop != nil {
			if given := stop(try, err); given != nil {
				return given
			}
		}
		if err := s.a.pause(try); err != nil {
			return err
		}
	}
}

// PlanChanges implements runstate.Store.
func (s store) PlanChanges(
	ctx context.Context, f core.Fence, org core.OrgID, plans []runstate.ChangePlan, flags runstate.Flags,
) (out []runstate.PlanOutcome, err error) {
	err = s.try(ctx, func(ctx context.Context) error {
		out, err = s.Store.PlanChanges(ctx, f, org, plans, flags)
		return err
	})
	return out, err
}

// PaymentsOfTree implements runstate.Store.
func (s store) PaymentsOfTree(ctx context.Context, org core.OrgID, root core.OrderID) (out []runstate.TreePayment, err error) {
	err = s.try(ctx, func(ctx context.Context) error {
		out, err = s.Store.PaymentsOfTree(ctx, org, root)
		return err
	})
	return out, err
}

// MarkResultLost implements runstate.Store.
func (s store) MarkResultLost(ctx context.Context, f core.Fence, org core.OrgID, key core.ToolKey) error {
	return s.try(ctx, func(ctx context.Context) error { return s.Store.MarkResultLost(ctx, f, org, key) })
}

// SettleChange implements runstate.Store.
func (s store) SettleChange(ctx context.Context, f core.Fence, org core.OrgID, key core.ToolKey, st core.ChangeState, ref string) error {
	return s.try(ctx, func(ctx context.Context) error { return s.Store.SettleChange(ctx, f, org, key, st, ref) })
}

// AckSignals implements runstate.Store.
func (s store) AckSignals(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID, seq int32) error {
	return s.try(ctx, func(ctx context.Context) error { return s.Store.AckSignals(ctx, f, org, run, seq) })
}

// BeginRun implements runstate.Store. A job handle that does not open (runstate.ErrHandle) is not tried for ever: the run
// gets the error after engine.Config.HandleFor of tries, and at once when the handle is lost, so that it gives its place
// back. A stop does not wait for the handle: the run then ends by its row alone (a.byRow). A hand-over of the shard
// leaves the run for the next holder. Every other error of the store is tried until it is over, as for every write.
func (s store) BeginRun(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID) (row runstate.RunRow, err error) {
	rt := s.a.e.d.RT
	var since time.Duration
	failed := false // since holds the time of the first answer about the handle
	err = s.tryUnless(ctx, func(ctx context.Context) error {
		row, err = s.Store.BeginRun(ctx, f, org, run)
		return err
	}, func(try int, err error) error {
		if !errors.Is(err, runstate.ErrHandle) {
			return nil
		}
		switch {
		case s.a.halt.stopped():
			s.a.byRow = true
			return ErrStopped
		case s.a.leaving():
			return errOldRow
		case errors.Is(err, runstate.ErrHandleLost):
			return err
		}
		if !failed {
			failed, since = true, rt.Steady()
		}
		if rt.Steady()-since+min(pauseFrom<<min(try, 10), pauseTo) > s.a.e.c.HandleFor {
			return err
		}
		return nil
	})
	return row, err
}

// Park implements runstate.Store.
func (s store) Park(ctx context.Context, f core.Fence, in runstate.ParkInput) error {
	return s.try(ctx, func(ctx context.Context) error { return s.Store.Park(ctx, f, in) })
}

// EndRun implements runstate.Store.
func (s store) EndRun(ctx context.Context, f core.Fence, in runstate.EndInput) (out runstate.EndResult, err error) {
	err = s.try(ctx, func(ctx context.Context) error {
		out, err = s.Store.EndRun(ctx, f, in)
		return err
	})
	return out, err
}

// closeTries is how often the owner is asked what became of a call before that counts as unknown, once after a stop.
const closeTries = 3

// settleCall finds out what became of a changing call that has no result, and writes it to the row of the call (FG59,
// GR685). sent says that the call may have reached its owner; the owner then closes the key, so that nothing can happen
// under it later. The result is that of the call when it was made after all; the row of a change outside keeps it, for another
// attempt (FG58).
func (a *actor) settleCall(
	tool string, scope core.Scope, key core.ToolKey, sandbox, sent bool,
) (state core.ChangeState, made *port.ToolResult, err error) {
	kept := ""
	state = core.ChangeRefused
	if sent {
		state = core.ChangeUnknown
	}
	for try := 0; sent && !sandbox && state == core.ChangeUnknown && try < closeTries; try++ { // nobody outside the sandbox knows its keys
		var outcome port.CloseOutcome
		err := bounded(a.e.d.RT, a.halt.write, callFor, func(ctx context.Context) (err error) {
			outcome, err = a.e.d.Tools.CloseKey(ctx, a.rc, tool, key)
			return err
		})
		switch {
		case a.halt.lost():
			return state, nil, ErrLost
		case err != nil && a.halt.stopped():
			try = closeTries
		case err != nil:
			if err := a.pause(try); err != nil {
				return state, nil, err
			}
		case outcome.Done():
			state, made = core.ChangeDone, &outcome.Result
			if made.Label != port.LabelInside {
				made.Label = port.LabelOutsideContent
			}
			if runstate.KeepsResult(scope, sandbox, state) {
				kept = toolcall.StoredResult(*made)
			}
		case outcome.State == port.CloseRefused:
			state = core.ChangeRefused
		default:
			try = closeTries // the owner does not know it
		}
	}
	return state, made, a.settleRow(key, state, kept)
}

// loseRow marks a row that is done as one whose result nobody knows any more, before the run parks to ask a person (FG33).
func (a *actor) loseRow(key core.ToolKey) error {
	err := a.state.MarkResultLost(a.halt.write, a.fence, a.ref.Org, key)
	if errors.Is(err, runstate.ErrState) || errors.Is(err, runstate.ErrNotFound) {
		return nil
	}
	return err
}

// settleRow writes what became of a call to its row. result is what the row keeps of a change outside, else empty.
func (a *actor) settleRow(key core.ToolKey, state core.ChangeState, result string) error {
	err := a.state.SettleChange(a.halt.write, a.fence, a.ref.Org, key, state, result)
	if errors.Is(err, runstate.ErrState) || errors.Is(err, runstate.ErrNotFound) { // it was settled, or never planned
		return nil
	}
	return err
}

// ask puts a question to the tool gateway a few times, once after a stop, and reports whether it answered. The error is that
// of a lost shard.
func (a *actor) ask(what string, fn func(ctx context.Context) error) (bool, error) {
	rt := a.e.d.RT
	for try := 0; try < closeTries; try++ {
		err := core.PointErr(rt, "engine/"+what)
		if err == nil {
			err = bounded(rt, a.halt.write, callFor, fn)
		}
		switch {
		case a.halt.lost():
			return false, ErrLost
		case err == nil:
			return true, nil
		case a.halt.stopped():
			return false, nil
		}
		if err := a.pause(try); err != nil {
			return false, err
		}
	}
	return false, nil
}
