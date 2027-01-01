package engine

import (
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// A reset time comes from outside: it is never taken as a time in the past, at once, or out of sight.
func TestWhenARunLooksAtItsPlanAgain(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		resets time.Time
		wait   time.Duration
	}{
		"no time":     {wait: time.Hour},
		"past":        {resets: now.Add(-48 * time.Hour), wait: time.Hour},
		"now":         {resets: now, wait: time.Hour},
		"nearly now":  {resets: now.Add(time.Millisecond), wait: time.Minute},
		"in hours":    {resets: now.Add(3 * time.Hour), wait: 3 * time.Hour},
		"in a week":   {resets: now.Add(7 * 24 * time.Hour), wait: 7 * 24 * time.Hour},
		"next month":  {resets: now.Add(31 * 24 * time.Hour), wait: 8 * 24 * time.Hour},
		"never, near": {resets: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), wait: 8 * 24 * time.Hour},
	} {
		if got := planDue(now, c.resets).Sub(now); got != c.wait {
			t.Errorf("%s: the run waits %v, want %v", name, got, c.wait)
		}
	}
}

// A used-up plan parks the run of a job with the time at which it goes on, although the run has another model. It goes on
// when it has its place again, and the refused step was no turn and no second entry.
func TestARunWaitsUntilThePlanResets(t *testing.T) {
	both := []port.ConnectionRef{fake.ModelOpenAI(), fake.ModelAnthropic()}
	for name, c := range map[string]struct {
		in   time.Duration // the reset time after the start; zero: the provider does not say
		wait time.Duration
	}{
		"with a reset time": {in: 3 * time.Hour, wait: 3 * time.Hour},
		"without one":       {wait: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 5*time.Hour, []fake.Tool{looks(2 * time.Second)}, func(r *rig) func() {
				m := r.add("a", 1, Hooks{})
				j := r.place(nil, both...)
				refusal := port.ErrCapReached{Plan: true}
				var start, due time.Time
				rt := r.w.Runtime("platform")
				rt.Go("platform", func() {
					start = m.rt.Now()
					if c.in > 0 {
						refusal.ResetsAt = start.Add(c.in)
					}
					check(r.script.Add(r.says("look>a"), fake.Answer{Refuse: refusal}, r.says(allDone)))
					j.wake(WakeSignal)
					for j.row().State != core.RunParked {
						rt.Sleep(time.Second)
					}
					j.parked(core.ParkModelConnection)
					due = j.row().DueAt
					rt.Sleep(due.Sub(rt.Now()))
					j.resume()
				})
				return func() {
					j.ended(core.OutcomeFinished)
					if wait := due.Sub(start); wait < c.wait || wait > c.wait+time.Minute {
						t.Errorf("the run waits %v, want %v", wait, c.wait)
					}
					if got := j.kinds(); got != "open answer results park open answer close" {
						t.Fatalf("the journal is %s", got)
					}
					park := must(journal.DecodeBody(journal.KindPark, j.entries()[3].Body)).(*journalv1.Park)
					if !park.GetDueAt().AsTime().Equal(due) {
						t.Errorf("the entry says %v, the row %v", park.GetDueAt().AsTime(), due)
					}
					if n := r.count("model "); n != 3 {
						t.Errorf("%d model steps, want 3", n)
					}
				}
			})
		})
	}
}

// A renewed credential is repeated once, at once, on the same model and under the same call; the repeat is no further turn.
// A second renewal for the same step is a refused credential, and so is one after the answer had begun: never a loop.
func TestARenewedCredentialIsRepeatedOnce(t *testing.T) {
	both := []port.ConnectionRef{fake.ModelOpenAI(), fake.ModelAnthropic()}
	renewed := fake.Answer{Refuse: port.ErrRenewed{}}
	for name, c := range map[string]struct {
		script []fake.Answer
		parks  bool
		fails  bool // the answer had begun: it is broken, and the run ends with a refused credential
		steps  int
	}{
		"once":  {script: []fake.Answer{renewed, {Parts: []fake.Part{fake.Text(allDone)}}}, steps: 2},
		"twice": {script: []fake.Answer{renewed, renewed, renewed}, parks: true, steps: 2},
		"after the beginning": {script: []fake.Answer{
			{Parts: []fake.Part{fake.Text("half")}, Break: port.ErrRenewed{Started: true}}, renewed,
		}, fails: true, steps: 1},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, time.Minute, nil, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil, both...)
				check(r.script.Add(c.script...))
				return func() {
					sent := r.script.Requests()
					if len(sent) != c.steps {
						t.Fatalf("%d model steps, want %d", len(sent), c.steps)
					}
					if c.parks {
						j.parked(core.ParkModelConnection)
						if !j.row().DueAt.IsZero() {
							t.Errorf("the run waits until %v for a refused credential", j.row().DueAt)
						}
						return
					}
					if c.fails {
						if n := r.count("fail 3 0 model step: the provider does not take the credential"); n != 1 {
							t.Errorf("%d runs ended for a refused credential, want 1", n)
						}
						return
					}
					j.ended(core.OutcomeFinished)
					// At once: an answer has little time, and the shortest wait before a busy provider is half a second.
					if gap := r.sentAt[1] - r.sentAt[0]; gap >= time.Second/2 {
						t.Errorf("the repeat was sent %v after the first try", gap)
					}
					first, again := sent[0], sent[1]
					if again.Call != first.Call || again.Try != first.Try+1 || again.Conn != first.Conn {
						t.Errorf("the repeat is call %s try %d on %s", again.Call, again.Try, again.Conn.Model)
					}
					if got := j.kinds(); got != "open answer close" {
						t.Errorf("the journal is %s", got)
					}
				}
			})
		})
	}
}
