package scenario

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/fake/internal/reader"
	"github.com/veyraco/fingers/port"
)

// smallLoop is the shortest loop that does what the corpus asks for. It exists to prove the player: with a loop that
// is right, every scenario must come out as its file says. It has no journal, no retries and no budget, and it is no
// model for the engine.
type smallLoop struct {
	rt     core.Runtime
	s      *Scenario
	p      *Player
	model  port.ModelStepper
	tools  port.ToolGateway
	rc     port.RunContext
	family string

	transcript      []Message
	present         []string
	modelName       string
	thinking        string
	session         string
	identity        map[string]any
	steer, follow   []Message
	systems, failed int // messages the loop made itself

	cancel  context.CancelFunc // nil without a run
	turn    int
	context []Message // what the model gets; a hook can replace it
	mine    []Message // the messages of the run
	turns   core.Turn
	live    map[string]bool // calls whose progress counts
	waiting []core.Queue    // calls that a cancel gives up in the end
}

const grace = 2 * time.Second // what a tool gets after a cancel (DV-02)

func newSmallLoop(rt core.Runtime, s *Scenario, p *Player, rc port.RunContext, family string) *smallLoop {
	return &smallLoop{
		rt: rt, s: s, p: p, model: p.Model(), tools: p.Tools(), rc: rc, family: family, transcript: s.Opening(),
		present: s.Start.Tools, modelName: "model-1", thinking: s.Start.Thinking, session: s.Start.Session,
		live: map[string]bool{},
	}
}

func (l *smallLoop) Steer(m []Message)    { l.steer = append(l.steer, m...) }
func (l *smallLoop) FollowUp(m []Message) { l.follow = append(l.follow, m...) }

func (l *smallLoop) Progress(call, text string) {
	if l.live[call] {
		_ = l.p.Emit(Event{Type: ToolUpdate, Call: call, Text: text})
	}
}

func (l *smallLoop) Cancel() {
	if l.cancel == nil {
		return
	}
	l.cancel()
	waiting := slices.Clone(l.waiting)
	l.rt.After(grace, func() {
		for _, q := range waiting {
			q.Put(nil)
		}
	})
}

func (l *smallLoop) Reset() error {
	if l.cancel != nil {
		return ErrBusy
	}
	l.transcript = slices.DeleteFunc(l.transcript, func(m Message) bool { return m.Role != RoleSystem })
	l.steer, l.follow = nil, nil
	return nil
}

func (l *smallLoop) Set(c Change) {
	if c.Tools != nil {
		l.present = *c.Tools
	}
	if c.Transcript != nil {
		l.transcript = slices.Clone(*c.Transcript)
	}
	if c.Model != nil {
		l.modelName = *c.Model
	}
	if c.Thinking != nil {
		l.thinking = *c.Thinking
	}
	if c.Session != nil {
		l.session = *c.Session
	}
	if c.Identity != nil {
		l.identity = c.Identity.(map[string]any)
	}
}

func (l *smallLoop) State() State {
	q := Queued{Steer: idsOf(l.steer), FollowUp: idsOf(l.follow)}
	if q.Next = q.Steer; len(q.Next) == 0 {
		q.Next = idsOf(l.follow[:l.nextFollowUps()])
	}
	return State{Transcript: l.transcript, Queued: q}
}

func idsOf(messages []Message) []string {
	var ids []string
	for _, m := range messages {
		ids = append(ids, m.ID)
	}
	return ids
}

func (l *smallLoop) nextFollowUps() int {
	if l.s.Settings.FollowUp == All {
		return len(l.follow)
	}
	return min(len(l.follow), 1)
}

func (l *smallLoop) takeSteer() []Message {
	taken := l.steer
	l.steer = nil
	return taken
}

func (l *smallLoop) takeFollow() []Message {
	n := l.nextFollowUps()
	taken := l.follow[:n]
	l.follow = l.follow[n:]
	return taken
}

func (l *smallLoop) Prompt(messages []Message) error {
	if l.cancel != nil {
		return ErrBusy
	}
	l.run(messages)
	return nil
}

func (l *smallLoop) Continue() error {
	if l.cancel != nil {
		return ErrBusy
	}
	if !slices.ContainsFunc(l.transcript, func(m Message) bool { return m.Role != RoleSystem }) {
		return ErrNothingToContinue
	}
	if l.transcript[len(l.transcript)-1].Role != RoleAssistant {
		l.run(nil)
		return nil
	}
	messages := l.takeSteer()
	if len(messages) == 0 {
		messages = l.takeFollow()
	}
	if len(messages) == 0 {
		return ErrAnswerIsLast
	}
	l.run(messages)
	return nil
}

func (l *smallLoop) emit(e Event) { _ = l.p.Emit(e) } // a listener that fails changes nothing

func (l *smallLoop) run(messages []Message) {
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel, l.context, l.mine = cancel, slices.Clone(l.transcript), nil
	if err := l.work(ctx, messages); err != nil {
		l.failed++
		text := err.Error()
		if bad, ok := errors.AsType[port.ErrBadRequest](err); ok {
			text = bad.Detail
		}
		m := Message{
			ID: fmt.Sprintf("f%d", l.failed), Role: RoleAssistant, Blocks: []Piece{{T: PieceText, V: ""}}, Stop: StopError, Error: text,
		}
		l.message(m)
		l.emit(Event{Type: TurnEnd, Turn: l.turn, Message: m.ID})
		l.emit(Event{Type: AgentEnd, Messages: idsOf(l.mine)})
	}
	cancel()
	l.cancel, l.waiting = nil, nil
}

// message adds a whole message to the run.
func (l *smallLoop) message(m Message) {
	l.emit(Event{Type: MessageStart, Message: m.ID})
	l.keep(m)
}

func (l *smallLoop) keep(m Message) {
	l.transcript, l.context, l.mine = append(l.transcript, m), append(l.context, m), append(l.mine, m)
	l.emit(Event{Type: MessageEnd, Message: m.ID})
}

func (l *smallLoop) begin() {
	l.turn = l.p.Asked() + 1
	l.turns++
	l.emit(Event{Type: TurnStart, Turn: l.turn})
}

// add adds messages, together with the declaration of the tools that changed.
func (l *smallLoop) add(messages []Message) {
	messages = slices.Clone(messages)
	at := -1
	for i, m := range messages {
		if m.Role == RoleSystem {
			at = i
		}
	}
	if at >= 0 {
		messages[at].ToolsAdded, messages[at].ToolsRemoved = nil, nil
	}
	declared := declaredTools(append(slices.Clone(l.context), messages...))
	missing := func(from, in []string) (out []string) {
		for _, name := range from {
			if !slices.Contains(in, name) {
				out = append(out, name)
			}
		}
		return out
	}
	added, removed := missing(l.present, declared), missing(declared, l.present)
	if len(added)+len(removed) > 0 {
		if at < 0 {
			l.systems++
			at = 0
			messages = slices.Insert(messages, 0, Message{ID: fmt.Sprintf("s%d", l.systems), Role: RoleSystem})
		}
		messages[at].ToolsAdded, messages[at].ToolsRemoved = added, removed
	}
	for _, m := range messages {
		l.message(m)
	}
}

func declaredTools(messages []Message) []string {
	names := []string{}
	for _, m := range messages {
		names = slices.DeleteFunc(names, func(name string) bool { return slices.Contains(m.ToolsRemoved, name) })
		names = append(names, m.ToolsAdded...)
	}
	return names
}

func (l *smallLoop) work(ctx context.Context, messages []Message) error {
	l.emit(Event{Type: AgentStart})
	l.begin()
	if len(messages) > 0 {
		l.add(messages)
	}
	pending, first := l.takeSteer(), true
	for {
		again := false
		for more := true; more || len(pending) > 0; {
			var prepared []Message
			if !first {
				if ctx.Err() == nil {
					h, err := l.p.Prepare()
					if err != nil {
						return err
					}
					prepared = h.Messages
				}
				if len(pending) == 0 {
					pending = l.takeSteer()
				}
				l.begin()
			}
			first = false
			l.add(append(slices.Clone(prepared), pending...))
			pending = nil
			if ctx.Err() == nil {
				h, err := l.p.Request()
				if err != nil {
					return err
				}
				if h.Context != nil {
					l.context = slices.Clone(h.Context)
				}
				if h.Model != "" {
					l.modelName = h.Model
				}
				if h.Thinking != "" {
					l.thinking = h.Thinking
				}
			}

			answer, err := l.answer(ctx)
			if err != nil {
				return err
			}
			var results []string
			more = false
			ended := answer.Stop == StopError || answer.Stop == StopAborted
			if !ended {
				results, more = l.batch(ctx, answer)
			}
			h, err := l.p.Finish()
			if err != nil {
				return err
			}
			l.emit(Event{Type: TurnEnd, Turn: l.turn, Message: answer.ID, ToolResults: results})
			if ended || h.Decision == DecisionEnd {
				l.emit(Event{Type: AgentEnd, Messages: idsOf(l.mine)})
				return nil
			}
			pending = l.takeSteer()
			again = h.Decision == DecisionContinue && !more && len(pending) == 0
		}
		if pending = l.takeFollow(); len(pending) == 0 && !again {
			l.emit(Event{Type: AgentEnd, Messages: idsOf(l.mine)})
			return nil
		}
	}
}

// answer asks the model once. The error is that of a request which failed before its answer began.
func (l *smallLoop) answer(ctx context.Context) (Message, error) {
	sent := l.context
	if n := l.s.Settings.KeepLast; n > 0 {
		sent = sent[max(len(sent)-n, 0):]
	}
	sent = slices.DeleteFunc(slices.Clone(sent), func(m Message) bool {
		return !slices.Contains([]string{RoleSystem, RoleUser, RoleAssistant, RoleToolResult}, m.Role) && l.s.Settings.Roles[m.Role] != RoleUser
	})
	request := Request{Messages: idsOf(sent), Tools: declaredTools(sent), Session: l.session}
	if l.modelName != "model-1" {
		request.Model = l.modelName
	}
	if l.thinking != "off" {
		request.Thinking = l.thinking
	}
	if l.s.Settings.RecordIdentity {
		identity := map[string]any{"attribution": map[string]any{
			"name": "fingers", "url": "https://veyra.so/fingers", "categories": []any{"cli-agent"},
		}}
		for field, value := range l.identity {
			identity[field] = value
		}
		request.Identity = identity
	}
	l.p.Announce(request)

	body, err := json.Marshal(sent)
	if err != nil {
		return Message{}, err
	}
	stream, err := l.model.Step(ctx, port.StepRequest{
		Org: l.rc.Org, Run: l.rc.Run, RootOrder: l.rc.RootOrder, Call: core.CallID{1}, Conn: fake.ModelOpenAI(),
		Family: l.family, MaxOutput: 1000,
		Content: dialect.Content{Sections: []dialect.Section{{Name: dialect.SectionMessages, Data: [][]byte{body}}}},
	})
	m := Message{ID: fmt.Sprintf("a%d", l.p.Asked()), Role: RoleAssistant}
	if ctx.Err() != nil {
		m.Stop, m.Error = StopAborted, "Request was aborted"
		l.message(m)
		return m, nil
	}
	if err != nil {
		return m, err
	}
	defer stream.Close()

	started := false
	start := func() {
		if !started {
			l.emit(Event{Type: MessageStart, Message: m.ID})
		}
		started = true
	}
	var arguments []string // by block
	in, buffer := reader.New(l.family), make([]byte, 1<<16)
	for {
		n, readErr := stream.Read(buffer)
		events, err := in.Feed(buffer[:n])
		if err != nil {
			return m, err
		}
		for _, e := range events {
			if e.Kind == reader.Raw {
				var data any
				if err := json.Unmarshal([]byte(e.Text), &data); err != nil {
					return m, err
				}
				l.emit(Event{Type: ProviderEvent, Data: data})
				continue
			}
			start()
			if e.Block == len(m.Blocks) {
				m.Blocks = append(m.Blocks, Piece{T: e.Kind, ID: e.ID, Name: e.Tool})
				arguments = append(arguments, "")
			}
			block := &m.Blocks[e.Block]
			if e.Kind == reader.Call {
				arguments[e.Block] += e.Text
				l.emit(Event{Type: MessageUpdate, Message: m.ID, Block: e.Block, Kind: e.Kind, Call: block.ID})
				continue
			}
			block.V = block.Text() + e.Text
			l.emit(Event{Type: MessageUpdate, Message: m.ID, Block: e.Block, Kind: e.Kind, Text: e.Text})
		}
		switch {
		case readErr == nil:
			continue
		case ctx.Err() != nil:
			m.Stop, m.Error = StopAborted, "Request was aborted"
		case errors.Is(readErr, context.Canceled):
			m.Stop, m.Error = StopAborted, readErr.Error()
		case in.Failure != "":
			m.Stop, m.Error = StopError, in.Failure
		case readErr != io.EOF || !in.Complete:
			return m, fmt.Errorf("the stream broke: %w", readErr)
		default:
			m.Stop = map[string]string{
				"stop": StopEnd, "end_turn": StopEnd, "tool_calls": StopToolUse, "tool_use": StopToolUse,
				"length": StopLength, "max_tokens": StopLength,
			}[in.Stop]
		}
		break
	}
	for i := range m.Blocks {
		if m.Blocks[i].T == PieceCall {
			if err := json.Unmarshal([]byte(arguments[i]), &m.Blocks[i].Args); err != nil {
				return m, err
			}
		}
	}
	start()
	l.keep(m)
	return m, nil
}

// outcome is the result of one call.
type outcome struct {
	text                       string
	isError, endRun            bool
	details, structured, usage any
	ms                         *int64
}

func failure(text string) *outcome { return &outcome{text: text, isError: true} }

// text returns a text of the corpus with its fields filled in.
func text(name string, fields ...string) string {
	return strings.NewReplacer(fields...).Replace(texts.Get("loop/" + name + ".txt"))
}

// batch runs the calls of an answer. more says that the model must be asked again.
func (l *smallLoop) batch(ctx context.Context, answer Message) (results []string, more bool) {
	var calls []Piece
	for _, block := range answer.Blocks {
		if block.T == PieceCall {
			calls = append(calls, block)
		}
	}
	if len(calls) == 0 {
		return nil, false
	}
	done := make([]*outcome, len(calls))
	plans := make([]port.ToolPlan, len(calls))
	inOrder := l.s.Settings.ToolExecution == Sequential || answer.Stop == StopLength
	for _, c := range calls {
		if t, ok := l.s.Tool(c.Name); ok && slices.Contains(l.present, c.Name) && t.Effect != "reads" {
			inOrder = true
		}
	}
	end := func(i int) {
		o := done[i]
		l.emit(Event{Type: ToolEnd, Call: calls[i].ID, IsError: o.isError, Structured: o.structured, Terminate: o.endRun})
	}
	result := func(i int) {
		o := done[i]
		l.message(Message{
			ID: "r:" + calls[i].ID, Role: RoleToolResult, Call: calls[i].ID, Tool: calls[i].Name, Text: o.text,
			IsError: o.isError, Details: o.details, Usage: o.usage, Ms: o.ms,
		})
	}
	for i, c := range calls {
		l.emit(Event{Type: ToolStart, Call: c.ID, Tool: c.Name, Args: c.Args})
		if answer.Stop == StopLength {
			done[i] = failure(text("output_limit_skipped", "{{name}}", c.Name))
		} else {
			plans[i], done[i] = l.prepare(ctx, c, uint16(i+1))
		}
		if inOrder && done[i] == nil {
			done[i] = l.execute(ctx, c, plans[i], uint16(i+1))
		}
		if done[i] != nil {
			end(i)
		}
		if inOrder {
			result(i)
		}
	}
	if !inOrder {
		ended, under := l.rt.NewQueue(len(calls)), 0
		for i, c := range calls {
			if done[i] != nil {
				continue
			}
			under++
			l.rt.Go("call "+c.ID, func() {
				if done[i] = failure(text("aborted")); ctx.Err() == nil {
					done[i] = l.execute(ctx, c, plans[i], uint16(i+1))
				}
				end(i)
				ended.Put(nil)
			})
		}
		for range under {
			ended.Take(-1)
		}
		for i := range calls {
			result(i)
		}
	}
	for i, c := range calls {
		results = append(results, c.ID)
		more = more || !done[i].endRun
	}
	return results, more
}

// prepare checks a call and plans it, or gives the result of a call that does not run.
func (l *smallLoop) prepare(ctx context.Context, c Piece, number uint16) (port.ToolPlan, *outcome) {
	if ctx.Err() != nil {
		return port.ToolPlan{}, failure(text("aborted"))
	}
	tool, ok := l.s.Tool(c.Name)
	if !ok || !slices.Contains(l.present, c.Name) {
		return port.ToolPlan{}, failure(text("tool_not_found", "{{name}}", c.Name))
	}
	args := c.Args.(map[string]any)
	if tool.Collect != nil {
		args = collect(args, *tool.Collect)
	}
	if wrong := check(tool.Schema, args); wrong != "" {
		whole, _, _ := strings.Cut(text("validation_failed", "{{name}}", c.Name, "{{errors}}", wrong), "\n\n")
		return port.ToolPlan{}, failure(whole) // without the arguments (DV-05)
	}
	h, err := l.p.Before(c.ID)
	switch {
	case err != nil:
		return port.ToolPlan{}, failure(err.Error())
	case ctx.Err() != nil:
		return port.ToolPlan{}, failure(text("aborted"))
	case h.Block != nil:
		refused := failure(h.Block.Reason)
		if refused.text == "" {
			refused.text = text("blocked")
		}
		refused.endRun = h.Block.Terminate
		return port.ToolPlan{}, refused
	}
	arguments, err := json.Marshal(args)
	if err != nil {
		return port.ToolPlan{}, failure(err.Error())
	}
	plan, err := l.tools.Plan(ctx, l.rc, port.ToolCall{
		Number: number, ProviderID: c.ID, Tool: c.Name, Arguments: arguments, Origin: port.OriginEngineLoop,
	})
	if err != nil {
		return plan, failure(err.Error())
	}
	return plan, nil
}

// execute runs a planned call and the hook after it.
func (l *smallLoop) execute(ctx context.Context, c Piece, plan port.ToolPlan, number uint16) *outcome {
	key := core.ToolKey{Org: l.rc.Org, Run: l.rc.Run, Epoch: 1, Turn: l.turns, Call: number}
	answer, begun := l.rt.NewQueue(2), l.rt.Steady()
	l.live[c.ID] = true
	l.waiting = append(l.waiting, answer)
	l.rt.Go("tool "+c.ID, func() {
		r, err := l.tools.Execute(ctx, l.rc, plan, key)
		if err != nil {
			r = port.ToolResult{Status: port.ToolError, Body: []byte(err.Error())}
		}
		answer.Put(r)
	})
	v, _ := answer.Take(-1)
	delete(l.live, c.ID)
	r, ok := v.(port.ToolResult)
	if !ok {
		return failure(text("aborted"))
	}
	ran := (l.rt.Steady() - begun).Round(time.Millisecond).Milliseconds()
	o := &outcome{text: string(r.Body), isError: r.Status != port.ToolOK, endRun: r.EndRun, ms: &ran}
	if r.Details != nil {
		var data Data
		if err := json.Unmarshal(r.Details, &data); err != nil {
			return failure(err.Error())
		}
		o.details, o.structured, o.usage = data.Details, data.Structured, data.Usage
	}
	h, err := l.p.After(c.ID)
	if err != nil {
		return &outcome{text: err.Error(), isError: true, ms: &ran}
	}
	if patch := h.Patch; patch != nil {
		if patch.Text != nil {
			o.text, o.structured = *patch.Text, nil
		}
		if patch.Structured != nil {
			o.structured = patch.Structured
		}
		if patch.Details != nil {
			o.details = patch.Details
		}
		if patch.Usage != nil {
			o.usage = patch.Usage
		}
		if patch.IsError != nil {
			o.isError = *patch.IsError
		}
		if patch.Terminate != nil {
			o.endRun = *patch.Terminate
		}
	}
	return o
}

func collect(args map[string]any, c Collect) map[string]any {
	entry := map[string]any{}
	for _, field := range c.Fields {
		if _, ok := args[field].(string); !ok {
			return args
		}
		entry[field] = args[field]
	}
	list, _ := args[c.Into].([]any)
	return map[string]any{c.Into: append(slices.Clone(list), entry)}
}

// check knows as much of JSON Schema as the scenarios use: required fields and the types text and list.
func check(schema json.RawMessage, args map[string]any) string {
	var in struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(schema, &in); err != nil {
		return err.Error()
	}
	var lines []string
	line := func(path, message string) {
		lines = append(lines, text("validation_error_line", "{{path}}", path, "{{message}}", message))
	}
	for _, name := range in.Required {
		if _, ok := args[name]; !ok {
			line(name, "is required")
		}
	}
	for name, p := range in.Properties {
		got := map[bool]string{true: "object"}[args[name] != nil]
		switch args[name].(type) {
		case string:
			got = "string"
		case []any:
			got = "array"
		}
		if got != "" && got != p.Type {
			line(name, "expected "+p.Type+", got "+got)
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}
