package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/fake/scenario"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// session is a host of the loop that keeps a conversation as the scenarios of conformance/loop do: people steer it, stop
// it and go on with it, and tools come and go. The loop, the schedule of the calls and the readers of the streams are those
// of a job; the session has no journal, asks no model twice and has no limits.
type session struct {
	rt     core.Runtime
	s      *scenario.Scenario
	p      *scenario.Player
	family dialect.Family
	reads  dialect.ModelRecord // what the reader of the stream needs to know
	rc     port.RunContext

	transcript      []scenario.Message
	present         []string // the tools
	model, thinking string
	session         string
	identity        map[string]any
	steers, follow  []scenario.Message
	systems, failed int // the messages that the session made itself

	loop    *loop // nil without a run
	turns   core.Turn
	turn    int                         // as the scenario counts: by the answers
	first   []scenario.Message          // what the run was started with
	context []scenario.Message          // what the model gets; a hook can replace it
	known   map[string]scenario.Message // by id, before they are kept
	names   map[string]string           // the ids of the loop that the scenario calls otherwise
	built   bool
	failure string // the text of the error that ended the last model step
}

func newSession(rt core.Runtime, s *scenario.Scenario, p *scenario.Player, family dialect.Family) *session {
	return &session{
		rt: rt, s: s, p: p, family: family, transcript: s.Opening(), present: s.Start.Tools, model: "model-1",
		reads: dialect.ModelRecord{
			Family: family.Name(), Model: "model-1", MaxOutput: 1000, Switches: dialect.Switches{ReasoningField: "reasoning"},
		},
		rc:       port.RunContext{Org: core.OrgID{1}, Run: core.RunID{2}, Order: core.OrderID{3}, RootOrder: core.OrderID{3}},
		thinking: s.Start.Thinking, session: s.Start.Session, known: map[string]scenario.Message{}, names: map[string]string{},
	}
}

// The person of the scenario.

func (h *session) Steer(m []scenario.Message)    { h.steers = append(h.steers, m...) }
func (h *session) FollowUp(m []scenario.Message) { h.follow = append(h.follow, m...) }

func (h *session) Cancel() {
	if h.loop != nil {
		h.loop.halt.set(byStop)
	}
}

func (h *session) Progress(id, text string) {
	if h.loop == nil {
		return
	}
	if b := h.loop.running.Load(); b != nil {
		for _, c := range b.calls {
			if c.ProviderID == id {
				h.loop.progress(c.Number, []byte(text))
			}
		}
	}
}

func (h *session) Reset() error {
	if h.loop != nil {
		return scenario.ErrBusy
	}
	h.transcript = slices.DeleteFunc(h.transcript, func(m scenario.Message) bool { return m.Role != scenario.RoleSystem })
	h.steers, h.follow = nil, nil
	return nil
}

func (h *session) Set(c scenario.Change) {
	if c.Tools != nil {
		h.present = *c.Tools
	}
	if c.Transcript != nil {
		h.transcript = slices.Clone(*c.Transcript)
	}
	if c.Model != nil {
		h.model = *c.Model
	}
	if c.Thinking != nil {
		h.thinking = *c.Thinking
	}
	if c.Session != nil {
		h.session = *c.Session
	}
	if c.Identity != nil {
		h.identity = c.Identity.(map[string]any)
	}
}

func (h *session) State() scenario.State {
	q := scenario.Queued{Steer: idsOf(h.steers), FollowUp: idsOf(h.follow)}
	if q.Next = q.Steer; len(q.Next) == 0 {
		q.Next = idsOf(h.follow[:h.nextFollowUps()])
	}
	return scenario.State{Transcript: h.transcript, Queued: q}
}

func idsOf(messages []scenario.Message) []string {
	var ids []string
	for _, m := range messages {
		ids = append(ids, m.ID)
	}
	return ids
}

func (h *session) nextFollowUps() int {
	if h.s.Settings.FollowUp == scenario.All {
		return len(h.follow)
	}
	return min(len(h.follow), 1)
}

func (h *session) takeFollow() []scenario.Message {
	n := h.nextFollowUps()
	taken := h.follow[:n]
	h.follow = h.follow[n:]
	return taken
}

func (h *session) takeSteers() []scenario.Message {
	taken := h.steers
	h.steers = nil
	return taken
}

func (h *session) Prompt(messages []scenario.Message) error {
	if h.loop != nil {
		return scenario.ErrBusy
	}
	h.run(messages)
	return nil
}

func (h *session) Continue() error {
	if h.loop != nil {
		return scenario.ErrBusy
	}
	if !slices.ContainsFunc(h.transcript, func(m scenario.Message) bool { return m.Role != scenario.RoleSystem }) {
		return scenario.ErrNothingToContinue
	}
	var messages []scenario.Message
	if h.transcript[len(h.transcript)-1].Role == scenario.RoleAssistant {
		if messages = h.takeSteers(); len(messages) == 0 {
			messages = h.takeFollow()
		}
		if len(messages) == 0 {
			return scenario.ErrAnswerIsLast
		}
	}
	h.run(messages)
	return nil
}

func (h *session) run(messages []scenario.Message) {
	l := &loop{
		rt: h.rt, h: h, halt: newHalt(context.Background()), watch: h.observe, rc: h.rc, fence: core.Fence{Epoch: 1},
		grace: 2 * time.Second, margin: 30 * time.Second, turn: h.turns,
	}
	l.bind(toolcall.Deps{State: rows{}, Limits: toolcall.Limits{RepeatWarning: 100, RepeatStop: 100}}, present{h.p.Tools(), h})
	h.loop, h.first, h.context = l, messages, slices.Clone(h.transcript)
	_, _ = l.run(l.halt.write) // the events tell how it ended
	l.halt.close()
	h.loop, h.turns = nil, l.turn
}

// rows takes the rows of the changes, of which a scenario keeps none.
type rows struct{ runstate.Store }

func (rows) PlanChanges(
	_ context.Context, _ core.Fence, _ core.OrgID, plans []runstate.ChangePlan, _ runstate.Flags,
) ([]runstate.PlanOutcome, error) {
	out := make([]runstate.PlanOutcome, len(plans))
	for i := range out {
		out[i].Result = runstate.PlanWritten
	}
	return out, nil
}

func (rows) SettleChange(context.Context, core.Fence, core.OrgID, core.ToolKey, core.ChangeState, string) error {
	return nil
}

// present is the gateway of the player with the tools that are there now.
type present struct {
	port.ToolGateway
	h *session
}

func (g present) Catalogue(ctx context.Context, m port.ManifestRef) (port.ToolCatalogue, error) {
	catalogue, err := g.ToolGateway.Catalogue(ctx, m)
	gone := func(name string) bool { return !slices.Contains(g.h.present, name) }
	catalogue.Core = slices.DeleteFunc(catalogue.Core, func(t port.ToolDef) bool { return gone(t.Name) })
	for name := range catalogue.Limits {
		if gone(name) {
			delete(catalogue.Limits, name)
		}
	}
	return catalogue, err
}

// Plan makes every call a changing one when the scenario wants one call after the other. A job has no such setting.
func (g present) Plan(ctx context.Context, rc port.RunContext, c port.ToolCall) (port.ToolPlan, error) {
	plan, err := g.ToolGateway.Plan(ctx, rc, c)
	if g.h.s.Settings.ToolExecution == scenario.Sequential && err == nil {
		plan.Effect = core.EffectNotRepeatable
	}
	return plan, err
}

// The host of the loop.

func (h *session) messages(list []scenario.Message) []message {
	var out []message
	for _, m := range list {
		h.known[m.ID] = m
		out = append(out, message{id: m.ID, block: dialect.Block{Kind: dialect.BlockSteer, Text: []byte(m.Text)}})
	}
	return out
}

func (h *session) opening(context.Context) ([]message, error) { return h.messages(h.first), nil }

func (h *session) check(_ context.Context, first bool, waiting []message) ([]message, error) {
	var prepared []scenario.Message
	if !first {
		hook, err := h.p.Prepare()
		if err != nil {
			return nil, err
		}
		prepared = hook.Messages
	}
	if len(waiting) == 0 && !h.loop.halt.stopped() {
		waiting = h.messages(h.takeSteers())
	}
	return append(h.messages(prepared), waiting...), nil
}

func (h *session) steer(context.Context) ([]message, error) { return h.messages(h.takeSteers()), nil }

// add declares the tools that came or went since the last message about them.
func (h *session) add(_ context.Context, messages []message) ([]message, error) {
	if h.built {
		h.built = false
		return messages, nil
	}
	at := -1
	var list []scenario.Message
	for i, m := range messages {
		list = append(list, h.known[m.id])
		if list[i].Role == scenario.RoleSystem {
			at = i
		}
	}
	if at >= 0 {
		list[at].ToolsAdded, list[at].ToolsRemoved = nil, nil
	}
	declared := declaredTools(append(slices.Clone(h.context), list...))
	missing := func(from, in []string) (out []string) {
		for _, name := range from {
			if !slices.Contains(in, name) {
				out = append(out, name)
			}
		}
		return out
	}
	if added, removed := missing(h.present, declared), missing(declared, h.present); len(added)+len(removed) > 0 {
		if at < 0 {
			h.systems++
			at = 0
			list = slices.Insert(list, 0, scenario.Message{ID: fmt.Sprintf("s%d", h.systems), Role: scenario.RoleSystem})
		}
		list[at].ToolsAdded, list[at].ToolsRemoved = added, removed
	}
	return h.messages(list), nil
}

func declaredTools(messages []scenario.Message) []string {
	names := []string{}
	for _, m := range messages {
		names = slices.DeleteFunc(names, func(name string) bool { return slices.Contains(m.ToolsRemoved, name) })
		names = append(names, m.ToolsAdded...)
	}
	return names
}

func (h *session) build(context.Context) ([]message, error) {
	hook, err := h.p.Request()
	if err != nil {
		return nil, err
	}
	if hook.Context != nil {
		h.context = slices.Clone(hook.Context)
	}
	if hook.Model != "" {
		h.model = hook.Model
	}
	if hook.Thinking != "" {
		h.thinking = hook.Thinking
	}
	h.built = true
	return nil, nil
}

func (h *session) send(ctx context.Context, _ int) (reply, error) {
	sent := h.context
	if n := h.s.Settings.KeepLast; n > 0 {
		sent = sent[max(len(sent)-n, 0):]
	}
	roles := []string{scenario.RoleSystem, scenario.RoleUser, scenario.RoleAssistant, scenario.RoleToolResult}
	sent = slices.DeleteFunc(slices.Clone(sent), func(m scenario.Message) bool {
		return !slices.Contains(roles, m.Role) && h.s.Settings.Roles[m.Role] != scenario.RoleUser
	})
	request := scenario.Request{Messages: idsOf(sent), Tools: declaredTools(sent), Session: h.session}
	if h.model != "model-1" {
		request.Model = h.model
	}
	if h.thinking != "off" {
		request.Thinking = h.thinking
	}
	if h.s.Settings.RecordIdentity {
		identity := map[string]any{"attribution": map[string]any{
			"name": "fingers", "url": "https://veyra.so/fingers", "categories": []any{"cli-agent"},
		}}
		for field, value := range h.identity {
			identity[field] = value
		}
		request.Identity = identity
	}
	h.p.Announce(request)

	body, err := json.Marshal(sent)
	if err != nil {
		return reply{}, err
	}
	h.failure = ""
	stream, err := h.p.Model().Step(ctx, port.StepRequest{
		Org: h.rc.Org, Run: h.rc.Run, RootOrder: h.rc.RootOrder, Call: core.CallID{1}, Conn: fake.ModelOpenAI(),
		Family: h.family.Name(), MaxOutput: h.reads.MaxOutput,
		Content: dialect.Content{Sections: []dialect.Section{{Name: dialect.SectionMessages, Data: [][]byte{body}}}},
	})
	r := reply{id: h.answerID()}
	if err != nil {
		if bad, ok := errors.AsType[port.ErrBadRequest](err); ok {
			h.failure = bad.Detail
		}
		return r, err
	}
	r.stream, r.reader = &tap{StepStream: stream, h: h}, h.family.NewReader(h.reads)
	return r, nil
}

func (h *session) answerID() string { return fmt.Sprintf("a%d", h.p.Asked()) }

// tap reads what no reader of a stream hands on: the raw events of the provider, and the bare text of its error.
type tap struct {
	port.StepStream
	h    *session
	rest []byte
}

func (t *tap) Read(b []byte) (int, error) {
	n, err := t.StepStream.Read(b)
	t.rest = append(t.rest, b[:n]...)
	for {
		line, rest, whole := bytes.Cut(t.rest, []byte("\n"))
		if !whole {
			return n, err
		}
		t.rest = rest
		data, ok := bytes.CutPrefix(line, []byte("data: "))
		var event map[string]any
		if !ok || json.Unmarshal(data, &event) != nil {
			continue
		}
		if failure, ok := event["error"].(map[string]any); ok {
			t.h.failure, _ = failure["message"].(string)
		} else if event["choices"] == nil && event["type"] == nil {
			_ = t.h.p.Emit(scenario.Event{Type: scenario.ProviderEvent, Data: event})
		}
	}
}

func (h *session) move(context.Context) (*answer, error) { return nil, nil }

func (h *session) unasked(ctx context.Context) string {
	ended, cancel := context.WithCancel(ctx)
	cancel()
	_, _ = h.p.Model().Step(ended, port.StepRequest{}) // the player counts the answer that nobody gives
	return h.answerID()
}

func (h *session) again(context.Context, error, int) (bool, error) { return false, nil }
func (h *session) overflowed(*answer) bool                         { return false }
func (h *session) withdrawn(*answer) error                         { return nil }

func (h *session) record(_ context.Context, a *answer, _ []toolcall.Planned) error {
	a.recorded = true
	return nil
}

func (h *session) results(context.Context, *answer, []callResult) error { return nil }

func (h *session) approve(context.Context, toolcall.Planned, runstate.EarlierChanges, bool) error {
	return errors.New("no tool of a scenario asks a person")
}

func (h *session) before(_ context.Context, p toolcall.Planned) (*Refusal, error) {
	hook, err := h.p.Before(p.Call.ProviderID)
	if err != nil || hook.Block == nil {
		return nil, err
	}
	return &Refusal{Text: hook.Block.Reason, EndRun: hook.Block.Terminate}, nil
}

func (h *session) granted() error { return nil }

func (h *session) starting(toolcall.Planned) {}

func (h *session) scriptCalled(context.Context, *batch, *commandDoor, ScriptToolCall) (ScriptToolResult, error) {
	return ScriptToolResult{}, ErrNoCommand
}

func (h *session) after(_ context.Context, p toolcall.Planned, r port.ToolResult, _ time.Duration) (port.ToolResult, error) {
	hook, err := h.p.After(p.Call.ProviderID)
	patch := hook.Patch
	if err != nil || patch == nil {
		return r, err
	}
	data := dataOf(r.Details)
	if patch.Text != nil {
		r.Body, data.Structured = []byte(*patch.Text), nil
	}
	if patch.Structured != nil {
		data.Structured = patch.Structured
	}
	if patch.Details != nil {
		data.Details = patch.Details
	}
	if patch.Usage != nil {
		data.Usage = patch.Usage
	}
	if patch.IsError != nil {
		if r.Status = port.ToolOK; *patch.IsError {
			r.Status = port.ToolError
		}
	}
	if patch.Terminate != nil {
		r.EndRun = *patch.Terminate
	}
	r.Details, err = json.Marshal(data)
	return r, err
}

func dataOf(details []byte) (data scenario.Data) {
	if details != nil {
		if err := json.Unmarshal(details, &data); err != nil {
			panic(err) // the player or this file wrote it
		}
	}
	return data
}

func (h *session) turned(context.Context, *answer) (going, error) {
	hook, err := h.p.Finish()
	switch hook.Decision {
	case scenario.DecisionEnd:
		return goHome, err
	case scenario.DecisionContinue:
		return goAgain, err
	}
	return goAsUsual, err
}

func (h *session) done(_ context.Context, again bool) ([]message, Verdict, error) {
	messages := h.messages(h.takeFollow())
	if len(messages) == 0 && !again {
		return nil, Ended, nil
	}
	return messages, Continue, nil
}

// observe turns the events of the loop into those of the scenario, and keeps the transcript.
func (h *session) observe(e Event) {
	id := e.Message
	if strings.HasPrefix(id, "failed-") {
		if h.names[id] == "" {
			h.failed++
			h.names[id] = fmt.Sprintf("f%d", h.failed)
		}
		id = h.names[id]
	}
	out := scenario.Event{Type: e.Kind.String()}
	switch e.Kind {
	case EventTurnStart:
		h.turn = h.p.Asked() + 1
		out.Turn = h.turn
	case EventMessageStart:
		out.Message = id
	case EventMessageUpdate:
		out.Message, out.Block, out.Kind = id, e.Part, kindOf(e.PartKind)
		if e.PartKind == dialect.AnswerToolCall {
			out.Call = e.Call
		} else {
			out.Text = string(e.Text)
		}
	case EventMessageEnd:
		out.Message = id
		m := h.ended(id, e)
		h.transcript, h.context = append(h.transcript, m), append(h.context, m)
	case EventToolStart:
		out.Call, out.Tool, out.Args = e.Call, e.Tool, value(e.Arguments)
	case EventToolUpdate:
		out.Call, out.Text = e.Call, string(e.Text)
	case EventToolEnd:
		out.Call, out.IsError, out.Structured, out.Terminate = e.Call, e.Failed, dataOf(e.Details).Structured, e.EndRun
	case EventTurnEnd:
		out.Turn, out.Message, out.ToolResults = h.turn, id, e.Calls
	case EventRunEnd:
		for _, m := range e.Messages {
			if name := h.names[m]; name != "" {
				m = name
			}
			out.Messages = append(out.Messages, m)
		}
	}
	_ = h.p.Emit(out) // a listener that fails changes nothing (DV-11)
}

// ended is a message as the transcript has it.
func (h *session) ended(id string, e Event) scenario.Message {
	if m, ok := h.known[id]; ok {
		return m
	}
	if e.Call != "" {
		data := dataOf(e.Details)
		m := scenario.Message{
			ID: id, Role: scenario.RoleToolResult, Call: e.Call, Tool: e.Tool, Text: string(e.Block.Results[0].Body),
			IsError: e.Failed, Details: data.Details, Usage: data.Usage,
		}
		if e.Ran {
			took := e.Took.Round(time.Millisecond).Milliseconds()
			m.Ms = &took
		}
		return m
	}
	m := scenario.Message{ID: id, Role: scenario.RoleAssistant}
	for _, p := range e.Block.Parts {
		piece := scenario.Piece{T: kindOf(p.Kind)}
		if p.Kind == dialect.AnswerToolCall {
			piece.ID, piece.Name, piece.Args = p.CallID, p.Tool, value(p.Arguments)
		} else {
			piece.V = string(p.Text)
		}
		m.Blocks = append(m.Blocks, piece)
	}
	switch e.Stop {
	case dialect.StopEnd:
		m.Stop = scenario.StopEnd
	case dialect.StopToolCalls:
		m.Stop = scenario.StopToolUse
	case dialect.StopMaxOutput:
		m.Stop = scenario.StopLength
	case dialect.StopCancelled:
		if m.Stop, m.Error = scenario.StopAborted, e.Err; h.loop.halt.stopped() {
			m.Error = "Request was aborted"
		}
	default:
		if m.Stop, m.Error = scenario.StopError, h.failure; m.Error == "" {
			m.Error = e.Err
		}
	}
	return m
}

func kindOf(k dialect.AnswerKind) string {
	switch k {
	case dialect.AnswerText:
		return scenario.PieceText
	case dialect.AnswerReasoning:
		return scenario.PieceThinking
	}
	return scenario.PieceCall
}

func value(data []byte) (v any) {
	if err := json.Unmarshal(data, &v); err != nil {
		return string(data)
	}
	return v
}

func readScenarios(t *testing.T) []*scenario.Scenario {
	t.Helper()
	paths, err := filepath.Glob("../conformance/loop/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("there are no scenarios: %v", err)
	}
	var all []*scenario.Scenario
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		s, err := scenario.Parse(data)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, s)
	}
	return all
}

// Every scenario of conformance/loop comes out as its file says, with the answers of the model in the format of both
// families.
func TestScenarios(t *testing.T) {
	for _, s := range readScenarios(t) {
		for _, family := range []dialect.Family{openaichat.Family{}, anthropic.Family{}} {
			t.Run(strings.TrimPrefix(s.ID, "loop/")+"/"+family.Name(), func(t *testing.T) {
				out, err := scenario.Run(s, func(rt core.Runtime, p *scenario.Player) scenario.Loop {
					return newSession(rt, s, p, family)
				})
				if err != nil {
					t.Error(err)
				}
				want := s.Expect
				if slices.ContainsFunc(s.Hooks, func(h scenario.Hook) bool { return h.Args != nil }) {
					// A hook does not change arguments, so the call runs with those of the model (DV-22).
					want.Executions = nil
					for _, e := range s.Expect.Executions {
						e.Args = s.Model[0].Events[0].Args
						want.Executions = append(want.Executions, e)
					}
				}
				for _, line := range out.Diff(want) {
					t.Error(line)
				}
			})
		}
	}
}
