package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// counted returns the totals of the close entry, and what the records of the steps say: the tokens of input of all turn
// records, those of the repeated ones, and how many of each there are.
func (r *rig) counted(j *job) (totals *journalv1.Totals, all, thrown uint64, turns, repeated int) {
	entries := j.entries()
	totals = must(journal.DecodeBody(journal.KindClose, entries[len(entries)-1].Body)).(*journalv1.Close).GetTotals()
	for _, s := range r.host.Records.Steps() {
		if s.Type != port.StepTurn {
			continue
		}
		all += s.Input
		if !s.Repeated {
			turns++
			continue
		}
		repeated++
		thrown += s.Input
		if s.ToolCalls != 0 {
			r.t.Errorf("a withdrawn answer has %d calls in its record", s.ToolCalls)
		}
	}
	return totals, all, thrown, turns, repeated
}

// The tokens of a withdrawn answer count in the totals of the attempt. It is no turn.
func TestWithdrawnAnswersAreCounted(t *testing.T) {
	play(t, 3, 5*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{Context: quitting{wait: time.Second, at: 5}})
		j := r.place(nil, fake.ModelAnthropic())
		check(r.script.Add(r.brokenAnswer("Half", "set>a"), r.brokenAnswer("set>b"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			totals, all, thrown, turns, repeated := r.counted(j)
			if turns != 1 || repeated != 2 || thrown == 0 {
				t.Errorf("%d turns and %d repeated records with %d tokens", turns, repeated, thrown)
			}
			if totals.GetTurns() != 1 || totals.GetToolCalls() != 0 || totals.GetInput() != all {
				t.Errorf("the totals are %v, the records count %d tokens of input", totals, all)
			}
			if got := j.kinds(); got != "open withdrawn withdrawn answer close" {
				t.Errorf("the journal is %s", got)
			}
			if got := j.past().totals; got.GetTurns() != 1 || got.GetInput() != all {
				t.Errorf("a copy that reads the journal counts %v", got)
			}
			if strings.Contains(j.texts(), "Half") {
				t.Errorf("the conversation holds a withdrawn answer:\n%s", j.texts())
			}
		}
	})
}

// A copy that takes the run over behind a withdrawn answer counts it once. The copy before dies between the entry and the
// record of the step, which may be lost (port.StepSink); the totals have the tokens from the entry.
func TestWithdrawnAnswerAndTakeover(t *testing.T) {
	play(t, 3, 10*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{Context: quitting{wait: time.Second, at: 5}})
		j := r.place(nil, fake.ModelAnthropic())
		r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(2))
		r.when("journal open", time.Minute, func() { r.add("b", 2, Hooks{}) })
		check(r.script.Add(r.brokenAnswer("set>a"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if got := j.kinds(); got != "open withdrawn open answer close" {
				t.Fatalf("the journal is %s", got)
			}
			entry := must(journal.DecodeBody(journal.KindWithdrawn, j.entries()[1].Body)).(*journalv1.Withdrawn)
			thrown := entry.GetCall().GetUsage().GetInput()
			totals, all, _, turns, repeated := r.counted(j)
			if turns != 1 || repeated != 0 || thrown == 0 || totals.GetTurns() != 1 || totals.GetInput() != all+thrown {
				t.Errorf("%d turns, %d repeated, totals %v, the records count %d and the entry %d", turns, repeated, totals, all, thrown)
			}
		}
	})
}

// asking is a procedure that does something while it is asked about the first answer.
type asking struct {
	*steps
	during func()
}

func (a *asking) Next(ctx context.Context, at port.Moment) (port.Move, error) {
	if at.Kind == port.MomentAnswer && a.during != nil {
		during := a.during
		a.during = nil
		during()
	}
	return a.steps.Next(ctx, at)
}

// A message of a person that arrives while the host is asked about an answer is given to the model before the run ends.
func TestMessageAtTheLastQuestionToTheHost(t *testing.T) {
	const text = "Take the blue ones."
	play(t, 3, 10*time.Minute, nil, func(r *rig) func() {
		host := &asking{steps: &steps{}}
		r.procedure = host
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		host.during = func() {
			j.send(journal.SignalSteer, 1, text)
			j.wake(WakeSignal)
			m.rt.Sleep(time.Second)
		}
		check(r.script.Add(r.says(allDone), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if n := len(r.script.Requests()); n != 2 || !strings.Contains(r.sent(), text) {
				t.Errorf("the model was asked %d times: %s", n, j.kinds())
			}
		}
	})
}

// A script of a turn of the host that comes behind the last step of the model is still carried out: the count of steps
// that its questions are held against is that of the turns in front of it, less one.
func TestHostScriptBehindTheLastStep(t *testing.T) {
	play(t, 3, 10*time.Minute, []fake.Tool{scripted(), looks(0)}, func(r *rig) func() {
		code := []byte(`{"code":"ask","tools":["look"]}`)
		r.procedure = &steps{moves: []port.Move{
			oneStep,
			{Kind: port.MoveCalls, Calls: []port.HostCall{{Tool: fake.ScriptTool, Arguments: code}}},
			{Kind: port.MoveCheck},
		}}
		r.code["ask"] = func(ask func(...port.ScriptQuestion) []port.ScriptAnswer) (string, string) {
			answers := ask(question("look", "a"))
			if answers[0].Failed {
				panic(errors.New("the question failed"))
			}
			return printed(answers), ""
		}
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if r.count("call look") != 1 {
				t.Errorf("the question of the script did not run: %s", j.kinds())
			}
		}
	})
}
