package engine

import (
	"context"
	"errors"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// This file is what ContextControl needs besides Run. It stands beside the contract until docs/notes/proposal-FX-27-1.md is
// ruled.

// ContextRun is what every Run that a ContextControl gets can do as well (FG26). The rules of Run hold.
type ContextRun interface {
	Run
	// History reads the conversation from the journal, with what a compaction has to know about it. After an error the
	// run parks or ends when the hook returns, whatever the hook answers.
	History() (History, error)
	// Model is the record of the model that the run asks now.
	Model() dialect.ModelRecord
	// Compacted writes the entry of a compaction. After an error the run parks or ends when the hook returns, except after
	// journal.ErrTooLarge: then nothing was written and the run goes on as it was.
	Compacted(m *journalv1.Compacted) error
	// Rebuild makes the pieces of the run anew from blocks of a History: after a compaction, or with shorter results. The
	// prefix and the memory core keep their bytes. After an error the run parks or ends when the hook returns.
	Rebuild(blocks []dialect.Block) error
	// Changes returns the change rows of the order, those of earlier attempts among them.
	Changes() ([]runstate.ChangeRow, error)
	// Ready waits, and then returns when the lease of the copy can be proved. A hook calls it before each model step of its
	// own (FG29). The error is ErrStopped or ErrLost, and then the hook does nothing more.
	Ready(after time.Duration) error
	// Note is a place for what the hook wants to know about the run at its next call. It is empty when the run comes to
	// this copy, and gone with it.
	Note() *any
}

// History is the conversation of a run as its journal has it (FG26, FG27).
type History struct {
	Blocks []dialect.Block
	Turns  []core.Turn // the turn of each block; what came before an answer belongs to the turn of that answer
	// Changing has the calls that changed something or may have. Their results must not be replaced by a note that asks to
	// run the call again.
	Changing map[CallName]bool
	// Compacted is the entry of the last compaction, nil before the first one.
	Compacted *journalv1.Compacted
	// Fresh says that no answer came since that compaction: another one would find nothing new.
	Fresh bool
	// Fixed is the size in bytes of what stands before the blocks: the prefix and the memory core.
	Fixed int
}

// CallName names a call within a run: providers give the ids of calls anew in each answer (FG22).
type CallName struct {
	Turn core.Turn
	ID   string // the provider's id
}

// ResultHook is a ContextControl that may shorten the result of a call (FG21, FG26). It is asked before the result is
// recorded, so the journal and the request have the same text.
type ResultHook interface {
	// Result returns the text for the model in place of result.Body. It is asked about calls that ran, one after another.
	Result(r Run, p toolcall.Planned, result port.ToolResult) (body []byte)
}

var _ ContextRun = (*actor)(nil)

// History implements ContextRun.
func (a *actor) History() (History, error) {
	p, err := a.conversation()
	if err != nil {
		a.broken = err
		return History{}, err
	}
	return History{
		Blocks: p.blocks, Turns: p.turns, Changing: p.changing, Compacted: p.compacted, Fresh: p.fresh,
		Fixed: len(a.prefix.Encoded.Bytes) + len(a.core),
	}, nil
}

// Rebuild implements ContextRun.
func (a *actor) Rebuild(blocks []dialect.Block) error {
	err := a.rebuild(blocks)
	if err != nil {
		a.broken = err
	}
	return err
}

// Model implements ContextRun.
func (a *actor) Model() dialect.ModelRecord { return a.model }

// Compacted implements ContextRun.
func (a *actor) Compacted(m *journalv1.Compacted) error {
	_, err := a.append(journal.KindCompacted, m)
	switch {
	case err == nil:
		a.loop.compactions++
	case !errors.Is(err, journal.ErrTooLarge):
		a.broken = err
	}
	return err
}

// Changes implements ContextRun.
func (a *actor) Changes() (rows []runstate.ChangeRow, err error) {
	err = a.state.try(a.halt.work, func(ctx context.Context) (err error) {
		rows, err = a.e.d.State.ChangesOfOrder(ctx, a.ref.Org, a.row.Order)
		return err
	})
	return rows, err
}

// Ready implements ContextRun.
func (a *actor) Ready(after time.Duration) error {
	if after > 0 {
		if err := a.halt.sleep(a.e.d.RT, after); err != nil {
			return err
		}
	}
	return a.proved()
}

// Note implements ContextRun.
func (a *actor) Note() *any { return &a.context }

// shorten lets the hook make the results of calls shorter. It changes the text only: what people saw stays as it was.
func (a *actor) shorten(results []callResult) {
	hook, ok := a.e.h.Context.(ResultHook)
	if !ok {
		return
	}
	for i := range results {
		if r := &results[i]; r.sent && !r.aborted && !r.reused && ran(r.result.Status) {
			if body := hook.Result(a, r.plan, r.result); len(r.result.Content) == 0 {
				r.result.Body = body
			}
		}
	}
}
