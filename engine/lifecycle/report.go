package lifecycle

import (
	"bytes"
	"cmp"
	"errors"
	"maps"
	"slices"

	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// report counts the numbers of an end from the accepted entries of the journal, and from nothing else: what a copy that
// died did before is counted like the rest, and the same entries give the same report. It is nil, not known, when an entry
// cannot be read; an end is never held back by its numbers.
//
// The turns and the calls of the model are those of the answers. The use of models adds the calls made for summaries. The
// use of tools adds the calls that code made. A call counts under a name only when it was planned (it has a digest), and
// then under the tool that ran: a call through the general tool counts for the tool it named, and an entry that does not
// say which one counts under the written name. All other calls are in the line without a name: names that are no tool of
// the run, which are texts of the model and are not handed on, and calls of real tools that got no plan (bad arguments, a
// gateway error, an answer that was cut or a run that was stopped before planning).
func report(entries []journal.Entry) *journalv1.RunReport {
	t := tally{models: map[modelKey]*modelTally{}, tools: map[string]uint32{}, scripted: map[[2]uint32]bool{}}
	out := &journalv1.RunReport{}
	for _, e := range entries {
		switch e.Kind {
		case journal.KindAnswer, journal.KindCompacted, journal.KindScriptCalls, journal.KindWithdrawn:
		default:
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return nil
		}
		switch m := body.(type) {
		case *journalv1.Answer:
			if m.GetHostMove() == 0 { // the calls of the host are no turn of a model
				out.Turns++
				t.model(m.GetConnectionId(), m.GetModel(), m.GetUsage())
			}
			for _, part := range m.GetParts() {
				if call := part.GetToolCall(); call != nil {
					out.ToolCalls++
					t.tool(call)
				}
			}
		case *journalv1.Withdrawn: // a call of the model, and no turn
			c := m.GetCall()
			t.model(c.GetConnectionId(), c.GetModel(), c.GetUsage())
		case *journalv1.Compacted:
			for _, c := range m.GetCalls() {
				t.model(c.GetConnectionId(), c.GetModel(), c.GetUsage())
			}
		case *journalv1.ScriptCalls:
			for _, c := range m.GetCalls() {
				id := [2]uint32{m.GetTurn(), c.GetCall().GetNumber()}
				if c.GetCall() != nil && !t.scripted[id] {
					t.scripted[id] = true
					t.tool(c.GetCall())
				}
			}
		}
	}
	out.ModelUse, out.ToolUse = t.modelLines(), t.toolLines()
	return out
}

type tally struct {
	models   map[modelKey]*modelTally
	tools    map[string]uint32  // the name "" counts the calls of names that are no tool
	scripted map[[2]uint32]bool // the calls of scripts that are counted, by turn and number
}

type modelKey struct{ connection, model string }

type modelTally struct {
	line     *journalv1.ModelLine
	credited uint32 // the calls that said how many credits they cost
	credits  uint64
}

func (t tally) model(connection []byte, model string, u *journalv1.Usage) {
	key := modelKey{string(connection), model}
	m := t.models[key]
	if m == nil {
		m = &modelTally{line: &journalv1.ModelLine{ConnectionId: bytes.Clone(connection), Model: model}}
		t.models[key] = m
	}
	l := m.line
	l.Calls++
	l.Input += u.GetInput()
	l.CachedInput += u.GetCachedInput()
	l.CacheWrite += u.GetCacheWrite()
	l.CacheWriteLong += u.GetCacheWriteLong()
	l.Output += u.GetOutput()
	if u.GetEstimated() || u.GetInput() == 0 && u.GetOutput() == 0 { // no call costs nothing: the numbers are not there
		l.Estimated = true
	}
	if n := u.GetReasoning(); n > 0 { // the journal has 0 for none and for not reported
		sum := l.GetReasoning() + n
		l.Reasoning = &sum
	}
	if u != nil && u.AiCreditsMilli != nil {
		m.credited++
		m.credits += u.GetAiCreditsMilli()
	}
}

func (t tally) tool(call *journalv1.ToolCall) {
	name := ""
	if len(call.GetDigest()) > 0 {
		name = cmp.Or(call.GetPlannedTool(), call.GetTool())
	}
	t.tools[name]++
}

func (t tally) modelLines() []*journalv1.ModelLine {
	keys := slices.SortedFunc(maps.Keys(t.models), func(a, b modelKey) int {
		return cmp.Or(cmp.Compare(a.connection, b.connection), cmp.Compare(a.model, b.model))
	})
	var out []*journalv1.ModelLine
	for _, key := range keys {
		m := t.models[key]
		switch {
		case m.credited == m.line.Calls:
			m.line.AiCreditsMilli = &m.credits
		case m.credited > 0: // a sum of some of the calls would read as the sum of all
			m.line.Estimated = true
		}
		out = append(out, m.line)
	}
	return out
}

// toolLines returns the runstate.MaxToolLines tools with the most calls, sorted by name, and then one line without a name
// for all other calls, when there are any.
func (t tally) toolLines() []*journalv1.ToolLine {
	rest := t.tools[""]
	var named []string
	for name := range t.tools {
		if name != "" {
			named = append(named, name)
		}
	}
	slices.SortFunc(named, func(a, b string) int { return cmp.Or(cmp.Compare(t.tools[b], t.tools[a]), cmp.Compare(a, b)) })
	if len(named) > runstate.MaxToolLines {
		for _, name := range named[runstate.MaxToolLines:] {
			rest += t.tools[name]
		}
		named = named[:runstate.MaxToolLines]
	}
	slices.Sort(named)
	var out []*journalv1.ToolLine
	for _, name := range named {
		out = append(out, &journalv1.ToolLine{Name: name, Calls: t.tools[name]})
	}
	if rest > 0 {
		out = append(out, &journalv1.ToolLine{Calls: rest})
	}
	return out
}

// numbers hands the numbers of the end over to the state.
func (e ending) numbers(in *runstate.EndInput) {
	in.Limit = e.limit
	if f := e.what; f != nil {
		in.Failure = &runstate.Failure{
			Class: runstate.FailureClass(f.GetClass()), Code: runstate.FailureCode(f.GetCode()), Tool: f.GetTool(),
			Object: runstate.ObjectKind(f.GetObjectKind()),
		}
	}
	r := e.report
	if r == nil {
		return
	}
	in.Totals = &runstate.RunTotals{Turns: r.GetTurns(), ToolCalls: r.GetToolCalls()}
	for _, l := range r.GetModelUse() {
		line := runstate.ModelLine{
			Model: l.GetModel(), Calls: l.GetCalls(), Input: l.GetInput(), CachedInput: l.GetCachedInput(),
			CacheWrite: l.GetCacheWrite(), CacheWriteLong: l.GetCacheWriteLong(), Output: l.GetOutput(), Reasoning: l.Reasoning,
			AICreditsMilli: l.AiCreditsMilli, Estimated: l.GetEstimated(),
		}
		copy(line.Connection[:], l.GetConnectionId())
		in.ModelUse = append(in.ModelUse, line)
	}
	for _, l := range r.GetToolUse() {
		in.ToolUse = append(in.ToolUse, runstate.ToolLine{Name: l.GetName(), Calls: l.GetCalls()})
	}
}

// failureOf names an error from the closed lists of runstate. A check of the proof comes first: its error holds the one
// that the check returned.
func failureOf(err error) *journalv1.Failure {
	class, code := runstate.FailurePlatform, runstate.FailureOther
	var broken *dialect.StreamError
	switch {
	case errors.Is(err, errFaultyCheck):
		class, code = runstate.FailureProof, runstate.FailureCheckFaulty
	case errors.Is(err, errSilentCheck):
		class, code = runstate.FailureProof, runstate.FailureCheckSilent
	case is[port.ErrBusy](err):
		class, code = runstate.FailureProvider, runstate.FailureBusy
	case is[port.ErrProviderDown](err):
		class, code = runstate.FailureProvider, runstate.FailureProviderDown
	case errors.As(err, &broken):
		class, code = runstate.FailureProvider, runstate.FailureStream
	case is[port.ErrCut](err):
		class, code = runstate.FailureProvider, runstate.FailureCut
	case is[port.ErrRouteMoved](err):
		class, code = runstate.FailureProvider, runstate.FailureRouteMoved
	case is[port.ErrLimitReached](err):
		class, code = runstate.FailureConnection, runstate.FailureLimitReached
	case is[port.ErrLeaseUnavailable](err):
		class, code = runstate.FailureConnection, runstate.FailureLeaseUnavailable
	case is[port.ErrConnectionRemoved](err):
		class, code = runstate.FailureConnection, runstate.FailureConnectionRemoved
	case is[port.ErrProviderOff](err):
		class, code = runstate.FailureConnection, runstate.FailureProviderOff
	case is[port.ErrHandleRejected](err):
		class, code = runstate.FailureConnection, runstate.FailureHandleRejected
	case is[port.ErrCapReached](err):
		class, code = runstate.FailureConnection, runstate.FailureCapReached
	case is[port.ErrAuthFailed](err):
		class, code = runstate.FailureConnection, runstate.FailureAuthFailed
	case is[port.ErrUnknownModel](err):
		class, code = runstate.FailureConnection, runstate.FailureUnknownModel
	case is[port.ErrBadRequest](err):
		class, code = runstate.FailureRequest, runstate.FailureBadRequest
	case is[port.ErrTooLong](err):
		class, code = runstate.FailureRequest, runstate.FailureTooLong
	case errors.Is(err, port.ErrSandboxGone):
		code = runstate.FailureSandboxGone
	}
	return &journalv1.Failure{Class: uint32(class), Code: uint32(code)}
}
