package scenario

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake/internal/virtual"
	"github.com/veyraco/fingers/port"
)

func testRun() port.RunContext {
	return port.RunContext{Org: core.OrgID{1}, Run: core.RunID{2}, RootOrder: core.OrderID{3}}
}

// play plays a scenario with the small loop, or with one made from it.
func play(s *Scenario, family string, around func(*smallLoop) Loop) (Outcome, error) {
	return Run(s, func(rt core.Runtime, p *Player) Loop {
		small := newSmallLoop(rt, s, p, testRun(), family)
		if around != nil {
			return around(small)
		}
		return small
	})
}

func readCorpus(t *testing.T) []*Scenario {
	t.Helper()
	paths, err := filepath.Glob("../../conformance/loop/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("there are no scenarios: %v", err)
	}
	var all []*Scenario
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		s, err := Parse(data)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, s)
	}
	return all
}

// Every scenario of the corpus comes out as its file says, with the answers of the model in the format of both
// families. So the player means by a scripted answer what the corpus means by it.
func TestCorpusPlays(t *testing.T) {
	for _, s := range readCorpus(t) {
		if s.Deviation != nil && *s.Deviation == "DV-01" {
			continue // the small loop has no groups of calls; the engine plays these (package engine)
		}
		for _, family := range []string{dialect.OpenAIChat, dialect.AnthropicMessages} {
			t.Run(strings.TrimPrefix(s.ID, "loop/")+"/"+family, func(t *testing.T) {
				out, err := play(s, family, nil)
				if err != nil {
					t.Error(err)
				}
				want := s.Expect
				if slices.ContainsFunc(s.Hooks, func(h Hook) bool { return h.Args != nil }) {
					// A hook does not change arguments, so the call runs with those of the model (GR615).
					want.Executions = out.Executions
					for _, e := range out.Executions {
						if call := s.Model[0].Events[0]; entry([]any{e.Args}, 0) != entry([]any{call.Args}, 0) {
							t.Errorf("the call %s ran with %v", e.Call, e.Args)
						}
					}
				}
				for _, line := range out.Diff(want) {
					t.Error(line)
				}
			})
		}
	}
}

func find(t *testing.T, number string) *Scenario {
	t.Helper()
	for _, s := range readCorpus(t) {
		if strings.HasSuffix(s.ID, "-"+number) {
			return s
		}
	}
	t.Fatalf("there is no scenario %s", number)
	return nil
}

// deaf is a loop that drops what the person says while it works.
type deaf struct{ *smallLoop }

func (deaf) Steer([]Message) {}

// forgetful is a loop that loses the last message.
type forgetful struct{ *smallLoop }

func (l forgetful) State() State {
	state := l.smallLoop.State()
	state.Transcript = state.Transcript[:len(state.Transcript)-1]
	return state
}

// A loop that is wrong must not pass: the player is of use only if it sees that.
func TestWrongLoopIsSeen(t *testing.T) {
	for name, c := range map[string]struct {
		number string
		around func(*smallLoop) Loop
		change func(*Scenario)
		want   string // in the differences
	}{
		"a lost steering message": {number: "012", around: func(l *smallLoop) Loop { return deaf{l} }, want: "event"},
		"a lost answer":           {number: "001", around: func(l *smallLoop) Loop { return forgetful{l} }, want: "message"},
		"calls out of order": {number: "017", change: func(s *Scenario) {
			s.Settings.ToolExecution = Sequential
		}, want: "event"},
		"a tool of another kind": {number: "017", change: func(s *Scenario) { s.Tools[0].Effect = "not_repeatable" }, want: "event"},
	} {
		t.Run(name, func(t *testing.T) {
			s := find(t, c.number)
			if c.change != nil {
				c.change(s)
			}
			out, _ := play(s, dialect.OpenAIChat, c.around)
			if lines := out.Diff(s.Expect); len(lines) == 0 || !strings.HasPrefix(lines[0], c.want) {
				t.Errorf("the differences are %q", lines)
			}
		})
	}
}

// What is wrong with a scenario itself is an error of Play and not a difference.
func TestBrokenScenarioIsAnError(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Scenario)
		want   string
	}{
		"an input that is never reached": {func(s *Scenario) {
			s.Inputs = append(s.Inputs, Input{At: "turn:9:after_answer", Action: ActCancel})
		}, "never reached"},
		"a hook that is never reached": {func(s *Scenario) { s.Hooks = []Hook{{At: "turn:9:finish"}} }, "never reached"},
		"a hook that must not be reached": {func(s *Scenario) {
			s.Hooks = []Hook{{At: "turn:1:finish", Never: true}}
		}, "was reached"},
		"a missing answer": {func(s *Scenario) { s.Model = s.Model[:1] }, "has no answer"},
		"a missing result": {func(s *Scenario) { s.ToolResults = nil }, "has no result"},
	} {
		t.Run(name, func(t *testing.T) {
			s := find(t, "006")
			c.change(s)
			if _, err := play(s, dialect.OpenAIChat, nil); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("the error is %v", err)
			}
		})
	}
}

func TestParseRefusesWhatItWouldIgnore(t *testing.T) {
	const good = `{"format":"fingers.scenario.v1","id":"loop/x-001","inputs":[{"at":"start","cancel":true}],"expect":{"events":[],"transcript":[],"requestCount":0}}`
	if _, err := Parse([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string][2]string{
		"another format":          {"scenario.v1", "scenario.v2"},
		"an unknown field":        {`"inputs"`, `"speed":1,"inputs"`},
		"an unknown position":     {`"at":"start"`, `"at":"end"`},
		"two actions":             {`"cancel":true`, `"cancel":true,"reset":true`},
		"no action":               {`"cancel":true`, `"cancel":false`},
		"no expect":               {`"expect"`, `"legacy"`},
		"text after the scenario": {`"requestCount":0}}`, `"requestCount":0}} {}`},
	} {
		bad := strings.Replace(good, change[0], change[1], 1)
		if bad == good {
			t.Fatalf("%s: nothing was changed", name)
		}
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// The gateway of the player holds to the owner rule as well: a call under one key runs once.
func TestPlayedCallRunsOnce(t *testing.T) {
	s := find(t, "006")
	w := virtual.New()
	c := w.Copy("engine")
	p, err := New(c, s)
	if err != nil {
		t.Fatal(err)
	}
	loop := newSmallLoop(c, s, p, testRun(), dialect.OpenAIChat)
	w.Run(c, func() {
		if _, err := p.Play(loop); err != nil {
			t.Error(err)
		}
		ran := s.Model[0].Events[0]
		plan, over := loop.prepare(t.Context(), ran, 1)
		if over != nil {
			t.Fatalf("the plan ended with %+v", over)
		}
		key := core.ToolKey{Org: loop.rc.Org, Run: loop.rc.Run, Epoch: 1, Turn: 1, Call: 1}
		again, err := p.Tools().Execute(t.Context(), loop.rc, plan, key)
		if err != nil || again.Status != port.ToolReplayed {
			t.Errorf("the second call ended with %+v, %v", again, err)
		}
		closed, err := p.Tools().CloseKey(t.Context(), loop.rc, ran.Name, key)
		if err != nil || closed.State != port.CloseDone {
			t.Errorf("closing the key: %+v, %v", closed, err)
		}
		key.Call = 2
		if closed, err = p.Tools().CloseKey(t.Context(), loop.rc, ran.Name, key); err != nil || closed.State != port.CloseRefused {
			t.Errorf("closing an unseen key: %+v, %v", closed, err)
		}
		late, err := p.Tools().Execute(t.Context(), loop.rc, plan, key)
		if err != nil || late.Status != port.ToolKeyClosed {
			t.Errorf("a call under a closed key ended with %+v, %v", late, err)
		}
	})
	if len(p.out.Executions) != 1 {
		t.Errorf("%d executions", len(p.out.Executions))
	}
}

// Closing the key of a call that runs refuses it, also when its tool would never come back.
func TestKeyIsClosedWhileTheCallRuns(t *testing.T) {
	w := virtual.New()
	c := w.Copy("engine")
	p, err := New(c, &Scenario{
		Tools: []Tool{{Name: "post", Effect: "not_repeatable"}},
		Model: []Turn{{Turn: 1, Events: []Piece{{T: PieceCall, ID: "c1", Name: "post"}, {T: PieceCall, ID: "c2", Name: "post"}}}},
		ToolResults: map[string]ToolResult{
			"c1": {Text: "sent", AfterMs: 3000}, "c2": {Never: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.asked = 1
	rc, tools, ended := testRun(), p.Tools(), 0
	key := func(call uint16) core.ToolKey {
		return core.ToolKey{Org: rc.Org, Run: rc.Run, Epoch: 1, Turn: 1, Call: call}
	}
	if !w.Run(c, func() {
		plan, err := tools.Plan(t.Context(), rc, port.ToolCall{Tool: "post", Arguments: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		execute := func(call uint16) {
			if r, err := tools.Execute(t.Context(), rc, plan, key(call)); err != nil || r.Status != port.ToolKeyClosed {
				t.Errorf("call %d ended with %+v, %v", call, r, err)
			}
			ended++
		}
		for call := uint16(1); call <= 2; call++ {
			c.Go("call", func() { execute(call) })
		}
		c.Sleep(time.Second)
		for call := uint16(1); call <= 2; call++ {
			if out, err := tools.CloseKey(t.Context(), rc, "post", key(call)); err != nil || out.State != port.CloseRefused {
				t.Errorf("closing call %d: %+v, %v", call, out, err)
			}
		}
		c.Sleep(5 * time.Second)
		execute(1)
	}) {
		t.Fatal("the test never ended")
	}
	if ended != 3 || p.running != 0 || len(p.out.Executions) != 2 || len(p.faults) != 0 {
		t.Errorf("%d calls ended, %d still run, %d executions, faults %v", ended, p.running, len(p.out.Executions), p.faults)
	}
}

// Play ends although a tool never comes back, and the loop waited only its grace.
func TestHungToolDoesNotHoldThePlay(t *testing.T) {
	s := find(t, "097")
	var clock core.Clock
	_, err := Run(s, func(rt core.Runtime, p *Player) Loop {
		clock = rt
		return newSmallLoop(rt, s, p, testRun(), dialect.OpenAIChat)
	})
	if waited := clock.Steady(); err != nil || waited < grace || waited > grace+time.Millisecond {
		t.Errorf("ended after %s: %v", waited, err)
	}
}

// patient is a loop that waits for a tool as long as the tool likes, while a task of its own keeps time moving.
type patient struct {
	*smallLoop
}

func (l patient) Prompt(messages []Message) error {
	l.rt.Go("beat", func() {
		for {
			l.rt.Sleep(time.Second)
		}
	})
	return l.smallLoop.Prompt(messages)
}

func (l patient) Cancel() { l.cancel() }

func TestRunThatNeverEndsIsAnError(t *testing.T) {
	_, err := play(find(t, "097"), dialect.OpenAIChat, func(l *smallLoop) Loop { return patient{l} })
	if !errors.Is(err, ErrNeverEnded) {
		t.Errorf("the error is %v", err)
	}
	if _, err := play(find(t, "006"), dialect.OpenAIChat, func(l *smallLoop) Loop { return patient{l} }); err != nil {
		t.Errorf("a task in the background holds the play: %v", err)
	}
}
