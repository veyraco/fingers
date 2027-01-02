package engine

import (
	"context"
	"errors"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine/script"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/toolcall"
)

// lostResults is what the model is told about the changes of one call of script__run whose results are lost and about which
// a person said that the run goes on (actor.settleQuestion). It is empty when there is none.
func (a *actor) lostResults(turn core.Turn, parent uint16) (told string) {
	for _, l := range a.lostTold {
		if l.turn == turn && l.parent == parent {
			told += "\n" + lostText(l.tool)
		}
	}
	return told
}

// What one journal entry of a script's calls holds at most.
const scriptEntryBytes = 512 << 10

// script is toolcall.Deps.Script: it runs one call of script__run. It is asked on the task of the run, which alone writes
// the journal.
//
// Invariants: every question is a tool call of the run, planned, checked and run by toolcall as a call of the model is, with
// no script of its own (scriptHost.check). Its journal entry stands before a change goes out, with the values that the script
// started with. A call of script__run whose journal already has questions is replayed: a question with a result gets that
// result and runs no more, so no change is made twice (engine/script, replay.go). A question that needs a yes parks the run,
// as a call of the model does, and the yes counts for that question alone.
//
// One script is not replayed: one of whose changes the result is lost. Its code cannot know that the change was made, and a
// call that it repeats would make it again (FG33). The model is told and decides.
func (a *actor) script(ctx context.Context, p toolcall.Planned) (port.ToolResult, error) {
	b := a.loop.running.Load()
	if b == nil {
		return *errorResult(texts.Get("engine/script_not_started.txt")), nil
	}
	req, err := script.Parse(p.Plan.Canonical)
	if err != nil {
		return *errorResult(err.Error()), nil
	}
	turn, parent := a.loop.turn, p.Key.Call
	if told := a.lostResults(turn, parent); told != "" {
		return *errorResult(texts.Get("engine/script_interrupted.txt") + told), nil
	}
	before, err := a.scriptPast(turn, parent)
	if err != nil {
		return port.ToolResult{}, err
	}
	h := &scriptHost{
		a: a, b: b, req: req, turn: turn, parent: parent, sent: map[uint16]bool{},
		start: before.start, used: before.used, journaled: before.journaled,
	}
	if len(before.questions) == 0 {
		h.start = script.NewStart(a.e.d.RT.Now(), p.Key)
	}
	h.deps = a.loop.tools.Nested()
	h.deps.Tools = &scriptGateway{ToolGateway: a.e.d.Tools, h: h}
	h.deps.Check, h.deps.Start, h.deps.WriteAnswer = h.check, h.starting, h.write
	h.begun = a.e.d.RT.Steady()
	result, err := script.Run(ctx, a.e.d.RT, a.e.d.Scripts, a.rc, script.Call{
		Key: p.Key, Request: req, Start: h.start, Past: before.questions, Next: before.next,
	}, h)
	if err != nil {
		return port.ToolResult{}, err
	}
	// The hook stands around the call of script__run as around every call that ran (CallHook).
	result, _, err = a.loop.outcome(p, -1, a.e.d.RT.Steady()-h.begun, toolAnswer{result: result}, true)
	return result, err
}

// Waiter implements script.Asker: the runner is awaited as a tool is, so that a stop and a loss end the wait.
func (h *scriptHost) Waiter() (core.Queue, bool) { return h.b.waiter() }

// Guard implements script.Asker.
func (h *scriptHost) Guard(fn func() error) error { return h.a.loop.guarded(fn) }

// Deadline implements script.Asker.
func (h *scriptHost) Deadline() time.Duration { return h.begun + script.Wall - h.used + h.paused }

// Diverged implements script.Asker.
func (h *scriptHost) Diverged() { h.a.e.count(func(s *Stats) { s.ScriptsDiverged++ }) }

// elapsed is the wall time that the script has used over all its runs, without what it waited for a yes.
func (h *scriptHost) elapsed() uint64 {
	return millis(h.used + h.a.e.d.RT.Steady() - h.begun - h.paused)
}

// scriptPast is what the journal holds of the script of one call.
type scriptPast struct {
	questions []script.Past                 // in their order
	journaled map[uint16]journal.ScriptCall // by number: what the latest entry of a question says of its plan
	start     script.Start
	used      time.Duration // the wall time that it had used
	next      int           // the first number of a question that no script of the turn has
}

// scriptPast reads what the scripts of a turn asked, and what the one of the call parent was answered. A question stands in
// one entry and its results in later ones; the last result of a question counts. A result that the engine wrote itself for
// a call that was not sent is none.
func (a *actor) scriptPast(turn core.Turn, parent uint16) (out scriptPast, err error) {
	out.next = script.FirstNumber
	entries, _, err := a.read()
	if err != nil {
		return out, err
	}
	out.journaled = map[uint16]journal.ScriptCall{}
	at := map[uint32]int{} // the place of a question of parent, by its number
	for _, e := range entries {
		if e.Kind != journal.KindScriptCalls {
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return out, err
		}
		m, ok := body.(*journalv1.ScriptCalls)
		if !ok || m.GetTurn() != uint32(turn) {
			continue
		}
		for _, c := range m.GetCalls() {
			call := c.GetCall()
			out.next = max(out.next, int(call.GetNumber())+1)
			if m.GetParent() != uint32(parent) {
				continue
			}
			if _, err := journal.OriginOf(c); err != nil {
				return out, err
			}
			out.journaled[uint16(call.GetNumber())] = journal.ScriptCall{
				Effect: core.EffectKind(call.GetEffect()), Counted: core.Money(call.GetCounted()),
			}
			if _, known := at[call.GetNumber()]; known {
				continue // a second entry of the question: the same question, with what its plan said later
			}
			at[call.GetNumber()] = len(out.questions)
			out.questions = append(out.questions, script.Past{
				Number: uint16(call.GetNumber()), ExternalID: c.GetExternalId(), Tool: call.GetTool(),
				Arguments: call.GetArguments(), ArgumentsError: call.GetArgumentsError(),
			})
		}
		if m.GetParent() != uint32(parent) {
			continue
		}
		out.used = max(out.used, time.Duration(m.GetElapsedMs())*time.Millisecond)
		if m.GetStartLocale() != "" {
			out.start = script.Start{
				NowMS: m.GetStartNowMs(), Seed: m.GetStartSeed(), Locale: m.GetStartLocale(), TimeZone: m.GetStartTimeZone(),
			}
		}
		for _, r := range m.GetResults() {
			i, known := at[r.GetNumber()]
			if !known || r.GetAborted() {
				continue
			}
			result, err := resultOf(r, a.get)
			if err != nil {
				return out, unavailable(err)
			}
			// The flags of the run hold what the script had read (FG51): the result of a replay is marked with all of them, which
			// can only be more than what the script read.
			flags := a.flags()
			result.Private, result.Hosts = flags.PrivateRead, flags.Hosts
			out.questions[i].Result = &result
		}
	}
	return out, nil
}

// scriptHost is the engine's side of one script: it implements script.Asker.
type scriptHost struct {
	a      *actor
	b      *batch // of the answer that called script__run
	deps   *toolcall.Deps
	req    script.Request
	turn   core.Turn
	parent uint16

	start     script.Start
	used      time.Duration                 // the wall time that the script had used before this run of it
	begun     time.Duration                 // this run of it, on the steady clock
	paused    time.Duration                 // of that, what it waited for a yes
	journaled map[uint16]journal.ScriptCall // the questions whose entry stands already, and what it says of their plan

	calls []port.ToolCall    // of the step on its way
	keyed []toolcall.Planned // those of them that were planned
	sent  map[uint16]bool    // the changing calls that may have reached their tool
}

// Ask implements script.Asker.
//
// A question that needs a yes is asked for as a call of the model is (actor.approve): the run keeps its place for a while and
// then parks. With the yes the calls of the step that have no result run.
//
// Invariant: a refused row closes its key for good. When the run goes on later (a park, or a journal that cannot be written),
// the row of a change that was not sent therefore stays planned, and the replay runs it under the same key (settleQuestion).
// Where the run ends instead, the row is refused.
func (h *scriptHost) Ask(ctx context.Context, calls []port.ToolCall) ([]port.ToolResult, error) {
	a := h.a
	near, err := a.limits(h.turn - 1)
	if err != nil {
		return nil, err
	}
	a.injected = append(a.injected, near...)
	results := make([]port.ToolResult, len(calls))
	place := make(map[uint16]int, len(calls))
	for i, c := range calls {
		place[c.Number] = i
	}
	for todo := calls; ; {
		h.calls, h.keyed = todo, nil
		out, err := h.deps.Run(ctx, a.rc, a.fence, h.turn, todo, a.loop.earlier)
		if errors.Is(err, ErrLost) || a.halt.lost() || err == nil && out.Verdict == toolcall.Fenced {
			return nil, ErrLost
		}
		have := map[uint16]bool{}
		for _, r := range out.Results {
			have[r.Call.Number] = true
			results[place[r.Call.Number]] = r.Result
		}
		if written := a.recordScript(ctx, h.turn, h.parent, out.Results, h.sent, false, h.elapsed()); written != nil {
			return nil, written
		}
		if err == nil && out.Verdict == toolcall.Continue {
			return results, nil
		}
		if err == nil && out.Verdict == toolcall.NeedApproval {
			if err = h.approve(ctx, todo[out.At], out); err == nil {
				todo = slices.DeleteFunc(slices.Clone(todo), func(c port.ToolCall) bool { return have[c.Number] })
				continue
			}
		}
		at := uint16(0) // the call whose end is not known stays as toolcall left it
		if err == nil && out.Verdict == toolcall.UnknownChange {
			at = todo[out.At].Number
		}
		end, onPurpose := errors.AsType[*ending](err)
		later := at != 0 || onPurpose && end.park != 0 || errors.Is(err, errJournal)
		if settled := h.settle(have, at, later); settled != nil {
			return nil, settled
		}
		switch {
		case err != nil:
			return nil, err
		case out.Verdict == toolcall.UnknownChange:
			return nil, parks(core.ParkChangeUnknown, "nobody can say whether the change by "+todo[out.At].Tool+" was made")
		case out.Verdict == toolcall.Stopped:
			return nil, ErrStopped
		}
		return nil, errors.New("engine: an unknown verdict: " + out.Verdict.String())
	}
}

// approve waits for the yes to the question asks. The time that it waits is not of the wall time of the script.
func (h *scriptHost) approve(ctx context.Context, asks port.ToolCall, out toolcall.Outcome) error {
	a := h.a
	i := slices.IndexFunc(h.keyed, func(k toolcall.Planned) bool { return k.Call.Number == asks.Number })
	if i < 0 {
		return errors.New("engine: a question waits for a yes and was not planned: " + asks.Tool)
	}
	waiting := h.keyed[i]
	waiting.Plan.Approval = out.Need // a rule of the engine can have added a person to what the plan says (U18)
	begun := a.e.d.RT.Steady()
	err := a.approve(ctx, waiting, out.Earlier, out.Payment)
	h.paused += a.e.d.RT.Steady() - begun
	switch {
	case a.halt.stopped():
		return ErrStopped
	case err != nil:
		return err
	}
	a.loop.tools.Approve(waiting.Plan.Digest) // the questions share the yeses of the run (toolcall.Deps.Nested)
	return nil
}

// settle writes what became of the changing calls that were planned and have no result. A call that was not sent is refused,
// unless the run goes on later: then its row stays planned, for the replay.
func (h *scriptHost) settle(have map[uint16]bool, at uint16, later bool) error {
	for _, p := range h.keyed {
		number := p.Call.Number
		if have[number] || number == at || !p.Plan.Effect.Changes() || later && !h.sent[number] {
			continue
		}
		if _, _, err := h.a.settleCall(p.Plan.Tool, p.Plan.Scope, p.Key, p.Plan.Sandbox, h.sent[number]); err != nil {
			return err
		}
	}
	return nil
}

// check is toolcall.Deps.Check for a question: what the script may not ask at all, and then what every call of the run is
// asked.
func (h *scriptHost) check(_ context.Context, p toolcall.Planned) (string, bool, error) {
	switch {
	case h.a.e.d.RT.Steady() > h.Deadline():
		return texts.Get("engine/script_wall_time.txt"), false, nil
	case p.Plan.Sandbox:
		return texts.Get("engine/script_no_sandbox.txt"), false, nil
	case p.Plan.Script:
		return texts.Get("engine/script_no_nesting.txt"), false, nil
	case !h.req.Allows(p.Plan.Tool):
		return texts.Get("engine/script_tool_not_named.txt"), false, nil
	}
	return h.hooked(p)
}

// hooked asks of a call of a script what is asked of every call of the run.
func (h *scriptHost) hooked(p toolcall.Planned) (string, bool, error) {
	l := &h.a.loop
	refused, err := h.a.before(l.halt.work, p)
	switch why := l.halt.why(); {
	case why == byLoss:
		return "", false, ErrLost
	case why == byStop:
		return "", false, nil // the stop wins (GR664)
	case errors.Is(err, ErrLost), isEnding(err):
		return "", false, err
	case err != nil:
		refused = &Refusal{Text: err.Error()}
	case refused == nil:
		return "", false, nil
	}
	text := refused.Text
	if text == "" {
		text = texts.Get("loop/blocked.txt")
	}
	if refused.Declined {
		return text, false, toolcall.ErrDeclined
	}
	return text, false, nil
}

// starting is toolcall.Deps.Start for a question.
func (h *scriptHost) starting(_ context.Context, p toolcall.Planned) error {
	if err := h.a.granted(); err != nil {
		return err
	}
	if p.Plan.Effect.Changes() {
		h.sent[p.Call.Number] = true
	}
	return nil
}

// write is journal write 1 of the questions of a step: every question that has no entry yet, also one that failed in
// planning, and every one that its plan has outgrown (journal.ScriptCall.Outgrown). Every entry has the start values of the script and the wall time that it has used.
func (h *scriptHost) write(_ context.Context, keyed []toolcall.Planned) error {
	h.keyed = keyed
	next := func() *journalv1.ScriptCalls {
		return &journalv1.ScriptCalls{
			Turn: uint32(h.turn), Parent: uint32(h.parent), StartNowMs: h.start.NowMS, StartSeed: h.start.Seed,
			StartLocale: h.start.Locale, StartTimeZone: h.start.TimeZone, ElapsedMs: h.elapsed(),
		}
	}
	entry, size := next(), 0
	for _, c := range h.calls {
		var said journal.ScriptCall // of its plan; zero for one that failed in planning
		for i := range keyed {
			if k := &keyed[i]; k.Call.Number == c.Number {
				said.Effect, said.Counted = k.Plan.Effect, k.Plan.Counted
			}
		}
		// A question of an earlier run of the script that is planned now as more than its entry says gets a second entry, so
		// that the next holder counts the change and no command is run again by what the first entry said.
		if was, stands := h.journaled[c.Number]; stands && !was.Outgrown(said) {
			continue
		}
		h.journaled[c.Number] = said
		h.a.entered[c.Number] = core.Digest{}
		body := &journalv1.ToolCall{Number: uint32(c.Number)}
		body.Tool, body.Arguments, body.ArgumentsError = script.Kept(c.Tool, c.Arguments)
		for i := range keyed {
			if k := &keyed[i]; k.Call.Number == c.Number {
				body.Key, body.Digest = k.Key.String(), k.Plan.Digest[:]
				h.a.entered[c.Number] = k.Plan.Digest
				body.Effect, body.Scope, body.Target = uint32(k.Plan.Effect), uint32(k.Plan.Scope), k.Plan.Target
				body.Counted = uint32(k.Plan.Counted)
				if k.Plan.Tool != body.Tool {
					body.PlannedTool = k.Plan.Tool
				}
			}
		}
		one := &journalv1.ScriptCall{ExternalId: c.ExternalID, Call: body, Origin: uint32(c.Origin)}
		if n := proto.Size(one); size+n > scriptEntryBytes && len(entry.Calls) > 0 {
			if _, err := h.a.append(journal.KindScriptCalls, entry); err != nil {
				return err
			}
			entry, size = next(), 0
		}
		entry.Calls = append(entry.Calls, one)
		size += proto.Size(one)
	}
	_, err := h.a.append(journal.KindScriptCalls, entry)
	return err
}

// recordScript writes the results of questions of the script of the call parent, and notes what they say about the run.
// Each has its own entry, so that a large one moves into an object as a result of the model's calls does. sent holds the
// changing calls that may have reached their tool. counted says that the changes of these results are in the totals already.
// elapsed is the wall time that the script has used, or 0 when the writer does not run it.
func (a *actor) recordScript(
	ctx context.Context, turn core.Turn, parent uint16, results []toolcall.Result, sent map[uint16]bool, counted bool,
	elapsed uint64,
) error {
	flagged := false
	for _, res := range results {
		r := &callResult{ToolCall: res.Call, result: res.Result, reused: res.Reused, sent: sent[res.Call.Number]}
		r.plan = res.Planned
		var err error
		if r.result.Content, err = a.keepImages(r.result.Content); err != nil {
			return err
		}
		if order := r.result.WaitFor; !order.IsZero() {
			a.awaits = append(a.awaits, order)
		}
		entry := &journalv1.ScriptCalls{Turn: uint32(turn), Parent: uint32(parent), ElapsedMs: elapsed}
		fresh := a.flag(r.result)
		if flagged = flagged || fresh; fresh {
			f := a.flags()
			entry.PrivateRead, entry.Hosts = f.PrivateRead, f.Hosts
		}
		if err := a.keepScriptResult(entry, resultBody(r)); err != nil {
			return err
		}
		a.callRecord(r)
		if begun := a.begun[parent]; begun[res.Call.Number] == res.Plan.Digest {
			delete(begun, res.Call.Number) // it ran here, and its yes was used with it
		}
		if err := a.answered(ctx, r); err != nil { // a row left planned for the replay has been looked after (settleQuestion)
			return err
		}
		if !counted && questionChanged(r.plan.Plan.Effect, r.result.Status, r.reused) {
			a.totals.Changes++
		}
		if r.sent && r.plan.Plan.Effect.Changes() {
			did := "Done"
			if r.result.Status == port.ToolError {
				did = "Failed"
			}
			a.update(r.plan, port.UpdateResult, did)
		}
	}
	if len(results) > 0 {
		if err := a.further(); err != nil {
			return err
		}
	}
	if flagged {
		f := a.flags()
		return a.e.h.Sandbox.Flags(ctx, a, f.PrivateRead, f.Hosts)
	}
	return nil
}

// keepScriptResult writes one result of a question.
func (a *actor) keepScriptResult(entry *journalv1.ScriptCalls, result *journalv1.CallResult) error {
	if err := a.writeReplaced(); err != nil { // in front of the sealing, which binds the position of the entry
		return err
	}
	holder := &journalv1.Results{Turn: entry.Turn, Results: []*journalv1.CallResult{result}}
	entry.Results = holder.Results
	for {
		plain, err := journal.EncodeBody(journal.KindScriptCalls, entry)
		if err != nil {
			return err
		}
		body, err := a.seal(journal.KindScriptCalls, plain)
		if errors.Is(err, journal.ErrTooLarge) {
			if err := a.moveLargest(holder); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		_, err = a.write(journal.KindScriptCalls, body)
		return err
	}
}

// scriptGateway is the gateway of the run's tools with the loop around each question of a script, as gateway is for the
// calls of an answer.
type scriptGateway struct {
	port.ToolGateway
	h      *scriptHost
	limits map[string]port.ToolLimit // set while the calls are planned, read while they run
}

// Catalogue implements port.ToolGateway.
func (g *scriptGateway) Catalogue(ctx context.Context, m port.ManifestRef) (port.ToolCatalogue, error) {
	catalogue, err := g.ToolGateway.Catalogue(ctx, m)
	if err == nil {
		g.limits = catalogue.Limits
	}
	return catalogue, err
}

// Execute implements port.ToolGateway.
func (g *scriptGateway) Execute(_ context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (r port.ToolResult, err error) {
	l := &g.h.a.loop
	planned := toolcall.Planned{Call: port.ToolCall{Number: key.Call, Tool: p.Tool}, Plan: p, Key: key}
	// The hook gets the whole question, as Before did: its arguments, its origin and its id.
	if i := slices.IndexFunc(g.h.keyed, func(k toolcall.Planned) bool { return k.Call.Number == key.Call }); i >= 0 {
		planned.Call = g.h.keyed[i].Call
	}
	err = l.guarded(func() (err error) {
		answers, ok := g.h.b.waiter()
		if !ok {
			return context.Canceled
		}
		limit := time.Duration(-1)
		if own := g.limits[p.Tool].Timeout; own > 0 {
			limit = own + l.margin
		}
		g.h.a.starting(planned)
		begun := l.rt.Steady()
		v, inTime := l.await(answers, limit, func(ctx context.Context) (port.ToolResult, error) {
			return g.ToolGateway.Execute(ctx, rc, p, key)
		}, nil, nil)
		r, _, err = l.outcome(planned, limit, l.rt.Steady()-begun, v, inTime)
		return err
	})
	return r, err
}
