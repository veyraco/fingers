package kit

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
)

// Answer is what the model does with one request.
type Answer struct {
	Data   []byte        // the bytes of the stream; many answers may share them
	Pieces int           // in so many pieces they arrive, evenly spread over Takes; 0: in one
	Takes  time.Duration // from the request to the last byte
	Usage  port.Usage
	Waits  bool // nothing ever arrives; only the end of the context ends the step
}

// execute runs one planned call.
func (s *Site) execute(ctx context.Context, r *Run, p port.ToolPlan) (port.ToolResult, error) {
	result := s.in.Result(r, p)
	result.Status = port.ToolOK
	if result.Label == 0 {
		result.Label = port.LabelInside
	}
	return result, ctx.Err()
}

var errNoRun = errors.New("bench: a call for a run that nobody placed")

// model is the other side of the model port. It does little for each step, so that the program measures the engine.
type model struct {
	s *Site
	c *Copy // that asks; nil: nobody in particular
}

// Connect implements fake.Model.
func (m model) Connect(core.Runtime) port.ModelStepper { return m }

// Step implements port.ModelStepper.
func (m model) Step(ctx context.Context, req port.StepRequest) (port.StepStream, error) {
	if m.c != nil && m.c.dead.Load() {
		select {}
	}
	r := m.s.run(req.Run)
	if r == nil {
		return nil, errNoRun
	}
	begun := m.s.rt.Steady()
	if r.Steps == 0 && m.s.in.OnStart != nil {
		m.s.in.OnStart(r, begun-r.placed)
	}
	s := m.answer(ctx, r, req)
	s.begun, r.asked = begun, begun
	r.away += s.a.Takes
	return s, nil
}

func (m model) answer(ctx context.Context, r *Run, req port.StepRequest) *stream {
	a := m.s.in.Answer(r, req)
	r.Steps++
	return &stream{ctx: ctx, rt: m.s.rt, a: a}
}

// stream is one answer on its way.
type stream struct {
	ctx         context.Context
	rt          core.Runtime
	a           Answer
	begun       time.Duration
	pieces      int // that have arrived
	read, ready int // bytes
}

// Read implements port.StepStream.
func (s *stream) Read(p []byte) (int, error) {
	if s.a.Waits {
		<-s.ctx.Done()
		return 0, s.ctx.Err()
	}
	if s.read == len(s.a.Data) {
		return 0, io.EOF
	}
	for s.read == s.ready {
		all := max(s.a.Pieces, 1)
		s.pieces++
		s.ready = len(s.a.Data) * s.pieces / all
		due := s.begun + s.a.Takes*time.Duration(s.pieces)/time.Duration(all)
		if err := pause(s.ctx, due-s.rt.Steady()); err != nil {
			return 0, err
		}
	}
	n := copy(p, s.a.Data[s.read:s.ready])
	s.read += n
	return n, nil
}

// Usage implements port.StepStream.
func (s *stream) Usage() (port.Usage, bool) { return s.a.Usage, true }

// Close implements port.StepStream.
func (s *stream) Close() error { return nil }

func pause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// gateway plans calls like the fake gateway and runs them itself: the fake keeps a list of everything that ran.
type gateway struct {
	port.ToolGateway
	s *Site

	catalogues sync.Map // the hash of the manifest -> port.ToolCatalogue; a real gateway answers from memory too
}

// Catalogue implements port.ToolGateway.
func (g *gateway) Catalogue(ctx context.Context, m port.ManifestRef) (port.ToolCatalogue, error) {
	if known, ok := g.catalogues.Load(m.Hash); ok {
		return known.(port.ToolCatalogue), nil
	}
	catalogue, err := g.ToolGateway.Catalogue(ctx, m)
	if err == nil {
		g.catalogues.Store(m.Hash, catalogue)
	}
	return catalogue, err
}

// Execute implements port.ToolGateway.
func (g *gateway) Execute(ctx context.Context, rc port.RunContext, p port.ToolPlan, _ core.ToolKey) (port.ToolResult, error) {
	r := g.s.run(rc.Run)
	if r == nil {
		return port.ToolResult{}, errNoRun
	}
	return g.s.execute(ctx, r, p)
}

// Cost measures how much processor time the model and the tools of the copy take for one turn, without an engine: the answers
// to the first steps of a run are asked for and read to their end, again and again, and their calls are planned and run.
// Nothing else may work in the process meanwhile. The timers of the pieces are not in it: a real answer that comes in pieces
// wakes a process as often.
func (c *Copy) Cost(steps, turns int) (perTurn time.Duration, err error) {
	ctx := context.Background()
	ref, err := c.Manifest(0)
	if err != nil {
		return 0, err
	}
	rc, err := c.host.Run(c.ids, ref.Org, ref)
	if err != nil {
		return 0, err
	}
	record, err := c.Defs.Model(ctx, ref, Connection(c.in.Family))
	if err != nil {
		return 0, err
	}
	calls := make([][]port.ToolCall, steps) // read once, outside of what is measured
	for i := range calls {
		a := c.in.Answer(&Run{Steps: i}, port.StepRequest{})
		if calls[i], err = callsIn(Families()[c.in.Family].NewReader(record), a.Data); err != nil {
			return 0, err
		}
	}

	r, buffer := &Run{}, make([]byte, 32<<10)
	before := UsedNow()
	for turn := range turns {
		r.Steps = turn % steps
		s := model{s: c.Site}.answer(ctx, r, port.StepRequest{})
		s.a.Takes = 0
		for err = nil; err == nil; {
			_, err = s.Read(buffer)
		}
		if !errors.Is(err, io.EOF) {
			return 0, err
		}
		for _, call := range calls[turn%steps] {
			plan, err := c.tools.Plan(ctx, rc, call)
			if err != nil {
				return 0, err
			}
			if _, err := c.execute(ctx, r, plan); err != nil {
				return 0, err
			}
		}
	}
	return (UsedNow().CPU - before.CPU) / time.Duration(turns), nil
}

// callsIn returns the calls of a recorded answer.
func callsIn(reader dialect.StreamReader, data []byte) (calls []port.ToolCall, err error) {
	err = reader.Feed(data, func(e dialect.Event) {
		switch e.Kind {
		case dialect.EventToolCallStart:
			calls = append(calls, port.ToolCall{
				Number: uint16(len(calls) + 1), ProviderID: string(e.CallID), Tool: string(e.Tool), Origin: port.OriginEngineLoop,
			})
		case dialect.EventToolCallArgs:
			last := &calls[len(calls)-1]
			last.Arguments = append(last.Arguments, e.Text...)
		}
	})
	return calls, err
}

// Wire returns the bytes in which a provider of the family sends an answer. The writers of package fake make them.
func Wire(family string, parts ...fake.Part) ([]byte, error) {
	recording, err := fake.Record("bench", family, fake.Answer{Parts: parts, Usage: port.Usage{Input: 1000, Output: 100}})
	if err != nil {
		return nil, err
	}
	replay, err := fake.NewRecorded(fake.NoDelay, nil, recording)
	if err != nil {
		return nil, err
	}
	one := [16]byte{1}
	answer, err := replay.Connect(core.NewRuntime()).Step(context.Background(), port.StepRequest{
		Org: one, Run: one, RootOrder: one, Call: one, Family: family, Conn: Connection(family), MaxOutput: 1,
		Content: dialect.Content{Sections: []dialect.Section{{Name: dialect.SectionMessages, Data: [][]byte{[]byte("[]")}}}},
	})
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(answer)
	return slices.Clip(data), errors.Join(err, answer.Close())
}

// Always returns a model that gives every request the same answer.
func Always(a Answer) port.ModelStepper { return always{core.NewRuntime(), a} }

type always struct {
	rt core.Runtime
	a  Answer
}

// Step implements port.ModelStepper.
func (m always) Step(ctx context.Context, _ port.StepRequest) (port.StepStream, error) {
	return &stream{ctx: ctx, rt: m.rt, a: m.a, begun: m.rt.Steady()}, nil
}
