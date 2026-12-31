package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
)

// This file is the engine's side of a run whose loop runs at a worker outside (FG8). The engine keeps what every run has:
// the plan and the row of a change, the limits, the journal, the end. engine/external decides what the loop does next.
//
// A call of such a loop is written as a turn of its own: an answer entry with the call and no count of tokens, because the
// model was asked elsewhere, and then its results. So whatever holds for the calls of the engine's own loop holds for it.
// Calls that wait at the same moment share one answer.
//
// Every start of the loop has an entry too, and before that entry every open call has its result. So an open call belongs to the
// last start in front of it.

var _ ExternalRequests = (*Engine)(nil)

// ExternalToolCall implements ExternalRequests.
func (e *Engine) ExternalToolCall(ctx context.Context, org core.OrgID, run core.RunID, in ExternalCall) (ExternalResult, error) {
	if in.Origin == port.OriginSandboxScript {
		return ExternalResult{}, notBuilt("tool calls of a script in the sandbox") // PROOF: taken back by the next commit
	}
	x, err := e.external(ctx, org, run)
	if err != nil {
		return ExternalResult{}, err
	}
	return e.h.External.ToolCall(ctx, x, in)
}

// MirrorSession implements ExternalRequests.
func (e *Engine) MirrorSession(ctx context.Context, org core.OrgID, run core.RunID, in ExternalBatch) (uint64, error) {
	x, err := e.external(ctx, org, run)
	if err != nil {
		return 0, err
	}
	return e.h.External.Mirror(ctx, x, in)
}

// EndExternalLoop implements ExternalRequests.
func (e *Engine) EndExternalLoop(ctx context.Context, org core.OrgID, run core.RunID, outcome ExternalOutcome) error {
	x, err := e.external(ctx, org, run)
	if err != nil {
		return err
	}
	return e.h.External.End(ctx, x, outcome)
}

// external finds the run that takes the requests of a loop.
func (e *Engine) external(ctx context.Context, org core.OrgID, run core.RunID) (*external, error) {
	s, a := e.actorOf(journal.Ref{Org: org, Run: run})
	if a == nil {
		return nil, e.notHere(ctx, org, run)
	}
	if !e.holdsShard(s) {
		return nil, ErrLost
	}
	x := a.served.Load()
	if x == nil {
		return nil, ErrNoLoop
	}
	return x, nil
}

// notHere says why a request of a loop finds no actor. The run's row names its shard: ErrNoLoop when the copy holds it, so
// that the request is sent again here, and ErrLost when another copy does. A run without a row, and a store that does not
// answer, are ErrNoLoop: neither says that another copy holds the run.
func (e *Engine) notHere(ctx context.Context, org core.OrgID, run core.RunID) error {
	var row runstate.RunRow
	err := bounded(e.d.RT, ctx, callFor, func(ctx context.Context) (err error) {
		row, err = e.d.State.Run(ctx, org, run)
		return err
	})
	switch {
	case errors.Is(err, runstate.ErrNotFound):
		return ErrNoLoop
	case err != nil:
		return fmt.Errorf("%w: the row of the run cannot be read", ErrNoLoop)
	}
	if s := e.shard(row.RunShard); s == nil || !e.holdsShard(s) {
		return ErrLost
	}
	return ErrNoLoop
}

// external is an actor whose loop runs outside. It keeps ids and numbers only, and all of them come from the journal: results,
// session entries and messages are read from there when somebody needs them.
type external struct {
	*actor
	known     map[string]bool            // the ids of the calls that have a result
	fresh     map[string]port.ToolResult // the results of the calls that ran last
	open      *answer                    // calls that have no result: those that run, or that another holder began
	lastID    string                     // of the last start
	over      bool                       // the journal shows that its loop is over
	gained    bool                       // a batch stands behind it
	batch     uint64
	uncovered map[string]bool // the calls that made a change which no batch covers
	silent    bool
	ends      []func(err error) // Afterwards
}

// newExternal reads what the journal says about the loop.
func newExternal(a *actor, entries []journal.Entry) (*external, error) {
	x := &external{actor: a, known: map[string]bool{}, uncovered: map[string]bool{}}
	if err := a.patiently("engine/prefix", func(ctx context.Context) (err error) {
		a.model, err = a.e.d.Defs.Model(ctx, a.conn)
		return err
	}); err != nil {
		return nil, err
	}
	var calls map[uint16]*journalv1.ToolCall
	err := eachBody(entries, func(at journal.Pos, body any) error {
		switch m := body.(type) {
		case *journalv1.LoopStart:
			x.started(at)
		case *journalv1.Answer:
			_, calls = answerOf(m)
			x.silent = len(calls) == 0
			x.over = x.over || x.silent
		case *journalv1.Results:
			for _, r := range m.GetResults() {
				c := calls[uint16(r.GetNumber())]
				x.has(c.GetProviderId(), core.EffectKind(c.GetEffect()), port.ToolStatus(r.GetStatus()))
			}
		case *journalv1.SdkEntries:
			x.mirrored(m)
		case *journalv1.Steer:
			x.silent = x.silent && !saysSomething(m)
		case *journalv1.Park:
			x.over = true
		}
		return nil
	})
	// A run that nobody took over had parked, or is new. A loop that still runs was told to stop, and the next start ends it. Only a
	// run that stayed here when its shard was kept told its loop nothing: the loop goes on, as after a takeover.
	x.over = x.over || a.taken == nil && !a.stayed
	return x, err
}

// eachBody decodes the entries one after another.
func eachBody(entries []journal.Entry, fn func(at journal.Pos, body any) error) error {
	for _, e := range entries {
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err == nil {
			err = fn(e.Pos, body)
		}
		if err != nil {
			return unavailable(fmt.Errorf("engine: entry %s: %w", e.Pos, err))
		}
	}
	return nil
}

// started notes the entry of a start.
func (x *external) started(at journal.Pos) {
	x.lastID, x.over, x.gained, x.silent = port.StartID(at.Epoch, at.Number), false, false, false
}

// mirrored notes a batch. The changes of its open calls stay uncovered.
func (x *external) mirrored(m *journalv1.SdkEntries) {
	x.batch, x.gained, x.silent = m.GetSequence(), true, false
	maps.DeleteFunc(x.uncovered, func(id string, _ bool) bool { return !slices.Contains(m.GetOpenCallIds(), id) })
}

// has notes the result of a call. One that tells of a change is not known to a session without it, also when an earlier attempt
// made the change: its row stands for one call only (FG58). The same holds for a change whose result is lost (FG33).
func (x *external) has(id string, effect core.EffectKind, status port.ToolStatus) {
	x.known[id] = true
	if questionChanged(effect, status, false) {
		x.uncovered[id] = true
	}
}

// drive lets the server of external loops run the run, and lets requests of the worker in for that time.
func (x *external) drive() (Verdict, error) {
	x.served.Store(x)
	defer x.served.Store(nil)
	return x.e.h.External.Run(x.halt.write, x)
}

// settled tells those who asked for it (Afterwards) what became of the run here. err is that of its end, and written says that an
// entry of the journal shows the end.
func (x *external) settled(err error, written bool) {
	switch {
	case errors.Is(err, ErrLost) || x.halt.lost():
		err = ErrLost
	case err != nil || !written:
		err = ErrNoLoop
	}
	for _, fn := range x.ends {
		fn(err)
	}
}

// Afterwards implements ExternalRun.
func (x *external) Afterwards(fn func(err error)) { x.ends = append(x.ends, fn) }

// LastStart implements ExternalRun.
func (x *external) LastStart() (id string, over bool) { return x.lastID, x.over || x.lastID == "" }

// NewStart implements ExternalRun.
func (x *external) NewStart(ctx context.Context) (port.ExternalStart, error) {
	in := port.ExternalStart{Conn: x.conn}
	left := x.e.c.Turns - int(x.loop.turn)
	if left <= 0 {
		return in, &ending{limit: LimitTurns}
	}
	in.MaxTurns = uint32(left)
	if err := x.leave(ctx); err != nil {
		return in, err
	}
	if err := x.recall(&in); err != nil {
		return in, err
	}
	if err := x.equip(&in); err != nil {
		return in, err
	}
	// The entry has the notices that no entry in front of it has. Whoever counts them, as the life cycle does with a failed
	// proof, reads the journal and must not find one twice.
	at, err := x.append(journal.KindLoopStart, &journalv1.LoopStart{Notices: noticesBody(x.injected)})
	if err != nil {
		return in, err
	}
	x.injected = nil
	x.started(at)
	in.ID, in.Sequence = x.lastID, x.batch
	return in, nil
}

// recall reads the session up to now, and writes the prompt of the next start: what the loop has to be told and the session does
// not hold.
func (x *external) recall(in *port.ExternalStart) error {
	entries, _, err := x.read()
	if err != nil {
		return err
	}
	var order, said [][]byte
	if err := eachBody(entries, func(_ journal.Pos, body any) error {
		switch m := body.(type) {
		case *journalv1.Open:
			if start := m.GetStart(); start != nil {
				if start.GetMemoryLate() {
					order = append(order, prompt.MemoryLate().Text)
				}
				order = append(order, textOf(start.GetOrderMessage(), start.GetOrderContent()))
			}
		case *journalv1.Steer:
			for _, s := range m.GetSignals() {
				switch uint8(s.GetKind()) {
				case journal.SignalSteer:
					said = append(said, textOf(s.GetText(), s.GetContent()))
				case journal.SignalFinishSmaller:
					if len(s.GetText()) > 0 {
						said = append(said, prompt.FinishSmaller(string(s.GetText())).Text)
					}
				}
			}
		case *journalv1.SdkEntries:
			in.Resume = append(in.Resume, m.GetEntries()...)
			if len(m.GetOpenCallIds()) == 0 { // otherwise a notice may stand behind a result that the session does not hold
				said = nil
			}
		case interface{ GetNotices() []*journalv1.Notice }: // an answer, its results or a start
			said = append(said, noticeTexts(m.GetNotices())...)
		}
		return nil
	}); err != nil {
		return err
	}
	said = append(said, noticeTexts(noticesBody(x.injected))...)
	switch {
	case len(in.Resume) == 0:
		said = append(order, said...)
	case len(said) == 0:
		said = [][]byte{[]byte(texts.Get("engine/loop_continues.txt"))}
	}
	in.Prompt = join(said)
	return nil
}

// equip adds the stable text of the manifest and the tools.
func (x *external) equip(in *port.ExternalStart) error {
	var parts port.StableParts
	var catalogue port.ToolCatalogue
	if err := x.patiently("engine/prefix", func(ctx context.Context) (err error) {
		if parts, err = x.e.d.Defs.Parts(ctx, x.rc.Manifest); err != nil {
			return err
		}
		catalogue, err = x.e.d.Tools.Catalogue(ctx, x.rc.Manifest)
		return err
	}); err != nil {
		return err
	}
	var system [][]byte
	for _, p := range parts.Parts {
		system = append(system, p.Text)
	}
	in.System = join(append(system, catalogue.Index, x.core))
	in.Tools = slices.Concat(catalogue.Core, catalogue.Deferred)
	if len(catalogue.Deferred) > 0 && catalogue.Search.Name != "" && catalogue.Run.Name != "" {
		in.Tools = append(slices.Clone(catalogue.Core), catalogue.Search, catalogue.Run) // the general pair (FG20)
	}
	return nil
}

// noticeTexts returns the texts of the notices of an entry.
func noticeTexts(notices []*journalv1.Notice) [][]byte {
	var out [][]byte
	for _, n := range notices {
		out = append(out, n.GetText())
	}
	return out
}

// withNotices puts notices behind a result, as they stand behind the results in the conversation of the engine's own loop.
func withNotices(r port.ToolResult, notices [][]byte) port.ToolResult {
	text := join(notices)
	switch {
	case len(text) == 0:
	case len(r.Content) > 0:
		r.Content = append(slices.Clip(r.Content), dialect.ContentPart{Kind: dialect.ContentText, Text: text})
	default:
		r.Body = join([][]byte{r.Body, text})
	}
	return r
}

// textOf is a message for a loop that takes text only.
func textOf(text []byte, parts []*journalv1.ContentPart) []byte {
	if len(parts) == 0 {
		return text
	}
	var out [][]byte
	for _, p := range partsOf(parts) {
		if p.Kind == dialect.ContentImage {
			p.Text = []byte(texts.Get("engine/session_image_missing.txt"))
		}
		out = append(out, p.Text)
	}
	return join(out)
}

// join puts texts one below the other, with an empty line between them.
func join(parts [][]byte) []byte {
	return bytes.Join(slices.DeleteFunc(parts, func(p []byte) bool { return len(p) == 0 }), []byte("\n\n"))
}

// Check implements ExternalRun. A notice about a limit that is near finds no way into a loop that runs, so none is given.
func (x *external) Check() error {
	if err := x.allowed(); err != nil {
		return err
	}
	_, err := x.limits(x.loop.turn)
	return err
}

// Calls implements ExternalRun.
func (x *external) Calls(ctx context.Context, calls []ExternalCall) (results map[string]port.ToolResult, more bool, err error) {
	x.fresh = map[string]port.ToolResult{}
	if an := x.open; an != nil {
		// They belong to the loop that runs. It waits for each of them and repeats them in any order, so they run whichever
		// comes first.
		x.loop.inTurn = true
		x.loop.emit(Event{Kind: EventTurnStart})
		if more, err = x.work(ctx, an); err != nil {
			return x.fresh, false, err
		}
	}
	an := &answer{author: x.author(), stop: dialect.StopToolCalls, begun: true}
	for _, c := range calls {
		if !x.known[c.ID] {
			an.parts = append(an.parts, dialect.AnswerPart{Kind: dialect.AnswerToolCall, CallID: c.ID, Tool: c.Tool, Arguments: c.Arguments})
		}
	}
	if len(an.parts) == 0 {
		return x.fresh, more, nil
	}
	x.loop.startTurn()
	x.asked = x.e.d.RT.Steady() // nobody asked a model here
	again, err := x.work(ctx, an)
	return x.fresh, more || again, err
}

func (x *external) author() dialect.Author {
	return dialect.Author{Family: x.model.Family, Model: x.model.Model}
}

// work runs the calls of an answer as the engine's own loop does. After an error the run ends or parks, and the calls that
// have no result stay open in the journal.
func (x *external) work(ctx context.Context, an *answer) (more bool, err error) {
	x.open = an
	more, err = x.loop.runCalls(ctx, an)
	x.loop.endTurn("", an.callIDs())
	x.endTimes()
	if err != nil {
		return false, err
	}
	x.open = nil
	if err := x.halt.err(); err != nil {
		return false, err
	}
	return more, x.e.h.Sandbox.EndOfTurn(ctx, x.actor)
}

// leave gives the open calls of a loop that is over a result, so that no later loop has them. None of them runs. Their
// rows were settled when the run was taken up (reconcile), except those that were left for their first keys (commands).
func (x *external) leave(ctx context.Context) error {
	an := x.open
	x.open = nil
	if an == nil {
		return nil
	}
	var results []callResult
	number := uint16(0)
	for _, p := range an.parts {
		if p.Kind != dialect.AnswerToolCall {
			continue
		}
		if number++; an.have[number] {
			continue
		}
		r := callResult{ToolCall: port.ToolCall{Number: number, ProviderID: p.CallID, Tool: p.Tool}, result: *aborted(nil), aborted: true, settled: true}
		if at := slices.IndexFunc(x.loop.earlier, func(row runstate.ChangeRow) bool {
			return row.Key.Run == x.ref.Run && row.Key.Turn == x.loop.turn && row.Key.Call == number
		}); at >= 0 {
			row := &x.loop.earlier[at]
			r.plan.Call, r.plan.Key = r.ToolCall, row.Key
			r.plan.Plan = port.ToolPlan{
				Tool: row.Tool, Target: row.Target, Effect: row.Effect, Scope: row.Scope, Digest: row.Digest, Sandbox: row.Sandbox,
				Money: row.Money,
			}
			r.settled = !slices.ContainsFunc(x.commands, func(c *runstate.ChangeRow) bool { return c.Key == row.Key })
		}
		results = append(results, r)
	}
	notices := x.takeInjected() // nobody reads these results, so the notices wait for the next ones or for a start
	err := x.results(ctx, an, results)
	x.injected = append(notices, x.injected...)
	return err
}

// keep notes the results that were written. The notices that were written with them go to the loop behind the last one.
func (x *external) keep(results []callResult, notices []message) {
	for i := range results {
		r := &results[i]
		x.has(r.ProviderID, r.plan.Plan.Effect, r.result.Status)
		if x.fresh != nil {
			result := r.result
			if i == len(results)-1 {
				result = withNotices(result, noticeTexts(noticesBody(notices)))
			}
			x.fresh[r.ProviderID] = result
		}
	}
}

// FirstResult implements ExternalRun. Only the last results are in memory; an older one is asked for again very seldom.
func (x *external) FirstResult(id string) (port.ToolResult, bool, error) {
	if r, ok := x.fresh[id]; ok || !x.known[id] {
		return r, ok, nil
	}
	entries, _, err := x.read()
	if err != nil {
		return port.ToolResult{}, false, err
	}
	var calls map[uint16]*journalv1.ToolCall
	var found *journalv1.CallResult
	var notices [][]byte // that stand behind it
	if err := eachBody(entries, func(_ journal.Pos, body any) error {
		switch m := body.(type) {
		case *journalv1.Answer:
			_, calls = answerOf(m)
		case *journalv1.Results:
			for i, r := range m.GetResults() {
				if found != nil || calls[uint16(r.GetNumber())].GetProviderId() != id {
					continue
				}
				if found = r; i == len(m.GetResults())-1 {
					notices = noticeTexts(m.GetNotices())
				}
			}
		}
		return nil
	}); err != nil || found == nil {
		return port.ToolResult{}, false, err
	}
	r, err := resultOf(found, x.get)
	return withNotices(r, notices), err == nil, err
}

// Mirrored implements ExternalRun.
func (x *external) Mirrored() uint64 { return x.batch }

// Mirror implements ExternalRun.
func (x *external) Mirror(sequence uint64, entries [][]byte, open []string) error {
	m := &journalv1.SdkEntries{Sequence: sequence, Entries: entries, OpenCallIds: open}
	if _, err := x.append(journal.KindSDK, m); err != nil {
		return err
	}
	x.mirrored(m)
	return nil
}

// Gained implements ExternalRun.
func (x *external) Gained() bool { return x.gained }

// Uncovered implements ExternalRun.
func (x *external) Uncovered() bool { return len(x.uncovered) > 0 }

// Steered implements ExternalRun.
func (x *external) Steered() bool {
	x.box.mu.Lock()
	defer x.box.mu.Unlock()
	return len(x.box.waiting) > 0
}

// Steer implements ExternalRun.
func (x *external) Steer(ctx context.Context) (bool, error) {
	messages, err := x.steer(ctx)
	if len(messages) > 0 {
		x.silent = false
	}
	return len(messages) > 0, err
}

// LastWords implements ExternalRun.
func (x *external) LastWords(ctx context.Context, text string) error {
	if err := x.leave(ctx); err != nil {
		return err
	}
	an := &answer{author: x.author(), stop: dialect.StopEnd, begun: true}
	if text != "" {
		an.parts = []dialect.AnswerPart{{Kind: dialect.AnswerText, Text: []byte(text)}}
	}
	x.loop.startTurn()
	x.asked = x.e.d.RT.Steady()
	err := x.record(ctx, an, nil)
	x.loop.endTurn("", nil)
	x.endTimes()
	x.silent = err == nil
	x.over = x.over || x.silent
	return err
}

// Silent implements ExternalRun.
func (x *external) Silent() bool { return x.silent }

// Finish implements ExternalRun. What the life cycle injects waits for the next start.
func (x *external) Finish(ctx context.Context) (Verdict, error) {
	if x.leaving() {
		return Lost, ErrLost // the next holder asks for the proof
	}
	verdict, err := x.proofStep(ctx)
	if err == nil && verdict == Continue {
		x.silent = false
	}
	return verdict, err
}

// ReachedLimit implements ExternalRun.
func (x *external) ReachedLimit(l Limit) error { return &ending{limit: l} }

// Wait implements ExternalRun.
func (x *external) Wait(d time.Duration, come func() bool) error {
	if err := x.wait(min(d, x.left()), come); err != nil {
		return err
	}
	if x.left() == 0 && !come() {
		return &ending{limit: LimitTime}
	}
	return nil
}

// Ring implements ExternalRun.
func (x *external) Ring() { x.bell.Put(nil) }
