package engine

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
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
				if !host.asked[2].Answered || host.asked[2].Partial || string(host.asked[2].Answer) != allDone {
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
		"a tool that is no text":  calls("set\xff", "a"),
		"an empty point":          {Kind: port.MovePoints, Points: []string{"x", ""}},
		"a point that is no text": {Kind: port.MovePoints, Points: []string{"\xff"}},
	} {
		t.Run(name, func(t *testing.T) {
			// Points have their place after an answer of the model: in front of it they are a fault whatever they hold.
			moves, at, answered := []port.Move{move}, port.MomentStart, 0
			if move.Kind == port.MovePoints && name != "points before an answer" {
				moves, at, answered = []port.Move{{Kind: port.MoveLoop}, move}, port.MomentAnswer, 1
			}
			if moveFault(move, at) == nil {
				t.Error("the move is taken as it is")
			}
			play(t, 2, 5*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
				r.procedure = &steps{moves: moves}
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				if answered > 0 {
					check(r.script.Add(r.says(allDone)))
				}
				return func() {
					j.ended(core.OutcomeFailed)
					if got := r.changes(); got["a"] != 0 || len(r.script.Requests()) != answered {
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

// oneStep gives the run to the model for one step.
var oneStep = port.Move{Kind: port.MoveLoop, StepLimit: 1}

// The turns of the host are no steps of the model. When the model used its last step, the moves that the host then asks
// for are still carried out: the step limit ends the run only where the model would be asked again.
func TestProcedureStepLimitLeavesTheMove(t *testing.T) {
	for name, kill := range map[string]int{"one copy": 0, "a takeover behind the written move": 4} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 10*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
				host := &steps{moves: []port.Move{oneStep, calls("set", "a"), calls("set", "b"), {Kind: port.MoveCheck}}}
				r.procedure = host
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				if kill > 0 {
					r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(kill))
					r.when("journal open", time.Minute, func() { r.add("b", 2, Hooks{}) })
				}
				check(r.script.Add(r.says(allDone)))
				return func() {
					j.ended(core.OutcomeFinished)
					if got := r.changes(); got["a"] != 1 || got["b"] != 1 || len(r.script.Requests()) != 1 {
						t.Errorf("the changes are %v after %d steps: %s", got, len(r.script.Requests()), j.kinds())
					}
				}
			})
		})
	}
	t.Run("points need the model", func(t *testing.T) {
		play(t, 3, 5*time.Minute, nil, func(r *rig) func() {
			r.procedure = &steps{moves: []port.Move{oneStep, {Kind: port.MovePoints, Points: []string{"the sum"}}}}
			r.add("a", 1, Hooks{})
			j := r.place(nil)
			check(r.script.Add(r.says(allDone), r.says(allDone)))
			return func() {
				j.ended(core.OutcomeLimit)
				if n := len(r.script.Requests()); n != 1 {
					t.Errorf("the model was asked %d times", n)
				}
			}
		})
	})
}

// A message of a person that came while a move ran is read by the model: the host cannot lead past it to the proof.
func TestProcedureMessageIsReadBeforeTheProof(t *testing.T) {
	const text = "Take the blue ones."
	play(t, 3, 10*time.Minute, []fake.Tool{sets(time.Minute)}, func(r *rig) func() {
		r.procedure = &steps{moves: []port.Move{calls("set", "a"), {Kind: port.MoveCheck}}}
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says(allDone)))
		r.when("call set", time.Second, func() {
			j.send(journal.SignalSteer, 1, text)
			j.wake(WakeSignal)
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if n := len(r.script.Requests()); n != 1 || !strings.Contains(r.sent(), text) {
				t.Errorf("the model was asked %d times: %s", n, j.kinds())
			}
		}
	})
}

// A message that arrives between the answer and the step for the form leaves that step its tools.
func TestMessageInTheFormStep(t *testing.T) {
	const text = "Take the blue ones."
	play(t, 3, 10*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		r.set = &port.RunSettings{OutputSchema: formSchema}
		r.defs = func(d port.Definitions) port.Definitions { return forming{d} }
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.w.OnPoint("a", "engine/done", kernel.Delay(10*time.Second).OnlyNth(1))
		r.when("journal answer", time.Second, func() {
			j.send(journal.SignalSteer, 1, text)
			j.wake(WakeSignal)
		})
		check(r.script.Add(r.says("one"), r.says("two"), r.says("three")))
		return func() {
			j.ended(core.OutcomeFinished)
			requests := r.script.Requests()
			if len(requests) < 2 || !strings.Contains(sentBytes(requests[1]), text) || requests[1].Options.NoTools {
				t.Errorf("the step with the message is not one with tools: %d steps, %s", len(requests), j.kinds())
			}
		}
	})
}

// The host gets the results in the order of its calls, also when a copy that took the run over wrote them in another one.
func TestProcedureResultsInCallOrder(t *testing.T) {
	play(t, 3, 10*time.Minute, []fake.Tool{looks(0), sets(0)}, func(r *rig) func() {
		both := port.Move{Kind: port.MoveCalls, Calls: []port.HostCall{
			{Tool: "look", Arguments: []byte(arguments("a"))}, {Tool: "set", Arguments: []byte(arguments("b"))},
		}}
		host := &steps{moves: []port.Move{both, {Kind: port.MoveCheck}}}
		r.procedure = host
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.w.OnPoint("a", "engine/results", kernel.KillHere().OnlyNth(1)) // the change is made, its result not written
		r.when("journal open", time.Minute, func() { r.add("b", 2, Hooks{}) })
		return func() {
			j.ended(core.OutcomeFinished)
			var got []string
			if len(host.asked) > 1 {
				for _, result := range host.asked[1].Results {
					got = append(got, result.Tool)
				}
			}
			if strings.Join(got, " ") != "look set" || r.changes()["b"] != 1 {
				t.Errorf("the host got the results of %q, %s", got, j.kinds())
			}
		}
	})
}

// A host is told when what the model said last is no whole answer, and gets no text of an earlier one.
func TestProcedurePartialAnswer(t *testing.T) {
	t.Run("a call ended the run", func(t *testing.T) {
		look := looks(0)
		look.Do = func([]byte) port.ToolResult { return port.ToolResult{Body: []byte("that is all"), EndRun: true} }
		play(t, 2, 5*time.Minute, []fake.Tool{look}, func(r *rig) func() {
			host := &steps{moves: []port.Move{{Kind: port.MoveLoop}, {Kind: port.MovePoints, Points: []string{"the sum"}}}}
			r.procedure = host
			r.add("a", 1, Hooks{})
			j := r.place(nil)
			check(r.script.Add(r.says("first words"), r.says("look>a")))
			return func() {
				j.ended(core.OutcomeFinished)
				if len(host.asked) != 3 || len(host.asked[2].Answer) != 0 || !host.asked[2].Partial {
					t.Errorf("the host was asked %+v", host.asked)
				}
			}
		})
	})
	for name, stop := range map[string]dialect.StopReason{"cut off": dialect.StopMaxOutput, "refused": dialect.StopRefused} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 5*time.Minute, nil, func(r *rig) func() {
				host := &steps{moves: []port.Move{{Kind: port.MoveLoop}}}
				r.procedure = host
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				half := r.says("Half of the")
				half.Stop, half.Usage.Output = stop, 1_000_000
				check(r.script.Add(half))
				return func() {
					j.ended(core.OutcomeFinished)
					if len(host.asked) != 2 || !host.asked[1].Partial {
						t.Errorf("the host was asked %+v", host.asked)
					}
				}
			})
		})
	}
}

// origins is a gateway that keeps where each call that it planned came from.
type origins struct {
	port.ToolGateway
	seen map[string][]port.CallOrigin // by the provider's id
}

func (o origins) Plan(ctx context.Context, rc port.RunContext, call port.ToolCall) (port.ToolPlan, error) {
	o.seen[call.ProviderID] = append(o.seen[call.ProviderID], call.Origin)
	return o.ToolGateway.Plan(ctx, rc, call)
}

// watched is a life cycle that shows the run to fn before it asks for the proof.
type watched struct {
	*proving
	fn func(Run)
}

func (w watched) Finish(ctx context.Context, r Run) (Verdict, error) {
	w.fn(r)
	return w.proving.Finish(ctx, r)
}

// addWatched is add with a life cycle that shows the run to fn at its proof.
func (r *rig) addWatched(name string, id byte, fn func(Run)) {
	life := &proving{r: r}
	life.m = r.add(name, id, Hooks{Lifecycle: watched{life, fn}})
}

// The gateway is told which calls are of a move and which of the model, also when they are planned again.
func TestProcedureOrigin(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{asks(), sets(0)}, func(r *rig) func() {
		seen := map[string][]port.CallOrigin{}
		r.gateway = func(g port.ToolGateway) port.ToolGateway { return origins{g, seen} }
		r.procedure = &steps{moves: []port.Move{calls("setprice", "a")}}
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		check(r.script.Add(r.says("set>b"), r.says(allDone)))
		r.when("park approval", time.Minute, func() {
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			j.resume()
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if len(seen["host_1_1"]) < 2 || len(seen["call_1"]) == 0 {
				t.Fatalf("the calls were planned as %v", seen)
			}
			for id, from := range seen {
				want := port.OriginEngineLoop
				if strings.HasPrefix(id, "host_") {
					want = port.OriginHost
				}
				if slices.ContainsFunc(from, func(o port.CallOrigin) bool { return o != want }) {
					t.Errorf("the call %s came from %v, want %d", id, from, want)
				}
			}
		}
	})
}

// The id of a call of the model is the provider's own text. It does not make the call one of the host.
func TestModelCallWithAHostID(t *testing.T) {
	// SandboxCalls plans again the changes whose results a sandbox could have marked as from outside.
	set := sets(0)
	set.Do = func([]byte) port.ToolResult {
		return port.ToolResult{Body: []byte("written"), Label: port.LabelOutsideContent}
	}
	play(t, 2, 5*time.Minute, []fake.Tool{set}, func(r *rig) func() {
		seen := map[string][]port.CallOrigin{}
		r.gateway = func(g port.ToolGateway) port.ToolGateway { return origins{g, seen} }
		r.addWatched("a", 1, func(run Run) { must(run.(LostWork).SandboxCalls(context.Background(), 0)) })
		j := r.place(nil)
		answer := r.says()
		answer.Parts = []fake.Part{fake.Call("host_1_1", "set", arguments("b"))}
		check(r.script.Add(answer, r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			from := seen["host_1_1"]
			if len(from) < 2 || slices.ContainsFunc(from, func(o port.CallOrigin) bool { return o != port.OriginEngineLoop }) {
				t.Errorf("the call was planned from %v", from)
			}
		}
	})
}

// After the opening of a loop move the run counts as one that holds private data, on every copy.
func TestProcedureOpeningMarksTheRun(t *testing.T) {
	opening := port.Move{Kind: port.MoveLoop, Opening: []port.OpeningPart{{
		Kind: port.OpeningContext, Label: port.LabelInside, Text: []byte("the shop is in the north"),
	}}}
	for name, kill := range map[string]bool{"live": false, "after a takeover": true} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 10*time.Minute, nil, func(r *rig) func() {
				var private []bool
				seen := func(run Run) { private = append(private, run.Flags().PrivateRead) }
				r.procedure = &steps{moves: []port.Move{opening}}
				r.addWatched("a", 1, seen)
				j := r.place(nil)
				if kill {
					r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(2)) // behind the entry of the move
					r.when("journal open", time.Minute, func() { r.addWatched("b", 2, seen) })
				}
				check(r.script.Add(r.says(allDone)))
				return func() {
					j.ended(core.OutcomeFinished)
					if len(private) == 0 || slices.Contains(private, false) {
						t.Errorf("the flags at the proof say %v", private)
					}
				}
			})
		})
	}
}

// A person's answer to a hand over goes on with the model. A copy that dies between the move and the park parks it again.
func TestProcedureHandOverAnswered(t *testing.T) {
	question := port.Move{Kind: port.MoveHandOver, Question: []byte("Which shop?")}
	t.Run("answered", func(t *testing.T) {
		play(t, 3, 20*time.Minute, nil, func(r *rig) func() {
			r.procedure = &steps{moves: []port.Move{question}}
			r.add("a", 1, Hooks{})
			j := r.place(nil)
			check(r.script.Add(r.says(allDone)))
			r.when("park", time.Minute, j.resume)
			return func() {
				j.ended(core.OutcomeFinished)
				if n := r.count("park"); n != 1 || len(r.script.Requests()) != 1 {
					t.Errorf("%d parks and %d steps: %s", n, len(r.script.Requests()), j.kinds())
				}
			}
		})
	})
	t.Run("the copy dies in front of the park", func(t *testing.T) {
		play(t, 3, 20*time.Minute, nil, func(r *rig) func() {
			host := &steps{moves: []port.Move{question}}
			r.procedure = host
			r.add("a", 1, Hooks{})
			j := r.place(nil)
			r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(2)) // behind the entry of the move
			r.when("journal open", time.Minute, func() { r.add("b", 2, Hooks{}) })
			return func() {
				j.parked(core.ParkAnswer)
				if len(host.asked) != 1 || len(r.script.Requests()) != 0 {
					t.Errorf("the host was asked %d times and the model %d", len(host.asked), len(r.script.Requests()))
				}
			}
		})
	})
}
