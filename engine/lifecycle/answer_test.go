package lifecycle

import (
	"strconv"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
)

// answering places a run of the kind answer. A check of its work is there and would say that it is proved: an answer never
// asks it.
func answering(r *rig) *job {
	check(r.host.Proofs.Set("done", proved(core.ProofDeliveryOnTime, "delivery-1")))
	return r.place(core.LoopEngine, func(o *runstate.OrderRow) {
		o.Kind, o.ProofKind, o.AttemptsAllowed = core.OrderKindAnswer, core.ProofDeliveryOnTime, 1
	})
}

// noProof is the evidence of a done answer: a done order has one (FG13), and this one names no kind of proof and nothing.
const noProof = `{"kind":0,"id":""}`

// answered fails the test when the answer is not done, or has evidence of a proof, or made other cards than these.
func (j *job) answered(cards ...string) {
	j.r.t.Helper()
	j.ended(core.OutcomeFinished, core.OrderDone, "")
	if got := string(j.order().Evidence); got != noProof {
		j.r.t.Errorf("an answer has the evidence %s, want %s", got, noProof)
	}
	made, err := engine.Cards(j.entries())
	check(err)
	var got []string
	for _, c := range made {
		got = append(got, c.Tool+" "+string(c.Arguments))
		if c.Digest == "" || c.Target == "" {
			j.r.t.Errorf("the card is %+v", c)
		}
	}
	if len(got) != len(cards) || len(got) == 1 && got[0] != cards[0] {
		j.r.t.Errorf("the cards are %q, want %q", got, cards)
	}
	if n := len(j.r.host.Owner.Changes()); n != 0 {
		j.r.t.Errorf("an answer made %d changes", n)
	}
}

// An answer reads and ends with its text: it is done, no proof is asked and its evidence names none.
func TestAnAnswerEndsWithoutProof(t *testing.T) {
	play(t, 2, 5*time.Minute, []fake.Tool{looks()}, func(r *rig) func() {
		r.add("a", 1)
		j := answering(r)
		check(r.script.Add(r.says("look>a"), r.says(allDone)))
		return func() { j.answered() }
	})
}

// A changing call of an answer is not made: it becomes one card, and the run ends behind it without another step. A second
// changing call of the same answer does not run and is no card, and a tool that needs a yes parks nothing.
func TestAChangingCallOfAnAnswerBecomesACard(t *testing.T) {
	for name, c := range map[string]struct {
		calls []string
		card  string
	}{
		"one":          {calls: []string{"set>1"}, card: `set {"id":"1"}`},
		"two":          {calls: []string{"set>1", "set>2"}, card: `set {"id":"1"}`},
		"needs a yes":  {calls: []string{"setprice>1"}, card: `setprice {"id":"1"}`},
		"after a read": {calls: []string{"look>a", "set>1"}, card: `set {"id":"1"}`},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 5*time.Minute, []fake.Tool{looks(), sets(), asks()}, func(r *rig) func() {
				r.add("a", 1)
				j := answering(r)
				check(r.script.Add(r.says(c.calls...)))
				return func() {
					j.answered(c.card)
					if got := j.kinds(); got != "open answer results close" {
						t.Errorf("the journal is %s", got)
					}
					if n := len(r.script.Requests()); n != 1 {
						t.Errorf("%d steps, want 1", n)
					}
				}
			})
		})
	}
}

// The twelfth step of an answer is sent without tools, and a call that the model makes there all the same does not run. The
// run then ends at its limit: it is not done.
func TestTheLastStepOfAnAnswerHasNoTools(t *testing.T) {
	play(t, 1, 5*time.Minute, []fake.Tool{looks(), sets()}, func(r *rig) func() {
		r.add("a", 1)
		j := answering(r)
		var script []fake.Answer
		for i := range 11 {
			script = append(script, r.says("look>"+strconv.Itoa(i)))
		}
		check(r.script.Add(append(script, r.says("set>1"))...))
		return func() {
			j.ended(core.OutcomeLimit, core.OrderNotFinished, "")
			requests := r.script.Requests()
			if len(requests) != 12 {
				t.Fatalf("%d steps, want 12", len(requests))
			}
			for i, req := range requests {
				if got := req.Options.NoTools; got != (i == 11) {
					t.Errorf("step %d: no tools is %v", i+1, got)
				}
			}
			cards, err := engine.Cards(j.entries())
			check(err)
			if n := len(r.host.Owner.Changes()); n != 0 || len(cards) != 0 {
				t.Errorf("%d changes and %d cards of a call of the last step", n, len(cards))
			}
			if got := j.order().Evidence; len(got) != 0 {
				t.Errorf("the evidence is %s", got)
			}
		}
	})
}

// An answer has 90 seconds: one that has used them begins no further step and is not done.
func TestAnAnswerHasItsTime(t *testing.T) {
	slow := tool("look", core.EffectReads)
	slow.Takes = 50 * time.Second
	play(t, 1, 10*time.Minute, []fake.Tool{slow}, func(r *rig) func() {
		r.add("a", 1)
		j := answering(r)
		check(r.script.Add(r.says("look>a"), r.says("look>b"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeLimit, core.OrderNotFinished, "")
			if n := len(r.script.Requests()); n != 2 {
				t.Errorf("%d steps, want 2", n)
			}
		}
	})
}

// Half an answer is not an answer: one that is cut off goes back, and one that stays cut off is not done.
func TestACutAnswerIsNotDone(t *testing.T) {
	play(t, 1, 5*time.Minute, nil, func(r *rig) func() {
		r.add("a", 1)
		j := answering(r)
		half := r.says("Half of it")
		half.Stop = dialect.StopMaxOutput
		check(r.script.Add(half, half, half, half))
		return func() {
			if o := j.order(); o.State == core.OrderDone || len(o.Evidence) != 0 {
				t.Errorf("the order is %s with the evidence %s", o.State, o.Evidence)
			}
		}
	})
}

// Another copy takes the run of an answer over and it goes on: after a read with its next step, and behind a card with at
// most one step that has no tools, and no other card.
func TestAnAnswerIsTakenOver(t *testing.T) {
	for name, c := range map[string]struct {
		call  string
		cards []string
	}{
		"after a read": {call: "look>a"},
		"after a card": {call: "set>1", cards: []string{`set {"id":"1"}`}},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 10*time.Minute, []fake.Tool{looks(), sets()}, func(r *rig) func() {
				r.add("a", 1)
				r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(3)) // behind the results of the first turn
				r.addAfterDeath("b", 2)
				j := answering(r)
				check(r.script.Add(r.says(c.call), r.says(allDone)))
				return func() {
					if !r.w.Killed("a") {
						t.Fatal("the first copy lives")
					}
					j.answered(c.cards...)
					requests := r.script.Requests()
					if len(requests) > 2 || len(c.cards) == 0 && len(requests) != 2 {
						t.Fatalf("%d steps", len(requests))
					}
					if len(requests) == 2 && requests[1].Options.NoTools != (len(c.cards) > 0) {
						t.Errorf("the step after the takeover: no tools is %v", requests[1].Options.NoTools)
					}
				}
			})
		})
	}
}
