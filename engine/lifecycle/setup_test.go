package lifecycle

import (
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
)

// settingUp places a set-up order of size 0 that names no check. Its proof kind is that of a draft, which such an order does
// not read. change may set what a test needs to be different. A check is there all the same and would say that the work is
// proved.
func settingUp(r *rig, change func(o *runstate.OrderRow)) *job {
	check(r.host.Proofs.Set("done", proved(core.ProofDraftAcceptance, "asked all the same")))
	return r.place(core.LoopEngine, func(o *runstate.OrderRow) {
		o.Kind, o.ProofKind, o.DoneCheck, o.SizeZero = core.OrderKindSetup, core.ProofDraftAcceptance, "", true
		if change != nil {
			change(o)
		}
	})
}

// A set-up order of size 0 without a check is done when its run ends with a whole answer, in the same write as the run, and
// its evidence names no proof. The kind of proof that stands in its row is not read.
func TestASetUpOrderWithoutACheckEndsAsDone(t *testing.T) {
	for name, kind := range map[string]core.ProofKind{
		"an outside event":   core.ProofOutsideEvent,
		"delivery on time":   core.ProofDeliveryOnTime,
		"a draft acceptance": core.ProofDraftAcceptance,
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 5*time.Minute, nil, func(r *rig) func() {
				r.add("a", 1)
				j := settingUp(r, func(o *runstate.OrderRow) { o.ProofKind = kind })
				check(r.script.Add(r.says(allDone)))
				return func() {
					j.ended(core.OutcomeFinished, core.OrderDone, "open answer close")
					if o := j.order(); string(o.Evidence) != noProof || !o.DueAt.IsZero() {
						t.Errorf("the order has the evidence %s and is due at %v", o.Evidence, o.DueAt)
					}
					if n := len(r.ends); n != 1 || r.ends[0].OrderState != core.OrderDone || string(r.ends[0].Evidence) != noProof {
						t.Errorf("the ends are %+v", r.ends)
					}
				}
			})
		})
	}
}

// Every other order goes the way of its proof: a job or a trial without a check waits, and so does a set-up order that may
// have a size. A named check always wins.
func TestOnlyASetUpOrderOfSizeZeroIsDoneWithoutAProof(t *testing.T) {
	for name, c := range map[string]struct {
		change func(o *runstate.OrderRow)
		proves bool // the check says that the work is proved; otherwise that the proof comes later
		state  core.OrderState
	}{
		"a job without a check": {
			change: func(o *runstate.OrderRow) { o.Kind = core.OrderKindJob }, state: core.OrderWaitingForProof,
		},
		"a trial without a check": {
			change: func(o *runstate.OrderRow) { o.Kind = core.OrderKindTrial }, state: core.OrderWaitingForProof,
		},
		"a set-up order that has a size": {
			change: func(o *runstate.OrderRow) { o.SizeZero = false }, state: core.OrderWaitingForProof,
		},
		"a set-up order whose check waits": {
			change: func(o *runstate.OrderRow) { o.DoneCheck = "done" }, state: core.OrderWaitingForProof,
		},
		"a set-up order whose check proves": {
			change: func(o *runstate.OrderRow) { o.DoneCheck = "done" }, proves: true, state: core.OrderDone,
		},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 1, time.Minute, nil, func(r *rig) func() {
				r.add("a", 1)
				j := settingUp(r, c.change)
				if !c.proves {
					check(r.host.Proofs.Set("done", later(core.ProofDraftAcceptance, time.Time{})))
				}
				check(r.script.Add(r.says(allDone)))
				return func() {
					outcome := core.OutcomeWaitingForProof
					if c.proves {
						outcome = core.OutcomeFinished
					}
					j.ended(outcome, c.state, "open answer close")
					got := string(j.order().Evidence)
					if c.proves && (got == noProof || closing(j).GetEvidenceRef() != "asked all the same") || !c.proves && got != "" {
						t.Errorf("the evidence is %q", got)
					}
				}
			})
		})
	}
}

// Half an answer sets nothing up: it goes back to the model, and one that stays cut off ends the order as not finished.
func TestACutAnswerDoesNotFinishASetUpOrder(t *testing.T) {
	for name, c := range map[string]struct {
		cut     int // answers that are cut off before a whole one
		outcome core.Outcome
		state   core.OrderState
	}{
		"then a whole one": {cut: 1, outcome: core.OutcomeFinished, state: core.OrderDone},
		"to the end":       {cut: maxReturns + 1, outcome: core.OutcomeLimit, state: core.OrderNotFinished},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 1, 5*time.Minute, nil, func(r *rig) func() {
				r.add("a", 1)
				j := settingUp(r, nil)
				var script []fake.Answer
				for range c.cut {
					half := r.says("Half of it")
					half.Stop = dialect.StopMaxOutput
					script = append(script, half)
				}
				check(r.script.Add(append(script, r.says(allDone))...))
				return func() {
					j.ended(c.outcome, c.state, "")
					if got := j.order().Evidence; c.state == core.OrderNotFinished && len(got) != 0 {
						t.Errorf("the evidence is %s", got)
					}
					if n, want := len(r.script.Requests()), min(c.cut+1, maxReturns+1); n != want {
						t.Fatalf("%d steps, want %d", n, want)
					}
					if n := strings.Count(r.lastRequest(), texts.Get("engine/answer_unfinished.txt")); n != min(c.cut, maxReturns) {
						t.Errorf("the model was told %d times that its answer did not come to its end", n)
					}
				}
			})
		})
	}
}

// A copy dies behind the close entry. The next one writes the same end again: done, without a proof, although the row of the
// order names a kind of proof.
func TestASetUpOrderIsDoneWithoutAProofAfterATakeover(t *testing.T) {
	for name, point := range map[string]string{"behind the entry": "engine/journaled", "behind the row": "runstate/EndRun"} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 10*time.Minute, nil, func(r *rig) func() {
				r.add("a", 1)
				nth := 1
				if point == "engine/journaled" {
					nth = 3 // the close entry
				}
				r.w.OnPoint("a", point, kernel.KillHere().OnlyNth(nth))
				r.addAfterDeath("b", 2)
				j := settingUp(r, nil)
				check(r.script.Add(r.says(allDone)))
				return func() {
					if !r.w.Killed("a") {
						t.Fatal("the first copy lives")
					}
					j.ended(core.OutcomeFinished, core.OrderDone, "open answer close")
					if got := string(j.order().Evidence); got != noProof {
						t.Errorf("the evidence is %s, want %s", got, noProof)
					}
					for _, end := range r.ends {
						if string(end.Evidence) != noProof {
							t.Errorf("an end hands over the evidence %s", end.Evidence)
						}
					}
				}
			})
		})
	}
}

// A person's stop holds for a set-up order as for every other: it is not done.
func TestAStoppedSetUpOrderIsNotDone(t *testing.T) {
	slow := tool("look", core.EffectReads)
	slow.Takes = 50 * time.Second
	play(t, 2, 10*time.Minute, []fake.Tool{slow}, func(r *rig) func() {
		r.add("a", 1)
		j := settingUp(r, nil)
		check(r.script.Add(r.says("look>a"), r.says(allDone)))
		r.when(func() bool { return len(r.script.Requests()) == 1 }, 10*time.Second, func() {
			j.send(journal.SignalStop, 1, "")
		})
		return func() {
			j.ended(core.OutcomeStopped, core.OrderNotFinished, "")
			if got := j.order().Evidence; len(got) != 0 {
				t.Errorf("the evidence is %s", got)
			}
		}
	})
}
