package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// muteAnswer is a request that the provider never answers.
func muteAnswer() fake.Answer {
	return fake.Answer{Parts: []fake.Part{fake.Text("never")}, Wait: time.Hour}
}

// silentRig is a rig whose steps may say nothing for ten seconds and whose hook never gives up, so that only the count of
// silences can make a run leave a model: the time for repeats is not reached.
func silentRig(r *rig, models ...port.ConnectionRef) (*member, *job) {
	r.config.ModelIdle = 10 * time.Second
	m := r.add("a", 1, Hooks{Context: quitting{wait: time.Second, at: 100}})
	return m, r.place(nil, models...)
}

// Three silent answers in a row of a step lead to the next model of the run, and without one to the wait that an outage
// leads to (FG31). Only silence counts, and an answer that says something sets the count back.
func TestSilencesInARow(t *testing.T) {
	both := []port.ConnectionRef{fake.ModelOpenAI(), fake.ModelAnthropic()}
	quiet := func(r *rig) fake.Answer { return r.silent(fake.Text("Half"), fake.Text("never")) }
	const small4, small6 = "small-1 small-1 small-1 small-1", "small-1 small-1 small-1 small-1 small-1 small-1"
	for name, c := range map[string]struct {
		models  []port.ConnectionRef
		answers func(r *rig) []fake.Answer
		asked   string
		parks   bool
	}{
		"three, and another model is there": {both, func(r *rig) []fake.Answer {
			return []fake.Answer{quiet(r), muteAnswer(), quiet(r), r.says(allDone)}
		}, "small-1 small-1 small-1 large-1", false},
		"three, and no other model": {both[:1], func(r *rig) []fake.Answer {
			return []fake.Answer{muteAnswer(), muteAnswer(), muteAnswer(), r.says(allDone)}
		}, "small-1 small-1 small-1", true},
		"two, a step that says something, two": {both, func(r *rig) []fake.Answer {
			return []fake.Answer{quiet(r), muteAnswer(), r.says("set>a"), quiet(r), muteAnswer(), r.says(allDone)}
		}, small6, false},
		"two, a broken word of the same step, two": {both, func(r *rig) []fake.Answer {
			return []fake.Answer{quiet(r), muteAnswer(), r.brokenAnswer("Word"), quiet(r), muteAnswer(), r.says(allDone)}
		}, small6, false},
		"a break that said nothing, and two": {both, func(r *rig) []fake.Answer {
			return []fake.Answer{{Break: errors.New("the line is dead")}, quiet(r), muteAnswer(), r.says(allDone)}
		}, small4, false},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 10*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
				_, j := silentRig(r, c.models...)
				check(r.script.Add(c.answers(r)...))
				return func() {
					if c.parks {
						j.parked(core.ParkProviderDown)
					} else {
						j.ended(core.OutcomeFinished)
					}
					if got := r.asked(); got != c.asked {
						t.Errorf("the steps asked %s, want %s: %s", got, c.asked, j.kinds())
					}
				}
			})
		})
	}
}

// A copy that takes the run over behind two silences counts them, each once: its first silence is the third. Requests that
// were never answered leave their count in the journal too.
func TestSilencesAcrossATakeover(t *testing.T) {
	play(t, 3, 15*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
		_, j := silentRig(r, fake.ModelOpenAI(), fake.ModelAnthropic())
		// The third entry is the one of the second silence.
		r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(3))
		r.when("journal open", 2*time.Minute, func() {
			r.add("b", 2, Hooks{Context: quitting{wait: time.Second, at: 100}})
		})
		check(r.script.Add(muteAnswer(), muteAnswer(), muteAnswer(), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.asked(); got != "small-1 small-1 small-1 large-1" {
				t.Errorf("the steps asked %s: %s", got, j.kinds())
			}
			if got := j.kinds(); got != "open withdrawn withdrawn open withdrawn answer close" {
				t.Errorf("the journal is %s", got)
			}
		}
	})
}
