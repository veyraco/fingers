package fake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// Scripted is a model that gives written answers, one after another (FG31, RC74, GR101). A run with a script of its
// own reads that one; all other runs share the common script in the order in which their steps arrive.
//
// It never makes an answer up: a step for which the script holds none is refused. A step that is asked again after a
// takeover gets the next answer, as a real model would not repeat itself either.
type Scripted struct {
	limits *Limits

	mu       sync.Mutex
	common   script
	runs     map[core.RunID]*script
	requests []port.StepRequest
}

type script struct {
	answers []Answer
	next    int
}

// NewScripted returns a model with a common script. limits may be nil: then nothing is counted.
func NewScripted(limits *Limits, answers ...Answer) (*Scripted, error) {
	m := &Scripted{limits: limits, runs: map[core.RunID]*script{}}
	return m, m.Add(answers...)
}

// Add puts answers at the end of the common script.
func (m *Scripted) Add(answers ...Answer) error { return m.add(&m.common, answers) }

// AddFor puts answers at the end of the script of one run.
func (m *Scripted) AddFor(run core.RunID, answers ...Answer) error {
	m.mu.Lock()
	s := m.runs[run]
	if s == nil {
		s = &script{}
		m.runs[run] = s
	}
	m.mu.Unlock()
	return m.add(s, answers)
}

func (m *Scripted) add(s *script, answers []Answer) error {
	for i, a := range answers {
		if err := a.check(); err != nil {
			return fmt.Errorf("answer %d: %w", i+1, err)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s.answers = append(s.answers, answers...)
	return nil
}

// Requests returns every step that arrived, in order, also the refused ones.
func (m *Scripted) Requests() []port.StepRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}

// Left returns how many answers of the common script nobody has asked for.
func (m *Scripted) Left() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.common.answers) - m.common.next
}

// Connect returns the model as one engine copy sees it.
func (m *Scripted) Connect(rt core.Runtime) port.ModelStepper { return scriptedStepper{m, rt} }

type scriptedStepper struct {
	m  *Scripted
	rt core.Runtime
}

func (s scriptedStepper) Step(ctx context.Context, req port.StepRequest) (port.StepStream, error) {
	return ask(ctx, s.rt, pointStep, func() (port.StepStream, error) {
		a, err := s.m.take(req)
		if err != nil {
			return nil, err
		}
		t, err := render(a, req.Family, req.Conn.Model)
		if err != nil {
			return nil, port.ErrBadRequest{Detail: err.Error()}
		}
		return newStream(ctx, s.rt, t, a.Wait > 0 || a.Gap > 0, s.m.limits, req.Org), nil
	})
}

// take checks a step and gives it the next answer.
func (m *Scripted) take(req port.StepRequest) (Answer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, req)
	if err := checkStep(req); err != nil {
		return Answer{}, err
	}
	if m.limits != nil {
		if err := m.limits.refuse(req.Org); err != nil {
			return Answer{}, err
		}
	}
	s := m.runs[req.Run]
	if s == nil {
		s = &m.common
	}
	if s.next == len(s.answers) {
		return Answer{}, port.ErrBadRequest{Detail: fmt.Sprintf("fake: the script holds %d answers and this step asks for one more", s.next)}
	}
	a := s.answers[s.next]
	s.next++
	return a, a.Refuse
}

// checkStep refuses a step that no last hop would take: one without the ids that carry it, without a family, or
// with content that is not in the sections of its family (FG18, FG19).
func checkStep(req port.StepRequest) error {
	bad := func(what string) error { return port.ErrBadRequest{Detail: "fake: the step has " + what} }
	switch {
	case req.Org.IsZero(), req.Run.IsZero(), req.RootOrder.IsZero(), req.Call.IsZero():
		return bad("no organization, run, root order or call id")
	case req.Family == "":
		return bad("no request family")
	case req.Conn.Connection.IsZero(), req.Conn.Model == "":
		return bad("no connection or no model")
	case req.MaxOutput == 0:
		return bad("no largest output")
	}
	messages := false
	for _, section := range req.Content.Sections {
		size := 0
		for _, buffer := range section.Data {
			size += len(buffer)
		}
		switch section.Name {
		case dialect.SectionMessages:
			messages = size > 0
		case dialect.SectionTools, dialect.SectionSystem:
		default:
			return bad("the unknown section " + section.Name)
		}
	}
	if !messages {
		return bad("no messages")
	}
	return nil
}

// Pace says how fast a Recorded model gives its bytes (GR124).
type Pace uint8

// The paces.
const (
	// NoDelay gives every piece as soon as it is read. Nothing waits and no clock is read.
	NoDelay Pace = 1
	// RealTime gives every piece at the moment at which the recording has it, counted from the request.
	RealTime Pace = 2
)

// Recorded is a model that replays stored streams (FG31, GR124). Each run gets the recordings of the request's
// family in their order, and the first one again after the last. All steps share the bytes of the recordings, so
// thousands of streams cost little more than one.
type Recorded struct {
	pace     Pace
	limits   *Limits
	families map[string][]*Recording

	mu    sync.Mutex
	steps map[core.RunID]int
	total int
}

// NewRecorded returns a model over recordings. limits may be nil.
func NewRecorded(pace Pace, limits *Limits, recordings ...*Recording) (*Recorded, error) {
	if pace != NoDelay && pace != RealTime {
		return nil, errors.New("fake: a recorded model needs a pace")
	}
	if len(recordings) == 0 {
		return nil, errors.New("fake: a recorded model needs a recording")
	}
	m := &Recorded{pace: pace, limits: limits, families: map[string][]*Recording{}, steps: map[core.RunID]int{}}
	for _, r := range recordings {
		m.families[r.Family] = append(m.families[r.Family], r)
	}
	return m, nil
}

// Steps returns how many streams were begun.
func (m *Recorded) Steps() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.total
}

// Connect returns the model as one engine copy sees it.
func (m *Recorded) Connect(rt core.Runtime) port.ModelStepper { return recordedStepper{m, rt} }

type recordedStepper struct {
	m  *Recorded
	rt core.Runtime
}

func (s recordedStepper) Step(ctx context.Context, req port.StepRequest) (port.StepStream, error) {
	return ask(ctx, s.rt, pointStep, func() (port.StepStream, error) {
		r, err := s.m.take(req)
		if err != nil {
			return nil, err
		}
		return newStream(ctx, s.rt, r.tape, s.m.pace == RealTime, s.m.limits, req.Org), nil
	})
}

func (m *Recorded) take(req port.StepRequest) (*Recording, error) {
	if err := checkStep(req); err != nil {
		return nil, err
	}
	if m.limits != nil {
		if err := m.limits.refuse(req.Org); err != nil {
			return nil, err
		}
	}
	list := m.families[req.Family]
	if len(list) == 0 {
		return nil, port.ErrBadRequest{Detail: "fake: there is no recording of the family " + req.Family}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	step := m.steps[req.Run]
	m.steps[req.Run] = step + 1
	m.total++
	return list[step%len(list)], nil
}
