package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/toolcall"
)

// earlier puts the conversation before a prompt in front of the job that answers it. The engine knows only the order of a job
// and what came after it, so this stands around the control of the context and shows it one longer history.
//
// The rules:
//
//   - The carried blocks have the turn 0, and the job begins with turn 1. So a compaction can replace them without a word of
//     the job, and its entry says so (through turn 0).
//   - From the first compaction on they are gone: the summary has them. Until then they stand in front of every rebuild.
//   - Every carried call counts as one that changed something. Nobody knows any more whether it did, and a note that asks to
//     run it again could make a change a second time.
//
// It belongs to one job, and only the task of its run calls it.
type earlier struct {
	engine.ContextControl
	carried []dialect.Block
	placed  bool // the request has the carried blocks
	// giveUp, when it is set, ends the tries of a model call that failed earlier than the engine would.
	giveUp func(err error, try int, wait time.Duration) bool
	// compacted hears of a compaction once the journal has it.
	compacted func(*journalv1.Compacted)
	// asked is called after every call of the control that may have asked a model for a summary. halt says that the run may ask no
	// model any more, and that its stop is on the way.
	asked func() (halt bool)
	// near, when it is set, names the limits of the person that the run came close to. The model is told each of them once in a
	// job, in front of the request (FG45).
	near func() []prompt.Limit
	told map[prompt.Limit]bool
}

// tell adds the notices about limits of the person that are close.
func (c *earlier) tell(r engine.ContextRun) error {
	if c.near == nil {
		return nil
	}
	for _, limit := range c.near() {
		if c.told[limit] {
			continue
		}
		if c.told == nil {
			c.told = map[prompt.Limit]bool{}
		}
		c.told[limit] = true
		if err := r.Inject(prompt.LimitNotice(limit, noticeAt)); err != nil {
			return err
		}
	}
	return nil
}

// stopWait is how long a run waits for the stop that its own program sent. It comes at once.
const stopWait = 10 * time.Second

// errNoStop means that the stop did not come. The run ends with it, and asks no model.
var errNoStop = errors.New("a limit of the caller is reached")

// halted closes what the control did, and ends the run when a summary reached a limit of the caller: before the next answer,
// which would cost more. The summary is kept, because it is paid.
func (c *earlier) halted(r engine.ContextRun) error {
	if c.asked == nil || !c.asked() {
		return nil
	}
	if err := r.Ready(stopWait); err != nil {
		return err
	}
	return errNoStop
}

// BeforeStep implements engine.ContextControl.
func (c *earlier) BeforeStep(ctx context.Context, r engine.ContextRun) error {
	run := earlierRun{r, c}
	if !c.placed {
		c.placed = true
		if len(c.carried) > 0 {
			h, err := run.History()
			if err != nil {
				return err
			}
			if err := r.Rebuild(h.Blocks); err != nil {
				return err
			}
		}
	}
	err := c.ContextControl.BeforeStep(ctx, run)
	if halt := c.halted(r); halt != nil {
		return halt
	}
	if err != nil {
		return err
	}
	return c.tell(r)
}

// OnModelError implements engine.ContextControl.
func (c *earlier) OnModelError(ctx context.Context, r engine.ContextRun, err error, try int) (time.Duration, bool, error) {
	wait, giveUp, met := c.ContextControl.OnModelError(ctx, earlierRun{r, c}, err, try)
	if c.halted(r) != nil {
		return 0, false, nil // the engine finds the stop in front of the next try
	}
	// A summary that failed in passing is no error that parks the run: the tries still end here.
	if _, passed := errors.AsType[engine.SummaryPassed](met); !giveUp && (met == nil || passed) && c.giveUp != nil {
		giveUp = c.giveUp(err, try, wait)
		if c.halted(r) != nil { // the try that failed brought the run to a limit
			return 0, false, nil
		}
	}
	return wait, giveUp, met
}

// Result implements engine.ContextControl.
func (c *earlier) Result(r engine.ContextRun, p toolcall.Planned, result port.ToolResult) []byte {
	return c.ContextControl.Result(earlierRun{r, c}, p, result)
}

// earlierRun is the run with its longer history.
type earlierRun struct {
	engine.ContextRun
	c *earlier
}

// History implements engine.ContextRun.
func (r earlierRun) History() (engine.History, error) {
	h, err := r.ContextRun.History()
	if err != nil || h.Compacted != nil || len(r.c.carried) == 0 {
		return h, err
	}
	h.Blocks = slices.Concat(r.c.carried, h.Blocks)
	h.Turns = append(make([]core.Turn, len(r.c.carried)), h.Turns...)
	changing := maps.Clone(h.Changing)
	if changing == nil {
		changing = map[engine.CallName]bool{}
	}
	for _, b := range r.c.carried {
		for _, result := range b.Results {
			changing[engine.CallName{ID: result.CallID}] = true
		}
	}
	h.Changing = changing
	return h, nil
}

// Compacted implements engine.ContextRun.
func (r earlierRun) Compacted(m *journalv1.Compacted) error {
	err := r.ContextRun.Compacted(m)
	if err == nil && r.c.compacted != nil {
		r.c.compacted(m)
	}
	return err
}
