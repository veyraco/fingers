package engine

import (
	"context"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
)

// faulty refuses the record of a model when model says so, and answers as the source behind it does otherwise.
type faulty struct {
	port.Definitions
	model func(port.ManifestRef, port.ConnectionRef) error
}

func (f faulty) Model(ctx context.Context, m port.ManifestRef, c port.ConnectionRef) (dialect.ModelRecord, error) {
	if err := f.model(m, c); err != nil {
		return dialect.ModelRecord{}, err
	}
	return f.Definitions.Model(ctx, m, c)
}

func (r *rig) refuse(model func(port.ManifestRef, port.ConnectionRef) error) {
	r.defs = func(d port.Definitions) port.Definitions { return faulty{d, model} }
}

// unreadableFor makes the record of one pair unreadable, and every other one stays as it is.
func unreadableFor(bad port.ConnectionRef) func(port.ManifestRef, port.ConnectionRef) error {
	return func(_ port.ManifestRef, c port.ConnectionRef) error {
		if c == bad {
			return port.ErrUnreadable{}
		}
		return nil
	}
}

// parkedUnreadable fails the test when the run did not park as one whose definitions cannot be read does: no due time and no
// model step.
func (j *job) parkedUnreadable() {
	j.r.t.Helper()
	j.parked(core.ParkDefinitionUnreadable)
	if n := len(j.r.parks); n == 0 || !j.r.parks[n-1].DueAt.IsZero() {
		j.r.t.Errorf("the parks are %+v, want the last one without a due time", j.r.parks)
	}
}

// A run whose definitions do not answer parks with a due time that is later each time, keeps its attempt, and goes on once
// they answer again.
func TestDefinitionsAwayParkTheRunAndKeepTheAttempt(t *testing.T) {
	play(t, 3, time.Hour, nil, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.host.Definitions.SetAway(true)
		check(r.script.Add(r.says("done")))
		var pauses []time.Duration
		rt := r.w.Runtime("test")
		rt.Go("source", func() {
			rt.Sleep(10 * time.Minute)
			r.host.Definitions.SetAway(false)
		})
		rt.Go("platform", func() {
			for range 3600 {
				rt.Sleep(time.Second)
				switch j.row().State {
				case core.RunEnded:
					return
				case core.RunParked:
					j.parked(core.ParkServiceDown)
					rt.Sleep(time.Second)
					pause := r.parks[len(r.parks)-1].DueAt.Sub(m.rt.Now())
					pauses = append(pauses, pause)
					rt.Sleep(pause)
					j.resume()
				}
			}
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if a := j.row().Attempt; a != 1 {
				t.Errorf("the run that ended is attempt %d", a)
			}
			if len(pauses) < 3 {
				t.Errorf("the run waited %v, want at least three parks in ten minutes", pauses)
			}
			for i := 1; i < len(pauses); i++ {
				if pauses[i] < pauses[i-1]+30*time.Second {
					t.Errorf("the pauses %v do not grow", pauses)
				}
			}
		}
	})
}

// A definition that cannot be read parks the run at once, with no due time and before any model step. After the source
// was repaired the run goes on.
func TestAnUnreadableDefinitionParksTheRun(t *testing.T) {
	play(t, 3, 10*time.Minute, nil, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		r.host.Definitions.SetUnreadable(j.rc.Manifest, true)
		check(r.script.Add(r.says("done")))
		rt := r.w.Runtime("test")
		rt.Go("platform", func() {
			rt.Sleep(5 * time.Second) // far less than a source that is away is asked for
			j.parkedUnreadable()
			if n := r.count("model "); n != 0 {
				t.Errorf("%d model steps were taken", n)
			}
			r.host.Definitions.SetUnreadable(j.rc.Manifest, false)
			j.resume()
		})
		return func() { j.ended(core.OutcomeFinished) }
	})
}

// A run does not go on to another pair of its manifest because the record of its pair cannot be read.
func TestAnUnreadablePairIsNotReplacedByTheNext(t *testing.T) {
	first, second := fake.ModelOpenAI(), fake.ModelAnthropic()
	play(t, 2, 5*time.Minute, nil, func(r *rig) func() {
		r.refuse(unreadableFor(first))
		r.add("a", 1, Hooks{})
		j := r.place(nil, first, second)
		check(r.script.Add(r.says("done")))
		return func() {
			j.parkedUnreadable()
			if n := r.count("model "); n != 0 {
				t.Errorf("%d model steps were taken", n)
			}
		}
	})
}

// When the provider of the first pair is down and the record of the second one cannot be read, the run parks for the
// definition and asks the second model for nothing.
func TestAnUnreadableBackupParksTheRun(t *testing.T) {
	first, second := fake.ModelOpenAI(), fake.ModelAnthropic()
	play(t, 2, 30*time.Minute, nil, func(r *rig) func() {
		r.refuse(unreadableFor(second))
		r.add("a", 1, Hooks{})
		j := r.place(nil, first, second)
		for range 100 {
			check(r.script.Add(fake.Answer{Refuse: port.ErrProviderDown{}}))
		}
		return func() {
			j.parkedUnreadable()
			if r.count("model "+first.Model) == 0 || r.count("model "+second.Model) != 0 {
				t.Errorf("the log is %q", r.log)
			}
		}
	})
}

// routes is a hook that asks for the record of another pair and goes on without it.
type routes struct {
	plainContext
	other port.ConnectionRef
}

func (h routes) BeforeStep(ctx context.Context, r ContextRun) error {
	_, _ = r.Route(ctx, h.other) // the error is left alone on purpose
	return nil
}

// A hook that ignores that a record cannot be read does not keep the run from parking.
func TestAHookCannotGoOnWithoutADefinition(t *testing.T) {
	first, second := fake.ModelOpenAI(), fake.ModelAnthropic()
	play(t, 2, 5*time.Minute, nil, func(r *rig) func() {
		r.refuse(unreadableFor(second))
		r.add("a", 1, Hooks{Context: routes{other: second}})
		j := r.place(nil, first, second)
		check(r.script.Add(r.says("done")))
		return func() {
			j.parkedUnreadable()
			if n := r.count("model "); n != 0 {
				t.Errorf("%d model steps were taken", n)
			}
		}
	})
}

// Each run reads the record with its own manifest: what cannot be read for one release does not stop the run of another.
func TestModelIsAskedWithTheManifestOfTheRun(t *testing.T) {
	play(t, 2, 10*time.Minute, nil, func(r *rig) func() {
		var bad [32]byte
		asked := map[[32]byte]bool{}
		r.refuse(func(m port.ManifestRef, _ port.ConnectionRef) error {
			asked[m.Hash] = true
			if m.Hash == bad {
				return port.ErrUnreadable{}
			}
			return nil
		})
		r.add("a", 1, Hooks{})
		old := r.place(nil)
		r.gap = 7 // the manifest of the next run differs
		later := r.place(nil)
		bad = old.rc.Manifest.Hash
		if bad == later.rc.Manifest.Hash {
			t.Fatal("the two runs have one manifest")
		}
		check(r.script.AddFor(later.rc.Run, r.says("done")))
		return func() {
			old.parked(core.ParkDefinitionUnreadable)
			later.ended(core.OutcomeFinished)
			if !asked[bad] || !asked[later.rc.Manifest.Hash] || len(asked) != 2 {
				t.Errorf("the records were asked for with %d manifests", len(asked))
			}
		}
	})
}

// A parked run that is taken up again while the source is away does not take itself for another pair: it parks, and goes
// on with the pair of its last answer once the source answers.
func TestAResumeWhileTheSourceIsAwayParksAgain(t *testing.T) {
	play(t, 2, 20*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil, fake.ModelOpenAI())
		check(r.script.Add(r.says("setprice>a"), r.says(allDone)))
		r.when("park approval", time.Minute, func() {
			j.parked(core.ParkApproval)
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			r.host.Definitions.SetAway(true)
			j.resume()
			r.when("park service_down", time.Second, func() {
				j.parked(core.ParkServiceDown)
				r.host.Definitions.SetAway(false)
				j.resume()
			})
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if n := r.count("model "); n != 2 {
				t.Errorf("%d model steps were taken, want 2", n)
			}
		}
	})
}

// A run whose last answer came from another pair than the first does not go back to the first one because the record of
// that pair cannot be had: it parks, and goes on with the same pair once the record can be had.
func TestAResumeDoesNotFallBackToTheFirstPair(t *testing.T) {
	first, second := fake.ModelOpenAI(), fake.ModelAnthropic()
	for _, c := range []struct {
		name string
		err  error
		why  core.ParkReason
	}{
		{"unreadable", port.ErrUnreadable{}, core.ParkDefinitionUnreadable},
		{"away", port.ErrAway{}, core.ParkServiceDown},
	} {
		t.Run(c.name, func(t *testing.T) {
			play(t, 2, 20*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
				var gone error
				r.refuse(func(_ port.ManifestRef, asked port.ConnectionRef) error {
					if asked == second {
						return gone
					}
					return nil
				})
				life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
				life.m = r.add("a", 1, Hooks{Lifecycle: life})
				j := r.place(nil, first, second)
				check(r.script.Add(fake.Answer{Refuse: port.ErrProviderOff{}}, r.says("setprice>a"), r.says(allDone)))
				r.when("park approval", time.Minute, func() {
					j.parked(core.ParkApproval)
					r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
					gone = c.err
					j.resume()
					r.when("park "+c.why.String(), time.Second, func() {
						j.parked(c.why)
						if n := r.count("model " + first.Model); n != 1 {
							t.Errorf("%d model steps went to the first pair before the repair, want 1", n)
						}
						gone = nil
						j.resume()
					})
				})
				return func() {
					j.ended(core.OutcomeFinished)
					if a, b := r.count("model "+first.Model), r.count("model "+second.Model); a != 1 || b != 2 {
						t.Errorf("%d and %d model steps were taken, want 1 and 2", a, b)
					}
				}
			})
		})
	}
}

// actsAnyway is a hook that asks for the record of another pair and, without it, asks whether the run may still act.
type actsAnyway struct {
	plainContext
	other port.ConnectionRef
	ready *error
}

func (h actsAnyway) BeforeStep(ctx context.Context, r ContextRun) error {
	_, _ = r.Route(ctx, h.other) // the error is left alone on purpose
	*h.ready = r.Ready(0)
	return nil
}

// A run that is about to park for a definition is not ready to act: a compaction asks no model for it.
func TestARunWithoutADefinitionIsNotReady(t *testing.T) {
	first, second := fake.ModelOpenAI(), fake.ModelAnthropic()
	play(t, 2, 5*time.Minute, nil, func(r *rig) func() {
		var ready error
		r.refuse(unreadableFor(second))
		r.add("a", 1, Hooks{Context: actsAnyway{other: second, ready: &ready}})
		j := r.place(nil, first, second)
		check(r.script.Add(r.says("done")))
		return func() {
			j.parkedUnreadable()
			if !undefined(ready) {
				t.Errorf("Ready returned %v, want the error about the definitions", ready)
			}
			if n := r.count("model "); n != 0 {
				t.Errorf("%d model steps were taken", n)
			}
		}
	})
}
