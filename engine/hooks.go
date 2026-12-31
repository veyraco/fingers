package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// This file holds what stands in for a hook that nobody gave (GR64). Each of them does the least that is right, and parks
// a run that needs more, with a note that names the missing part.

// errNoNotice is the answer to Inject for another block than a notice with a text.
var errNoNotice = errors.New("engine: only a notice with a text can be injected")

// withDefaults fills the hooks that are missing.
func (h Hooks) withDefaults(state func(Run) runstate.Store, random io.Reader) Hooks {
	if h.Lifecycle == nil {
		h.Lifecycle = plainLifecycle{state}
	}
	if h.Recovery == nil {
		h.Recovery = noRecovery{}
	}
	if h.Context == nil {
		h.Context = plainContext{random}
	}
	if h.Sandbox == nil {
		h.Sandbox = noSandbox{}
	}
	if h.External == nil {
		h.External = noExternal{}
	}
	if h.Calls == nil {
		h.Calls = noCallHook{}
	}
	return h
}

func notBuilt(part string) error { return fmt.Errorf("%w: %s", ErrNotBuilt, part) }

// plainLifecycle parks and closes runs. It has no proof step and starts no other attempt.
type plainLifecycle struct {
	state func(Run) runstate.Store
}

// Park implements Lifecycle: the entry first, then the row.
func (l plainLifecycle) Park(ctx context.Context, r Run, why core.ParkReason, due time.Time, note string) error {
	in := runstate.ParkInput{
		Org: r.Context().Org, Run: r.Context().Run, Order: r.Context().Order, Reason: why, OrderState: core.OrderParked, DueAt: due,
		Flags: r.Flags(), Earlier: r.Earlier(),
	}
	if why == core.ParkQuote { // as engine/lifecycle does it (RC80)
		in.OrderState = core.OrderNotReleased
	}
	if why != core.ParkJournalUnavailable && why != core.ParkNoProgress && why != core.ParkHandleUnavailable {
		at, err := appendBody(r, journal.KindPark, &journalv1.Park{
			Reason: uint32(why), DueAt: dueBody(due), Note: note, Earlier: in.Earlier.Texts(), EarlierCount: uint32(in.Earlier.Count),
		})
		if err != nil {
			return err
		}
		in.LastEpoch, in.LastNumber = at.Epoch, at.Number
	}
	return l.state(r).Park(ctx, r.Fence(), in)
}

// Settle implements Lifecycle. It settles nothing: the run is taken over as it is, and parks or ends once more.
func (plainLifecycle) Settle(context.Context, core.Fence, runstate.RunRow, []journal.Entry) (bool, error) {
	return false, nil
}

// Resume implements Lifecycle.
func (plainLifecycle) Resume(context.Context, Run) error { return nil }

// Finish implements Lifecycle. Nothing is done without a proof (FG12), and nobody can look for one here.
func (l plainLifecycle) Finish(ctx context.Context, r Run) (Verdict, error) {
	return Parked, l.Park(ctx, r, core.ParkAnswer, time.Time{}, "the proof step is not built")
}

// Fail implements Lifecycle.
func (l plainLifecycle) Fail(ctx context.Context, r Run, cause Cause) (Verdict, error) {
	outcome := core.OutcomeFailed
	switch cause.Kind {
	case CauseLimit:
		outcome = core.OutcomeLimit
	case CauseStop:
		outcome = core.OutcomeStopped
	}
	var limit runstate.LimitKind
	if cause.Kind == CauseLimit {
		limit = runstate.LimitKind(cause.Limit)
	}
	var at journal.Pos
	if !cause.Unread {
		var err error
		if at, err = appendBody(r, journal.KindClose, &journalv1.Close{Outcome: uint32(outcome), Totals: r.Totals(), Limit: uint32(limit)}); err != nil {
			return Ended, err
		}
	}
	_, err := l.state(r).EndRun(ctx, r.Fence(), runstate.EndInput{
		Org: r.Context().Org, Run: r.Context().Run, Order: r.Context().Order, Outcome: outcome, OrderState: core.OrderNotFinished,
		LastEpoch: at.Epoch, LastNumber: at.Number, Flags: r.Flags(), Limit: limit,
	})
	return Ended, err
}

// noRecovery parks every run that another copy was in the middle of: without recovery nobody knows what became of its
// changes.
type noRecovery struct{}

// Adopt implements Recovery.
func (noRecovery) Adopt(ctx context.Context, e *Engine, g runstate.ShardGrant, previous *runstate.Lease) error {
	rows, err := e.LeftOver(ctx, g.Shard)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := e.park(ctx, row, previous, core.ParkChangeUnknown, notBuilt("taking a run over").Error()); err != nil {
			return err
		}
	}
	return nil
}

// plainContext tries a model step again, and cannot shorten a conversation.
type plainContext struct{ random io.Reader }

// BeforeStep implements ContextControl.
func (plainContext) BeforeStep(context.Context, ContextRun) error { return nil }

// OnModelError implements ContextControl. It asks no model, so it meets no error of one.
func (c plainContext) OnModelError(_ context.Context, _ ContextRun, err error, try int) (time.Duration, bool, error) {
	if isTooLong(err) {
		return 0, true, nil
	}
	return Backoff(c.random, try), false, nil
}

// Result implements ContextControl. Every result stays as it is.
func (plainContext) Result(_ ContextRun, _ toolcall.Planned, r port.ToolResult) []byte { return r.Body }

// noSandbox stands for a copy without sandboxes. The engine asks for it before a call starts, see actor.before.
type noSandbox struct{}

// Exec implements SandboxSession.
func (noSandbox) Exec(context.Context, Run, port.ToolPlan, core.ToolKey) (port.ToolResult, error) {
	return port.ToolResult{}, notBuilt("the sandbox")
}

// Flags implements SandboxSession.
func (noSandbox) Flags(context.Context, Run, bool, []string) error { return nil }

// EndOfTurn implements SandboxSession.
func (noSandbox) EndOfTurn(context.Context, Run) error { return nil }

// Release implements SandboxSession. The files that the row names stay the files of the run.
func (noSandbox) Release(_ context.Context, r Run) (string, error) { return r.Row().CheckpointRef, nil }

// noExternal stands for a copy that serves no loop of a provider's SDK.
type noExternal struct{}

// Run implements ExternalLoopServer.
func (noExternal) Run(context.Context, ExternalRun) (Verdict, error) {
	return Parked, notBuilt("the loop of a provider's SDK")
}

// ToolCall implements ExternalLoopServer.
func (noExternal) ToolCall(context.Context, ExternalRun, ExternalCall) (ExternalResult, error) {
	return ExternalResult{Stop: true}, notBuilt("the loop of a provider's SDK")
}

// Mirror implements ExternalLoopServer.
func (noExternal) Mirror(context.Context, ExternalRun, ExternalBatch) (uint64, error) {
	return 0, notBuilt("the loop of a provider's SDK")
}

// End implements ExternalLoopServer.
func (noExternal) End(context.Context, ExternalRun, ExternalOutcome) error {
	return notBuilt("the loop of a provider's SDK")
}

// noCallHook lets every call run.
type noCallHook struct{}

// Before implements CallHook.
func (noCallHook) Before(context.Context, Run, toolcall.Planned) (*Refusal, error) { return nil, nil }

// After implements CallHook.
func (noCallHook) After(_ context.Context, _ Run, _ toolcall.Planned, r port.ToolResult) (port.ToolResult, error) {
	return r, nil
}

func appendBody(r Run, kind journal.Kind, m proto.Message) (journal.Pos, error) {
	plain, err := journal.EncodeBody(kind, m)
	if err != nil {
		return journal.Pos{}, err
	}
	return r.Append(kind, plain)
}

// toldLimits reports which limit a notice of the journal told about, so that a run that goes on tells it once.
func toldLimits(notices []string, percent int) map[prompt.Limit]bool {
	told := map[prompt.Limit]bool{}
	for _, l := range [...]prompt.Limit{prompt.TurnLimit, prompt.TimeLimit, prompt.TokenLimit, prompt.BudgetLimit} {
		told[l] = slices.Contains(notices, string(prompt.LimitNotice(l, percent).Text))
	}
	return told
}

// noticeKind finds the kind of a notice by its text: a hook hands over a block, and only the texts say what it is.
func noticeKind(text []byte) journalv1.NoticeKind {
	switch string(text) {
	case string(prompt.SandboxReplaced().Text):
		return journalv1.NoticeKind_NOTICE_KIND_SANDBOX_REPLACED
	case string(prompt.MemoryLate().Text):
		return journalv1.NoticeKind_NOTICE_KIND_MEMORY_LATE
	case texts.Get("engine/sub_job_ended.txt"):
		return journalv1.NoticeKind_NOTICE_KIND_SUB_JOB_ENDED
	}
	// The notice about a failed proof names the missing points behind its first line (FG12).
	if first, _, _ := strings.Cut(texts.Get("engine/proof_missing.txt"), "\n"); strings.HasPrefix(string(text), first) {
		return journalv1.NoticeKind_NOTICE_KIND_PROOF_MISSING
	}
	return journalv1.NoticeKind_NOTICE_KIND_OTHER
}
