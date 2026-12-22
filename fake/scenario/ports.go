package scenario

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
)

// aborted is the error of an answer that the other side ended as cancelled.
type aborted string

func (e aborted) Error() string { return string(e) }

func (e aborted) Is(target error) bool { return target == context.Canceled }

type modelStepper struct {
	p    *Player
	next port.ModelStepper // writes the answer in the format of the request's family
}

func (m modelStepper) Step(ctx context.Context, req port.StepRequest) (port.StepStream, error) {
	if err := m.ask(ctx); err != nil {
		return nil, err
	}
	return m.next.Step(ctx, req)
}

// ask counts a request and puts its answer into the script.
func (m modelStepper) ask(ctx context.Context) error {
	p := m.p
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked++
	p.arrived = 0
	request := p.announced
	p.announced = nil
	if err := ctx.Err(); err != nil {
		return err
	}
	if request == nil {
		p.fault("the request of turn %d was not announced", p.asked)
		request = &Request{}
	}
	request.Turn = p.asked
	p.out.Requests = append(p.out.Requests, *request)

	turn := p.turn()
	if turn == nil {
		p.fault("turn %d has no answer", p.asked)
		return port.ErrBadRequest{Detail: "the scenario has no answer"}
	}
	if turn.Throw != "" {
		return port.ErrBadRequest{Detail: turn.Throw}
	}
	answer, err := answerOf(*turn)
	if err == nil {
		err = p.script.Add(answer)
	}
	if err != nil {
		p.fault("the answer of turn %d: %w", p.asked, err)
	}
	return err
}

// answerOf turns the pieces of a turn into an answer of the scripted model.
func answerOf(turn Turn) (fake.Answer, error) {
	var a fake.Answer
	for _, piece := range turn.Events {
		switch piece.T {
		case PieceText:
			a.Parts = append(a.Parts, fake.Text(piece.Text()))
		case PieceThinking:
			a.Parts = append(a.Parts, fake.Thinking(piece.Text()))
		case PieceCall:
			args, err := json.Marshal(piece.Args)
			if err != nil {
				return a, err
			}
			a.Parts = append(a.Parts, fake.Call(piece.ID, piece.Name, string(args)))
		case PieceProvider:
			event, err := json.Marshal(piece.V)
			if err != nil {
				return a, err
			}
			a.Parts = append(a.Parts, fake.Part{Kind: fake.PartRaw, Text: string(event)})
		case PieceStop:
			switch piece.Reason {
			case StopEnd:
				a.Stop = dialect.StopEnd
			case StopToolUse:
				a.Stop = dialect.StopToolCalls
			case StopLength:
				a.Stop = dialect.StopMaxOutput
			case StopError:
				a.Failure = piece.Error
			case StopAborted:
				a.Break = aborted(piece.Error)
			default:
				return a, fmt.Errorf("the unknown stop reason %q", piece.Reason)
			}
		default:
			return a, fmt.Errorf("the unknown piece %q", piece.T)
		}
	}
	return a, nil
}

// call is a call that ran.
type call struct {
	id     string
	digest core.Digest
	result *port.ToolResult // nil while the tool runs
	hung   core.Queue       // set while a tool that never comes back runs
}

// keyClosed is the result of a call whose key was closed before it was done.
func keyClosed() port.ToolResult {
	return port.ToolResult{Status: port.ToolKeyClosed, Label: port.LabelInside, Body: []byte("the key of this call was closed")}
}

type toolGateway struct{ p *Player }

var effects = map[string]core.EffectKind{
	"reads": core.EffectReads, "repeatable": core.EffectRepeatable,
	"repeatable_with_key": core.EffectRepeatableWithKey, "not_repeatable": core.EffectNotRepeatable,
}

const maxResult = 1 << 20

// Catalogue returns every tool of the scenario as a core tool. Which of them are present is the state of the loop.
func (g toolGateway) Catalogue(_ context.Context, m port.ManifestRef) (port.ToolCatalogue, error) {
	out := port.ToolCatalogue{Limits: map[string]port.ToolLimit{}}
	for _, t := range g.p.s.Tools {
		out.Core = append(out.Core, port.ToolDef{Name: t.Name, Description: t.Name + " tool", Schema: t.Schema})
		out.Limits[t.Name] = port.ToolLimit{MaxResultBytes: maxResult, Timeout: time.Minute}
	}
	if m.Doc != nil {
		// A scenario has no registry of its own, so its catalogue belongs to any manifest.
		registry, err := hex.DecodeString(m.Doc.ToolRegistry)
		if err != nil {
			return port.ToolCatalogue{}, err
		}
		copy(out.Registry[:], registry)
	}
	return out, nil
}

// Plan plans a call of a tool that the scenario has.
func (g toolGateway) Plan(_ context.Context, _ port.RunContext, c port.ToolCall) (port.ToolPlan, error) {
	t, ok := g.p.s.Tool(c.Tool)
	if !ok || effects[t.Effect] == 0 {
		return port.ToolPlan{}, fmt.Errorf("%w: %s", fake.ErrNoSuchTool, c.Tool)
	}
	canonical, err := core.CanonicalJSON(c.Arguments)
	if err != nil {
		return port.ToolPlan{}, err
	}
	return port.ToolPlan{
		Tool: t.Name, Effect: effects[t.Effect], Scope: core.ScopeInside, Canonical: canonical,
		Digest: core.DigestOf(t.Name, canonical), Approval: port.ApprovalNone, MaxBytes: maxResult,
	}, nil
}

// Execute runs a call: key.Call says which call of the last answer it is. The data beside the text comes back in
// ToolResult.Details, as an object with the fields details, structured and usage that the scenario gives.
func (g toolGateway) Execute(_ context.Context, rc port.RunContext, plan port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	p := g.p
	c, script, err := p.begin(rc, plan, key)
	if err != nil {
		return port.ToolResult{}, err
	}
	if c.result != nil {
		again := *c.result
		if again.Status == port.ToolOK {
			again.Status = port.ToolReplayed
		}
		return again, nil
	}
	p.reach("call:" + c.id + ":running")
	for _, u := range script.Updates {
		if u.AfterMs == 0 {
			p.loop.Progress(c.id, u.Text)
			continue
		}
		p.later(ms(u.AfterMs))
		p.rt.After(ms(u.AfterMs), func() { p.loop.Progress(c.id, u.Text) })
	}
	if script.Never && !p.hang(c, key) {
		return port.ToolResult{}, errors.New("scenario: the play is over")
	}
	if script.AfterMs > 0 {
		p.later(ms(script.AfterMs))
		p.rt.Sleep(ms(script.AfterMs))
	}

	result := port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte(script.Text), EndRun: script.Terminate}
	if script.IsError {
		result.Status = port.ToolError
	}
	if script.Throw != nil {
		result = port.ToolResult{Status: port.ToolError, Label: port.LabelInside, Body: []byte(*script.Throw)}
	} else if script.Details != nil || script.Structured != nil || script.Usage != nil {
		if result.Details, err = json.Marshal(Data{script.Details, script.Structured, script.Usage}); err != nil {
			return port.ToolResult{}, err
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.running--
	if p.closed[key] {
		return keyClosed(), nil
	}
	c.result = &result
	return result, nil
}

// hang waits for ever, as a tool does that never comes back. It ends when the key of the call is closed, and with
// false when the play is over.
func (p *Player) hang(c *call, key core.ToolKey) (closed bool) {
	q := p.rt.NewQueue(1)
	p.mu.Lock()
	c.hung = q
	p.never = append(p.never, q)
	closed = p.closed[key]
	p.mu.Unlock()
	if closed {
		return true
	}
	q.Take(-1)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed[key]
}

// Data is what a result of the scenario holds beside its text: the JSON in port.ToolResult.Details.
type Data struct {
	Details    any `json:"details,omitempty"`
	Structured any `json:"structured,omitempty"`
	Usage      any `json:"usage,omitempty"`
}

// begin finds the call that a key means and notes that it runs. A call that ran before is returned with its result, and
// one whose key was closed with the refusal.
func (p *Player) begin(rc port.RunContext, plan port.ToolPlan, key core.ToolKey) (*call, ToolResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if key.Org != rc.Org || key.Run != rc.Run || key.Call == 0 {
		p.fault("%s is no key of run %s", key, rc.Run)
		return nil, ToolResult{}, errors.New("scenario: this is no key of the run")
	}
	if p.closed[key] {
		refused := keyClosed()
		return &call{result: &refused}, ToolResult{}, nil
	}
	if known := p.ran[key]; known != nil {
		if known.digest != plan.Digest || known.result == nil {
			p.fault("the call %s was sent twice", known.id)
			return nil, ToolResult{}, errors.New("scenario: the call runs already, or it is another one")
		}
		return known, ToolResult{}, nil
	}
	c := &call{digest: plan.Digest}
	if turn := p.turn(); turn != nil {
		number := uint16(0)
		for _, piece := range turn.Events {
			if piece.T == PieceCall {
				if number++; number == key.Call {
					c.id = piece.ID
				}
			}
		}
	}
	script, ok := p.s.ToolResults[c.id]
	if !ok {
		p.fault("call %d of turn %d (%q) ran and has no result", key.Call, p.asked, c.id)
		return nil, ToolResult{}, errors.New("scenario: the call must not run")
	}
	var args any
	if err := json.Unmarshal(plan.Canonical, &args); err != nil {
		return nil, ToolResult{}, err
	}
	p.ran[key] = c
	p.out.Executions = append(p.out.Executions, Execution{Call: c.id, Args: args})
	if p.running == 0 {
		// The position is there when the whole batch has started, so everything that is due now goes first.
		position := fmt.Sprintf("turn:%d:tools", p.asked)
		p.rt.After(time.Microsecond, func() {
			p.mu.Lock()
			still := p.running > 0
			p.mu.Unlock()
			if still {
				p.reach(position)
			}
		})
	}
	p.running++
	return c, script, nil
}

// later notes that something will happen after d.
func (p *Player) later(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.until = max(p.until, p.rt.Steady()+d)
}

// CloseKey answers like an owner that does what docs/architecture/tools-and-changes.md asks for. A key that is not done
// is refused for ever from then on, also one never seen. The answer is never Unknown: every tool of a scenario works
// inside.
func (g toolGateway) CloseKey(_ context.Context, _ port.RunContext, _ string, key core.ToolKey) (port.CloseOutcome, error) {
	g.p.mu.Lock()
	defer g.p.mu.Unlock()
	c := g.p.ran[key]
	if c != nil && c.result != nil {
		return port.CloseOutcome{State: port.CloseDone, Result: *c.result}, nil
	}
	g.p.closed[key] = true
	if c != nil && c.hung != nil {
		c.hung.Put(nil)
	}
	return port.CloseOutcome{State: port.CloseRefused}, nil
}
