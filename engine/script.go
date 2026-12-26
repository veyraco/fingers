package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine/script"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/toolcall"
)

// What one journal entry of a script's calls holds at most, and what the journal keeps of the arguments and the tool name of
// one question. A question that is larger is refused in planning and never runs, so the journal keeps only that it was.
const (
	scriptEntryBytes = 512 << 10
	scriptArgBytes   = 512 << 10
	scriptNameBytes  = 256
)

// errNeedsYes means that a question of a script waits for a person. A script cannot wait, so it ends.
type errNeedsYes struct{ tool string }

func (e *errNeedsYes) Error() string { return "engine: a question of a script needs a yes: " + e.tool }

// script is toolcall.Deps.Script: it runs one call of script__run. It is asked on the task of the run, which alone writes
// the journal.
//
// Invariants: every question is a tool call of the run, planned, checked and run by toolcall as a call of the model is, with
// no yes and no script of its own (scriptHost.check). Its journal entry stands before a change goes out. A call of
// script__run whose journal already has questions is not run again, so no change of it is made twice.
func (a *actor) script(ctx context.Context, p toolcall.Planned) (port.ToolResult, error) {
	b := a.loop.running.Load()
	if a.out != nil || b == nil { // a loop outside asks its tools over another way
		return *errorResult(texts.Get("engine/script_not_started.txt")), nil
	}
	req, err := script.Parse(p.Plan.Canonical)
	if err != nil {
		return *errorResult(err.Error()), nil
	}
	turn, parent := a.loop.turn, p.Key.Call
	used, ran, err := a.scriptCalls(turn, parent)
	if err != nil {
		return port.ToolResult{}, err
	}
	if ran { // the holder before, or this one before it parked, was in the middle of it
		text := texts.Get("engine/script_interrupted.txt")
		for _, l := range a.lostTold {
			if l.turn == turn && l.parent == parent && false {
				text += "\n" + lostText(l.tool)
			}
		}
		return *errorResult(text), nil
	}
	h := &scriptHost{a: a, b: b, req: req, turn: turn, parent: parent, sent: map[uint16]bool{}}
	h.deps = a.loop.tools.Nested()
	h.deps.Tools = &scriptGateway{ToolGateway: a.e.d.Tools, h: h}
	h.deps.Check, h.deps.Start, h.deps.WriteAnswer = h.check, h.start, h.write
	begun := a.e.d.RT.Steady()
	h.deadline = begun + script.Wall
	result, err := script.Run(ctx, a.e.d.RT, a.e.d.Scripts, a.rc, p.Key, req, script.FirstNumber+used, h.deadline, h)
	if needs, ok := errors.AsType[*errNeedsYes](err); ok {
		result, err = *errorResult(strings.ReplaceAll(texts.Get("engine/script_needs_yes.txt"), "{{name}}", needs.tool)), nil
	}
	if err != nil {
		return port.ToolResult{}, err
	}
	// The hook stands around the call of script__run as around every call that ran (CallHook).
	result, _, err = a.loop.outcome(p, -1, a.e.d.RT.Steady()-begun, toolAnswer{result: result}, true)
	return result, err
}

// Waiter implements script.Asker: the runner is awaited as a tool is, so that a stop and a loss end the wait.
func (h *scriptHost) Waiter() (core.Queue, bool) { return h.b.waiter() }

// Guard implements script.Asker.
func (h *scriptHost) Guard(fn func() error) error { return h.a.loop.guarded(fn) }

// scriptCalls reads how many questions the scripts of a turn have asked, and whether the call parent was one of those that
// asked.
func (a *actor) scriptCalls(turn core.Turn, parent uint16) (used int, ran bool, err error) {
	entries, _, err := a.read()
	if err != nil {
		return 0, false, err
	}
	for _, e := range entries {
		if e.Kind != journal.KindScriptCalls {
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return 0, false, err
		}
		if m, ok := body.(*journalv1.ScriptCalls); ok && m.GetTurn() == uint32(turn) {
			used += len(m.GetCalls())
			ran = ran || m.GetParent() == uint32(parent) && len(m.GetCalls()) > 0
		}
	}
	return used, ran, nil
}

// scriptHost is the engine's side of one script: it implements script.Asker.
type scriptHost struct {
	a        *actor
	b        *batch // of the answer that called script__run
	deps     *toolcall.Deps
	req      script.Request
	turn     core.Turn
	parent   uint16
	deadline time.Duration // of the script, on the steady clock

	calls []port.ToolCall    // of the step on its way
	keyed []toolcall.Planned // those of them that were planned
	sent  map[uint16]bool    // the changing calls that may have reached their tool
}

// Ask implements script.Asker.
func (h *scriptHost) Ask(ctx context.Context, calls []port.ToolCall) ([]port.ToolResult, error) {
	a := h.a
	near, err := a.limits(h.turn - 1)
	if err != nil {
		return nil, err
	}
	a.injected = append(a.injected, near...)
	h.calls, h.keyed = calls, nil
	out, err := h.deps.Run(ctx, a.rc, a.fence, h.turn, calls, a.loop.earlier)
	if errors.Is(err, ErrLost) || a.halt.lost() || err == nil && out.Verdict == toolcall.Fenced {
		return nil, ErrLost
	}
	results := make([]port.ToolResult, len(calls))
	have := map[uint16]bool{}
	for _, r := range out.Results {
		number := r.Call.Number
		have[number] = true
		results[int(number)-int(calls[0].Number)] = r.Result
	}
	if written := a.recordScript(ctx, h.turn, h.parent, out.Results, h.sent, false); written != nil {
		return nil, written
	}
	if err == nil && out.Verdict == toolcall.Continue {
		return results, nil
	}
	at := uint16(0) // the call whose end is not known stays as toolcall left it
	if err == nil && out.Verdict == toolcall.UnknownChange {
		at = calls[out.At].Number
	}
	if settled := h.settle(have, at); settled != nil {
		return nil, settled
	}
	switch {
	case err != nil:
		return nil, err
	case out.Verdict == toolcall.NeedApproval:
		return nil, &errNeedsYes{tool: calls[out.At].Tool}
	case out.Verdict == toolcall.UnknownChange:
		return nil, parks(core.ParkChangeUnknown, "nobody can say whether the change by "+calls[out.At].Tool+" was made")
	case out.Verdict == toolcall.Stopped:
		return nil, ErrStopped
	}
	return nil, errors.New("engine: an unknown verdict: " + out.Verdict.String())
}

// settle writes what became of the changing calls that were planned and have no result. A call that was not sent is refused.
func (h *scriptHost) settle(have map[uint16]bool, at uint16) error {
	for _, p := range h.keyed {
		number := p.Call.Number
		if have[number] || number == at || !p.Plan.Effect.Changes() {
			continue
		}
		if _, _, err := h.a.settleCall(p.Plan.Tool, p.Plan.Scope, p.Key, p.Plan.Sandbox, h.sent[number]); err != nil {
			return err
		}
	}
	return nil
}

// check is toolcall.Deps.Check for a question: what the script may not ask at all, and then what every call of the run is
// asked. It does not look for a yes: the script has none.
func (h *scriptHost) check(_ context.Context, p toolcall.Planned) (string, bool, error) {
	switch {
	case h.a.e.d.RT.Steady() > h.deadline:
		return texts.Get("engine/script_wall_time.txt"), false, nil
	case p.Plan.Sandbox:
		return texts.Get("engine/script_no_sandbox.txt"), false, nil
	case p.Plan.Script:
		return texts.Get("engine/script_no_nesting.txt"), false, nil
	case !h.req.Allows(p.Plan.Tool):
		return texts.Get("engine/script_tool_not_named.txt"), false, nil
	}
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

// start is toolcall.Deps.Start for a question.
func (h *scriptHost) start(_ context.Context, p toolcall.Planned) error {
	if err := h.a.granted(); err != nil {
		return err
	}
	if p.Plan.Effect.Changes() {
		h.sent[p.Call.Number] = true
	}
	return nil
}

// write is journal write 1 of the questions of a step: every question, also one that failed in planning.
func (h *scriptHost) write(_ context.Context, keyed []toolcall.Planned) error {
	h.keyed = keyed
	entry := &journalv1.ScriptCalls{Turn: uint32(h.turn), Parent: uint32(h.parent)}
	size := 0
	for _, c := range h.calls {
		body := &journalv1.ToolCall{Number: uint32(c.Number), Tool: toolName(c.Tool), Arguments: c.Arguments}
		if len(c.Arguments) > scriptArgBytes {
			body.Arguments, body.ArgumentsError = nil, "too large to keep"
		}
		for i := range keyed {
			if k := &keyed[i]; k.Call.Number == c.Number {
				body.Key, body.Digest = k.Key.String(), k.Plan.Digest[:]
				body.Effect, body.Scope, body.Target = uint32(k.Plan.Effect), uint32(k.Plan.Scope), k.Plan.Target
			}
		}
		one := &journalv1.ScriptCall{ExternalId: c.ExternalID, Call: body}
		if n := proto.Size(one); size+n > scriptEntryBytes && len(entry.Calls) > 0 {
			if _, err := h.a.append(journal.KindScriptCalls, entry); err != nil {
				return err
			}
			entry.Calls, size = nil, 0
		}
		entry.Calls = append(entry.Calls, one)
		size += proto.Size(one)
	}
	_, err := h.a.append(journal.KindScriptCalls, entry)
	return err
}

// toolName is the name of a tool as the journal keeps it: the code of a script wrote it, so it can be anything.
func toolName(name string) string {
	name = strings.ToValidUTF8(name, "?")
	n := min(len(name), scriptNameBytes)
	for n < len(name) && !utf8.RuneStart(name[n]) {
		n--
	}
	return name[:n]
}

// recordScript writes the results of questions of the script of the call parent, and notes what they say about the run.
// Each has its own entry, so that a large one moves into an object as a result of the model's calls does. sent holds the
// changing calls that may have reached their tool. counted says that the changes of these results are in the totals already.
func (a *actor) recordScript(
	ctx context.Context, turn core.Turn, parent uint16, results []toolcall.Result, sent map[uint16]bool, counted bool,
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
		entry := &journalv1.ScriptCalls{Turn: uint32(turn), Parent: uint32(parent)}
		fresh := a.flag(r.result)
		if flagged = flagged || fresh; fresh {
			f := a.flags()
			entry.PrivateRead, entry.Hosts = f.PrivateRead, f.Hosts
		}
		if err := a.keepScriptResult(entry, resultBody(r)); err != nil {
			return err
		}
		a.callRecord(r)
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
	if flagged {
		f := a.flags()
		return a.e.h.Sandbox.Flags(ctx, a, f.PrivateRead, f.Hosts)
	}
	return nil
}

// keepScriptResult writes one result of a question.
func (a *actor) keepScriptResult(entry *journalv1.ScriptCalls, result *journalv1.CallResult) error {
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
		})
		r, _, err = l.outcome(planned, limit, l.rt.Steady()-begun, v, inTime)
		return err
	})
	return r, err
}
