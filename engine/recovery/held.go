package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
)

// errNoTurn is the answer to a hook that wants to go on with a run that recovery ends or parks.
var errNoTurn = errors.New("recovery: the run has no next turn here")

// held is a run while recovery looks after it. It writes the journal of the run in the new epoch, and it is the
// engine.Run that the life cycle gets for a run that ends or parks here. Only the task that looks after the run uses it.
type held struct {
	t   *takeover
	row *runstate.RunRow
	ref journal.Ref
	rc  port.RunContext // complete after know

	knows   bool
	handled bool // the job handle is in the context (takeHandle)
	// lost is set by restart. An open entry that is written from then on carries the mark of the loss, so that an end that is
	// cut off behind it is still an end because of the loss (journal.LostPart).
	lost    bool
	entries []journal.Entry // what counts of the journal, with plain bodies
	last    journal.Pos
}

var _ engine.Run = (*held)(nil)

func newHeld(t *takeover, row *runstate.RunRow) *held {
	return &held{t: t, row: row, ref: journal.Ref{Org: row.Org, Run: row.ID}, rc: port.RunContext{
		Org: row.Org, Run: row.ID, Order: row.Order, Attempt: uint16(row.Attempt), Loop: row.Loop, Shard: row.RunShard,
		DataShard: row.ShardID, Manifest: port.ManifestRef{Org: row.Org, Hash: row.ManifestHash},
	}}
}

// takeHandle puts the job handle of the run into its context. The row of a run here is from a list, which carries none
// (runstate.Store), so the one run is read. It has to be called before the context leaves recovery: before the life cycle
// ends or parks the run, and before an owner is asked about a call of it.
//
// A store may be unable to open the handle for as long as anybody can wait, and the workers of recovery serve all shards
// and organizations. So the read is tried closeTries times only, and the caller decides what the error means: a park or an
// end of the run goes on without the handle, and no owner is asked without it. The silence does not count as one of the
// journals (takeover.ask), because it says nothing about the other runs. An error that wraps engine.ErrLost is that of a
// lost shard.
func (h *held) takeHandle() error {
	for try := 0; !h.handled; try++ {
		err := h.t.once("recovery/state", func(ctx context.Context) error {
			one, err := h.t.r.d.State.Run(ctx, h.ref.Org, h.ref.Run)
			if err == nil {
				h.rc.Handle, h.handled = one.JobHandle, true
			}
			return err
		})
		switch {
		case err == nil:
			return nil
		case errors.Is(err, runstate.ErrFenced):
			return fmt.Errorf("%w: %w", engine.ErrLost, err)
		}
		if lost := h.t.pause(try); lost != nil {
			return lost
		}
		if try+1 == closeTries {
			return err
		}
	}
	return nil
}

// know completes the context of the run from its order; the handle is not part of it (takeHandle). A manifest that cannot
// be read stays away: no owner is then asked about a call of the run, and what became of the call counts as unknown.
func (h *held) know() error {
	if h.knows {
		return nil
	}
	o, err := h.t.order(h.row)
	if err != nil {
		return err
	}
	if h.rc.Line, err = h.t.line(h.row, o); err != nil {
		return err
	}
	h.rc.RootOrder, h.rc.Kind, h.rc.OrderKind, h.rc.Priority = o.RootOrder, o.RunKind, o.Kind, o.Priority
	h.rc.StartedBy, h.rc.Depth, h.rc.Task, h.rc.Installation = o.StartedBy, uint8(o.Depth), o.TaskID, o.AgentInstallation
	h.rc.Principal = o.PrincipalRef
	manifest := new(port.Manifest)
	if json.Unmarshal(h.row.Manifest, manifest) == nil {
		h.rc.Manifest.Doc = manifest
	}
	h.knows = true
	return nil
}

// read reads the journal of the run.
func (h *held) read() error {
	return h.t.ask("recovery/read", func(ctx context.Context) (err error) {
		h.entries, h.last, err = journal.Load(ctx, h.t.r.d.Journal, h.t.r.d.Sealer, h.ref)
		return err
	}, journal.ErrChain, journal.ErrBody)
}

// open writes the open entry of this epoch. It names the last entry that counts, and that makes everything else that the
// journal holds or will get from older epochs worth nothing. Without an entry that counts it begins a new chain. In a restart
// it says that a part of the journal was lost.
func (h *held) open() error {
	open := &journalv1.Open{
		CopyId: h.t.r.d.Copy[:], Reason: journalv1.OpenReason_OPEN_REASON_TAKEOVER, Attempt: uint32(h.row.Attempt),
		ManifestHash: h.row.ManifestHash[:], LostPart: h.lost,
		LastAccepted: &journalv1.Position{Epoch: uint32(h.last.Epoch), Number: uint32(h.last.Number)},
	}
	if h.last == (journal.Pos{}) {
		open.Reason, open.LastAccepted = journalv1.OpenReason_OPEN_REASON_START, nil
	}
	plain, err := journal.EncodeBody(journal.KindOpen, open)
	if err != nil {
		return err
	}
	return h.write(journal.KindOpen, plain)
}

// Append implements engine.Run. The first entry of the epoch opens it.
func (h *held) Append(kind journal.Kind, plain []byte) (journal.Pos, error) {
	if kind != journal.KindOpen && h.last.Epoch != h.t.f.Epoch {
		if err := h.open(); err != nil {
			return journal.Pos{}, err
		}
	}
	if err := h.write(kind, plain); err != nil {
		return journal.Pos{}, err
	}
	return h.last, nil
}

// write writes one entry behind the last one. Every try has the same bytes. A journal.ErrTaken means that an entry of this
// copy arrived after it had been given up; the run is then read and looked after again.
func (h *held) write(kind journal.Kind, plain []byte) error {
	d := &h.t.r.d
	e := journal.Entry{Pos: journal.Pos{Epoch: h.t.f.Epoch, Number: h.last.Number + 1}, Kind: kind, At: d.RT.Now()}
	if err := h.t.ask("recovery/seal", func(context.Context) (err error) {
		e.Body, err = d.Sealer.Seal(h.ref.Org, h.ref, e.Pos, kind, plain)
		return err
	}, journal.ErrTooLarge, journal.ErrBody); err != nil {
		return err
	}
	if err := h.t.ask("recovery/journal", func(ctx context.Context) error {
		return d.Journal.Append(ctx, h.ref, e)
	}, journal.ErrTaken, journal.ErrTooLarge); err != nil {
		return fmt.Errorf("recovery: entry %s: %w", e.Pos, err)
	}
	e.Body = plain
	h.entries, h.last = append(h.entries, e), e.Pos
	return nil
}

// Context implements engine.Run.
func (h *held) Context() port.RunContext { return h.rc }

// Fence implements engine.Run.
func (h *held) Fence() core.Fence { return h.t.f }

// Row implements engine.Run.
func (h *held) Row() runstate.RunRow { return *h.row }

// Totals implements engine.Run: what the journal says that the attempt used.
func (h *held) Totals() *journalv1.Totals {
	out := &journalv1.Totals{}
	var changing map[uint32]bool // the changing calls of the last answer
	for _, e := range h.entries {
		if e.Kind != journal.KindAnswer && e.Kind != journal.KindResults && e.Kind != journal.KindCompacted && e.Kind != journal.KindWithdrawn {
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			continue // the number is for people, and the end of the run must not fail for it
		}
		switch m := body.(type) {
		case *journalv1.Compacted: // the calls of a compaction are no turns, and their tokens count
			for _, c := range m.GetCalls() {
				u := c.GetUsage()
				out.Input += u.GetInput()
				out.CachedInput += u.GetCachedInput()
				out.CacheWrite += u.GetCacheWrite()
				out.Output += u.GetOutput()
			}
		case *journalv1.Withdrawn: // no turn, and its tokens count
			u := m.GetCall().GetUsage()
			out.Input += u.GetInput()
			out.CachedInput += u.GetCachedInput()
			out.CacheWrite += u.GetCacheWrite()
			out.Output += u.GetOutput()
		case *journalv1.Answer:
			if m.GetHostMove() == 0 { // the calls of the host are no turn of a model
				out.Turns++
			}
			out.Input += m.GetUsage().GetInput()
			out.CachedInput += m.GetUsage().GetCachedInput()
			out.CacheWrite += m.GetUsage().GetCacheWrite()
			out.Output += m.GetUsage().GetOutput()
			changing = map[uint32]bool{}
			for _, p := range m.GetParts() {
				if c := p.GetToolCall(); c != nil {
					out.ToolCalls++
					effect := core.EffectKind(c.GetEffect())
					changing[c.GetNumber()] = effect.Valid() && effect.Changes()
				}
			}
		case *journalv1.Results:
			for _, r := range m.GetResults() {
				status := port.ToolStatus(r.GetStatus())
				if changing[r.GetNumber()] && (status == port.ToolOK || status == port.ToolReplayed) && !r.GetReused() {
					out.Changes++
				}
			}
		}
	}
	return out
}

// Flags implements engine.Run: what the journal says that the attempt has read. Of a journal that cannot be read nothing is known,
// and the store takes nothing away from the order.
func (h *held) Flags() runstate.Flags {
	var out runstate.Flags
	for _, e := range h.entries {
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			continue // as in Totals: the end of the run must not fail for it
		}
		if open, ok := body.(*journalv1.Open); ok {
			body = open.GetStart()
		}
		if m, ok := body.(interface {
			GetPrivateRead() bool
			GetHosts() []string
		}); ok {
			out = out.Join(runstate.Flags{PrivateRead: m.GetPrivateRead(), Hosts: m.GetHosts()})
		}
		if m, ok := body.(*journalv1.Move); ok && len(m.GetOpening()) > 0 { // what the host put in front may be private
			out = out.Join(runstate.Flags{PrivateRead: true})
		}
	}
	return out
}

// The rest of engine.Run belongs to a run that goes on, and this one does not.

// Left implements engine.Run.
func (h *held) Left() time.Duration { return 0 }

// SentBefore implements engine.Run. Nothing is known here of any command, so each counts as sent.
func (h *held) SentBefore(core.ToolKey) bool { return true }

// Earlier implements engine.Run. What is written here never waits for a person.
func (h *held) Earlier() runstate.EarlierChanges { return runstate.EarlierChanges{} }

// Turn implements engine.Run.
func (h *held) Turn() core.Turn { return 0 }

// Transcript implements engine.Run.
func (h *held) Transcript() []dialect.Block { return nil }

// Pieces implements engine.Run.
func (h *held) Pieces() *prompt.Pieces { return nil }

// Inject implements engine.Run.
func (h *held) Inject(dialect.Block) error { return errNoTurn }

// LastUsage implements engine.Run.
func (h *held) LastUsage() port.Usage { return port.Usage{} }

// LastStop implements engine.Run.
func (h *held) LastStop() dialect.StopReason { return 0 }

// Connection implements engine.Run.
func (h *held) Connection() port.ConnectionRef { return port.ConnectionRef{} }

// SwitchConnection implements engine.Run.
func (h *held) SwitchConnection(port.ConnectionRef) error { return errNoTurn }

// Approve implements engine.Run.
func (h *held) Approve(...core.Digest) {}

// Progress implements engine.Run.
func (h *held) Progress(uint16, []byte) {}
