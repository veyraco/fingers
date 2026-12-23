package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// ErrNoLoop means that no request of an external loop is taken for the run at this moment: it does not run here, it has
// ended or parked, or the copy is still reading its journal. The worker asks again, and gives its loop up when that lasts
// (docs/architecture/external-loop.md).
var ErrNoLoop = errors.New("engine: no external loop of this run is served here")

// ExternalRun is a run whose loop runs at a worker outside the engine, as its ExternalLoopServer sees it (FG8): the Run
// that ExternalLoopServer.Run gets has these methods too. The run's own task calls them, except Ring, inside that call.
//
// Their errors are those of the engine's own loop. ExternalLoopServer.Run returns them as they are, and the engine then
// parks or closes the run.
type ExternalRun interface {
	Run

	// Input returns what the loop is started with now: the texts of the manifest and the memory core, the tools of the run,
	// the turns that are left, every mirrored entry, and what the model has to be told next. For a new session that begins
	// with the order. For one that goes on it is what people and the engine said since the last mirrored batch; when nobody
	// said anything it is the order again.
	Input() (port.ExternalStart, error)
	// Started notes that a new loop runs with the last Input, or that one may run, when sure is false. Calls that another
	// holder left open then run only when they are asked for. What the engine had to say is not said again when it is sure
	// that the start carried it.
	Started(sure bool)
	// Check stands in front of a start of the loop and of its calls: the lease, a hand-over of the shard, an emergency
	// stop, the access of the person, and the limits of the run.
	Check() error
	// Calls runs calls that have no result yet, and returns the results by their ids. A call that another holder began goes
	// on, and runs first when its loop is still there. With an error the calls that got a result are still in the map. more
	// is false when every result asks for the end of the run.
	Calls(ctx context.Context, calls []ExternalCall) (results map[string]port.ToolResult, more bool, err error)
	// FirstResult returns the result that the call with this id got, also from another holder, and whether there is one. A
	// notice that the engine had for the model at that moment stands behind it, as in the map of Calls.
	FirstResult(id string) (r port.ToolResult, known bool, err error)

	// Mirrored returns the number of the last mirrored batch in the journal; 0 when there is none.
	Mirrored() uint64
	// Mirror writes the next batch. The session in it has everything that the loop was told up to now; a batch of which that
	// is not sure must not be written, because the journal has no place to say so.
	Mirror(sequence uint64, entries [][]byte) error
	// Uncovered reports whether a change was made that no mirrored batch covers. A loop that is started again from the
	// mirrored entries does not know of it and would make it a second time, and FG58 protects only another attempt.
	Uncovered() bool

	// TakenOver reports whether another copy left the run in progress, so that its loop may still run. The loop of any other
	// run was stopped.
	TakenOver() bool

	// Steered reports whether a message of a person waits.
	Steered() bool
	// Steer writes the messages that wait into the journal, and reports whether there were any. Input has them from then
	// on. It is called only while no loop runs: a loop that runs would never hear of them.
	Steer(ctx context.Context) (bool, error)

	// LastWords writes the last text of a loop that is done.
	LastWords(ctx context.Context, text string) error
	// Silent reports whether the journal ends with the last text of a loop, and nobody has looked yet whether the job is
	// done.
	Silent() bool
	// Finish asks for the proof that the job is done (Lifecycle.Finish). With Continue the loop goes on, and Input has what
	// the life cycle said.
	Finish(ctx context.Context) (Verdict, error)

	// ReachedLimit returns the error that ends the attempt because of a limit.
	ReachedLimit(l Limit) error
	// Wait waits for d, and shorter when come reports true after a Ring. It returns an error when the run was stopped, when
	// it goes to another copy, and when its time is used up.
	Wait(d time.Duration, come func() bool) error
	// Ring makes Wait look again. Any task may call it.
	Ring()
}

// ExternalToolCall hands a tool call of an external loop to its run (FG8, TL18). It returns when the call has its result.
// Without an answer the caller sends the same call again, here or to the next holder of the run, and gets the first
// result: ErrLost means that this copy does not hold the run, ErrNoLoop that nobody takes the call at this moment.
func (e *Engine) ExternalToolCall(ctx context.Context, org core.OrgID, run core.RunID, in ExternalCall) (ExternalResult, error) {
	if in.Origin == port.OriginSandboxScript {
		return ExternalResult{}, notBuilt("tool calls of a script in the sandbox") // docs/notes/proposal-FX-29-2.md
	}
	x, err := e.external(org, run)
	if err != nil {
		return ExternalResult{}, err
	}
	return e.h.External.ToolCall(ctx, x, in)
}

// MirrorSession hands a batch of session entries of an external loop to its run (FG8). It returns the highest number that
// is in the journal; its errors are those of ExternalToolCall.
func (e *Engine) MirrorSession(ctx context.Context, org core.OrgID, run core.RunID, sequence uint64, entries [][]byte, droppedBefore bool) (uint64, error) {
	x, err := e.external(org, run)
	if err != nil {
		return 0, err
	}
	return e.h.External.Mirror(ctx, x, sequence, entries, droppedBefore)
}

// EndExternalLoop tells the run that its loop is over (FG8). Its errors are those of ExternalToolCall.
func (e *Engine) EndExternalLoop(ctx context.Context, org core.OrgID, run core.RunID, outcome ExternalOutcome) error {
	x, err := e.external(org, run)
	if err != nil {
		return err
	}
	return e.h.External.End(ctx, x, outcome)
}

// external finds the run that takes the requests of a loop.
func (e *Engine) external(org core.OrgID, run core.RunID) (*external, error) {
	s := e.shard(core.ShardOf(run, e.c.Shards))
	if s == nil || !e.holdsShard(s) {
		return nil, ErrLost
	}
	e.mu.Lock()
	a := s.actors[journal.Ref{Org: org, Run: run}]
	e.mu.Unlock()
	if a == nil {
		return nil, ErrNoLoop
	}
	x := a.served.Load()
	if x == nil {
		return nil, ErrNoLoop
	}
	return x, nil
}

// external is an actor whose loop runs outside. It keeps ids and numbers only: results, session entries and messages are
// read from the journal when somebody needs them.
type external struct {
	*actor
	known     map[string]bool            // the ids of the calls that have a result
	fresh     map[string]port.ToolResult // the results of the calls that ran last
	open      *answer                    // calls that have no result: those that run, or that another holder began
	started   bool                       // this holder started a new loop, which does not know the calls of the one before
	batch     uint64
	uncovered bool
	silent    bool
	said      [][]byte // notices that a loop was given since the last mirrored batch
}

// newExternal reads what the journal says about the loop.
func newExternal(a *actor, entries []journal.Entry) (*external, error) {
	x := &external{actor: a, known: map[string]bool{}}
	if err := a.patiently("engine/prefix", func(ctx context.Context) (err error) {
		a.model, err = a.e.d.Defs.Model(ctx, a.conn)
		return err
	}); err != nil {
		return nil, err
	}
	var calls map[uint16]*journalv1.ToolCall
	return x, eachBody(entries, func(body any) error {
		switch m := body.(type) {
		case *journalv1.Answer:
			_, calls = answerOf(m)
			if x.silent = len(calls) == 0; !x.silent { // last words come after the batch that knows the notices
				x.said = append(x.said, noticeTexts(m.GetNotices())...)
			}
		case *journalv1.Results:
			for _, r := range m.GetResults() {
				c := calls[uint16(r.GetNumber())]
				x.known[c.GetProviderId()] = true
				x.uncovered = x.uncovered || uncovers(core.EffectKind(c.GetEffect()), port.ToolStatus(r.GetStatus()))
			}
			x.said = append(x.said, noticeTexts(m.GetNotices())...)
		case *journalv1.SdkEntries:
			x.batch, x.uncovered, x.silent, x.said = m.GetSequence(), false, false, nil
		case *journalv1.Steer:
			x.silent = false
		}
		return nil
	})
}

// eachBody decodes the entries one after another.
func eachBody(entries []journal.Entry, fn func(body any) error) error {
	for _, e := range entries {
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err == nil {
			err = fn(body)
		}
		if err != nil {
			return unavailable(fmt.Errorf("engine: entry %s: %w", e.Pos, err))
		}
	}
	return nil
}

// uncovers reports whether a result tells the loop of a change that a session without this result does not know. The result
// of an earlier attempt counts as well: its row stands for one call only (FG58).
func uncovers(effect core.EffectKind, status port.ToolStatus) bool {
	return madeChange(effect, status, false)
}

// drive lets the server of external loops run the run, and lets requests of the worker in for that time.
func (x *external) drive() (Verdict, error) {
	x.served.Store(x)
	defer x.served.Store(nil)
	return x.e.h.External.Run(x.halt.write, x)
}

// Input implements ExternalRun.
func (x *external) Input() (port.ExternalStart, error) {
	in := port.ExternalStart{Conn: x.conn}
	left := x.e.c.Turns - int(x.loop.turn)
	if left <= 0 {
		return in, &ending{limit: LimitTurns}
	}
	in.MaxTurns = uint32(left)
	entries, _, err := x.read()
	if err != nil {
		return in, err
	}
	var order, said [][]byte
	if err := eachBody(entries, func(body any) error {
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
				if uint8(s.GetKind()) == journal.SignalSteer {
					said = append(said, textOf(s.GetText(), s.GetContent()))
				}
			}
		case *journalv1.SdkEntries:
			in.Resume, said = append(in.Resume, m.GetEntries()...), nil
		}
		return nil
	}); err != nil {
		return in, err
	}
	said = append(said, x.said...)
	for _, n := range x.injected {
		said = append(said, n.block.Text)
	}
	if len(in.Resume) == 0 || len(said) == 0 {
		said = append(order, said...)
	}
	in.Prompt = join(said)

	var parts port.StableParts
	var catalogue port.ToolCatalogue
	if err := x.patiently("engine/prefix", func(ctx context.Context) (err error) {
		if parts, err = x.e.d.Defs.Parts(ctx, x.rc.Manifest); err != nil {
			return err
		}
		catalogue, err = x.e.d.Tools.Catalogue(ctx, x.rc.Manifest)
		return err
	}); err != nil {
		return in, err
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
	return in, nil
}

// Started implements ExternalRun. The next answer entry has the notices that went with the start: whoever counts them, as the
// life cycle does with a failed proof, reads the journal.
func (x *external) Started(sure bool) {
	x.started = true
	if !sure {
		return
	}
	for _, n := range x.takeInjected() {
		x.said = append(x.said, n.block.Text)
		x.unsaved = append(x.unsaved, n)
	}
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
		// A loop that still runs waits for each of its open calls and repeats them in any order, so they run whichever comes
		// first. A new loop may ask for one again under the same id.
		if !x.started || slices.ContainsFunc(an.waiting(), func(id string) bool {
			return slices.ContainsFunc(calls, func(c ExternalCall) bool { return c.ID == id })
		}) {
			x.loop.inTurn = true
			x.loop.emit(Event{Kind: EventTurnStart})
			if more, err = x.work(ctx, an); err != nil {
				return x.fresh, false, err
			}
		} else if err := x.leave(ctx); err != nil {
			return nil, false, err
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

// waiting returns the ids of the calls that have no result.
func (a *answer) waiting() []string {
	var out []string
	for i, id := range a.callIDs() {
		if !a.have[uint16(i+1)] {
			out = append(out, id)
		}
	}
	return out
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

// leave gives the calls of another holder that nobody asks for any more a result: the loop has ended, or was started again
// and does not know them. None of them runs: recovery settled those that were sent.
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
		r := callResult{ToolCall: port.ToolCall{Number: number, ProviderID: p.CallID, Tool: p.Tool}, result: *aborted(nil), aborted: true}
		if at := slices.IndexFunc(x.loop.earlier, func(row runstate.ChangeRow) bool {
			return row.Key.Run == x.ref.Run && row.Key.Turn == x.loop.turn && row.Key.Call == number
		}); at >= 0 {
			row := &x.loop.earlier[at]
			r.plan.Call, r.plan.Key, r.sent = r.ToolCall, row.Key, row.State != core.ChangePlanned
			r.plan.Plan = port.ToolPlan{Tool: row.Tool, Target: row.Target, Effect: row.Effect, Scope: row.Scope}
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
	said := noticeTexts(noticesBody(notices))
	x.said = append(x.said, said...)
	for i := range results {
		r := &results[i]
		x.known[r.ProviderID] = true
		if x.fresh != nil {
			result := r.result
			if i == len(results)-1 {
				result = withNotices(result, said)
			}
			x.fresh[r.ProviderID] = result
		}
		x.uncovered = x.uncovered || uncovers(r.plan.Plan.Effect, r.result.Status)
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
	if err := eachBody(entries, func(body any) error {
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
func (x *external) Mirror(sequence uint64, entries [][]byte) error {
	if _, err := x.append(journal.KindSDK, &journalv1.SdkEntries{Sequence: sequence, Entries: entries}); err != nil {
		return err
	}
	x.batch, x.uncovered, x.silent, x.said = sequence, false, false, nil
	return nil
}

// Uncovered implements ExternalRun.
func (x *external) Uncovered() bool { return x.uncovered }

// TakenOver implements ExternalRun.
func (x *external) TakenOver() bool { return x.taken != nil }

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
	return err
}

// Silent implements ExternalRun.
func (x *external) Silent() bool { return x.silent }

// Finish implements ExternalRun. What the life cycle injects waits for the next start.
func (x *external) Finish(ctx context.Context) (Verdict, error) {
	if x.leaving() {
		return Lost, ErrLost // the next holder asks for the proof
	}
	verdict, err := x.e.h.Lifecycle.Finish(ctx, x.actor)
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
