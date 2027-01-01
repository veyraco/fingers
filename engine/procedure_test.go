package engine

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
)

// steps is a procedure that gives its moves in order, whatever the moment. When they are used up it gives the run to the
// model before an answer and goes to the proof after one, or gives rest.
type steps struct {
	moves []port.Move
	rest  *port.Move
	asked []port.Moment
}

func (s *steps) Next(_ context.Context, at port.Moment) (port.Move, error) {
	s.asked = append(s.asked, at)
	switch {
	case len(s.asked) <= len(s.moves):
		return s.moves[len(s.asked)-1], nil
	case s.rest != nil:
		return *s.rest, nil
	case at.Kind == port.MomentAnswer:
		return port.Move{Kind: port.MoveCheck}, nil
	}
	return port.Move{Kind: port.MoveLoop}, nil
}

func (s *steps) moments() string {
	var out []string
	for _, at := range s.asked {
		out = append(out, fmt.Sprint(at.Kind))
	}
	return strings.Join(out, " ")
}

func calls(tool string, ids ...string) port.Move {
	m := port.Move{Kind: port.MoveCalls}
	for _, id := range ids {
		m.Calls = append(m.Calls, port.HostCall{Tool: tool, Arguments: []byte(`{"id":"` + id + `"}`)})
	}
	return m
}

// sent returns the text of everything that the model was sent with its last request.
func (r *rig) sent() string {
	requests := r.script.Requests()
	if len(requests) == 0 {
		return ""
	}
	return sentBytes(requests[len(requests)-1])
}

// The calls of a move run before the first step of the model, the host gets their results, and the model then reads them.
func TestProcedureCallsBeforeTheModel(t *testing.T) {
	play(t, 3, 5*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
		host := &steps{moves: []port.Move{calls("set", "a")}}
		r.procedure = host
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.changes(); got["a"] != 1 || len(r.script.Requests()) != 1 {
				t.Errorf("the changes are %v after %d steps", got, len(r.script.Requests()))
			}
			// start, the calls are done, the model's answer
			if got := host.moments(); got != "1 2 3" {
				t.Errorf("the host was asked at the moments %q", got)
			}
			if len(host.asked) == 3 {
				got := host.asked[1].Results
				if len(got) != 1 || got[0].Tool != "set" || got[0].Status != port.ToolOK {
					t.Errorf("the host got the results %+v", got)
				}
				if !host.asked[2].Answered || string(host.asked[2].Answer) != allDone {
					t.Errorf("the host got the answer %q", host.asked[2].Answer)
				}
			}
		}
	})
}

// A check and nothing_to_do ask no model: they go to the proof, and only the proof ends the run as done.
func TestProcedureEndsByTheProofOnly(t *testing.T) {
	for name, kind := range map[string]port.MoveKind{"check": port.MoveCheck, "nothing to do": port.MoveNothingToDo} {
		t.Run(name+", proved", func(t *testing.T) {
			play(t, 2, 5*time.Minute, nil, func(r *rig) func() {
				r.procedure = &steps{moves: []port.Move{{Kind: kind}}}
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				return func() {
					j.ended(core.OutcomeFinished)
					if n := len(r.script.Requests()); n != 0 {
						t.Errorf("the model was asked %d times", n)
					}
				}
			})
		})
		t.Run(name+", missing", func(t *testing.T) {
			play(t, 2, 5*time.Minute, nil, func(r *rig) func() {
				missingThenProved(r)
				host := &steps{moves: []port.Move{{Kind: kind}}}
				r.procedure = host
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(r.says(allDone)))
				return func() {
					j.ended(core.OutcomeFinished)
					if n := len(r.script.Requests()); n != 1 || !strings.Contains(r.sent(), "the total") {
						t.Errorf("the model was asked %d times, the last time with %s", n, r.sent())
					}
				}
			})
		})
	}
}

// A copy that takes the run over carries out the move that is written and does not ask the host for it again.
func TestProcedureWrittenMoveHolds(t *testing.T) {
	play(t, 5, 10*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
		host := &steps{moves: []port.Move{calls("set", "a")}}
		r.procedure = host
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(2)) // behind the entry of the move
		r.when("journal open", time.Minute, func() { r.add("b", 2, Hooks{}) })
		check(r.script.Add(r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.changes(); got["a"] != 1 || r.count("call set") != 1 {
				t.Errorf("the changes are %v, %d calls", got, r.count("call set"))
			}
			if got := host.moments(); got != "1 2 3" {
				t.Errorf("the host was asked at the moments %q", got)
			}
		}
	})
}

// A call of a move that needs the yes of a person parks the run as a call of the model does.
func TestProcedureCallNeedsApproval(t *testing.T) {
	play(t, 3, 5*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		r.procedure = &steps{moves: []port.Move{calls("setprice", "a")}}
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		return func() {
			j.parked(core.ParkApproval)
			if got := r.changes(); got["a"] != 0 || len(r.script.Requests()) != 0 {
				t.Errorf("the changes are %v after %d steps", got, len(r.script.Requests()))
			}
		}
	})
}

// Points of the host count as returns of the proof: there is no third one.
func TestProcedurePointsCountAsReturns(t *testing.T) {
	play(t, 3, 5*time.Minute, nil, func(r *rig) func() {
		again := port.Move{Kind: port.MovePoints, Points: []string{"the sum of the host"}}
		r.procedure = &steps{moves: []port.Move{{Kind: port.MoveLoop}}, rest: &again}
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("one"), r.says("two"), r.says("three"), r.says("four")))
		return func() {
			j.ended(core.OutcomeFinished)
			if n := len(r.script.Requests()); n != 3 || !strings.Contains(r.sent(), "the sum of the host") {
				t.Errorf("the model was asked %d times, the last time with %s", n, r.sent())
			}
		}
	})
}

// A hand over parks the run with a question before any step of the model.
func TestProcedureHandsOver(t *testing.T) {
	play(t, 3, 5*time.Minute, nil, func(r *rig) func() {
		r.procedure = &steps{moves: []port.Move{{Kind: port.MoveHandOver, Question: []byte("Which shop?")}}}
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		return func() {
			j.parked(core.ParkAnswer)
			if n := len(r.script.Requests()); n != 0 {
				t.Errorf("the model was asked %d times", n)
			}
		}
	})
}

// A run gets at most MaxMoves moves. After them the host is not asked again, and the run goes on with the model.
func TestProcedureMovesAreBounded(t *testing.T) {
	play(t, 3, 10*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		host := &steps{}
		for i := range port.MaxMoves + 2 { // each move its own call: the same call again and again is stopped as a repeat
			host.moves = append(host.moves, calls("look", strconv.Itoa(i)))
		}
		r.procedure = host
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if len(host.asked) != port.MaxMoves || len(r.script.Requests()) != 1 {
				t.Errorf("the host was asked %d times and the model %d", len(host.asked), len(r.script.Requests()))
			}
		}
	})
}

// The opening parts of a loop move stand in front of the model, and its step limit only lowers the limits of the run.
func TestProcedureLoopOpeningAndStepLimit(t *testing.T) {
	play(t, 3, 5*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		r.procedure = &steps{moves: []port.Move{{Kind: port.MoveLoop, StepLimit: 1, Opening: []port.OpeningPart{{
			Kind: port.OpeningContext, Label: port.LabelInside, Text: []byte("the shop is in the north"),
		}}}}}
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("look>a"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeLimit)
			if n := len(r.script.Requests()); n != 1 || !strings.Contains(r.sent(), "the shop is in the north") {
				t.Errorf("the model was asked %d times, the first time with %s", n, r.sent())
			}
		}
	})
}

// A move with fields of another kind, or without what its kind needs, is a fault of the host: nothing of it is carried out.
func TestProcedureFaultyMove(t *testing.T) {
	both := calls("set", "a")
	both.Question = []byte("?")
	notJSON := port.Move{Kind: port.MoveCalls, Calls: []port.HostCall{{Tool: "set", Arguments: []byte("{")}}}
	for name, move := range map[string]port.Move{
		"fields of two kinds": both, "no calls": {Kind: port.MoveCalls}, "no kind": {}, "no JSON": notJSON,
		"points before an answer": {Kind: port.MovePoints, Points: []string{"x"}},
		"too many calls":          calls("set", strings.Fields(strings.Repeat("a ", port.MaxMoveCalls+1))...),
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 5*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
				r.procedure = &steps{moves: []port.Move{move}}
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				return func() {
					j.ended(core.OutcomeFailed)
					if got := r.changes(); got["a"] != 0 || len(r.script.Requests()) != 0 {
						t.Errorf("the changes are %v after %d steps", got, len(r.script.Requests()))
					}
				}
			})
		})
	}
}

// The host is not asked about an order that only answers.
func TestProcedureNotAskedForAnAnswer(t *testing.T) {
	play(t, 2, 5*time.Minute, nil, func(r *rig) func() {
		host := &steps{}
		r.procedure = host
		r.add("a", 1, Hooks{})
		j := r.place(func(o *runstate.OrderRow) { o.Kind = core.OrderKindAnswer })
		check(r.script.Add(r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if len(host.asked) != 0 {
				t.Errorf("the host was asked %d times", len(host.asked))
			}
		}
	})
}
