package engine

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// mutePorts is a provider that never answers the request: Step returns only when its context ends.
type mutePorts struct{ rt core.Runtime }

func (m mutePorts) Step(ctx context.Context, _ port.StepRequest) (port.StepStream, error) {
	for ctx.Err() == nil {
		m.rt.Sleep(100 * time.Millisecond)
	}
	return nil, ctx.Err()
}

// dripping sends bytes pieces of one byte, each after wait, and then nothing until its context ends.
type dripping struct {
	rt    core.Runtime
	ctx   context.Context
	bytes int
	wait  time.Duration
}

func (d *dripping) Step(ctx context.Context, _ port.StepRequest) (port.StepStream, error) {
	d.ctx = ctx
	return d, nil
}

func (d *dripping) Read(p []byte) (int, error) {
	until := d.rt.Steady() + d.wait
	for d.ctx.Err() == nil && (d.bytes == 0 || d.rt.Steady() < until) {
		d.rt.Sleep(100 * time.Millisecond)
	}
	if err := d.ctx.Err(); err != nil {
		return 0, err
	}
	d.bytes--
	return 1, nil
}

func (d *dripping) Usage() (port.Usage, bool) { return port.Usage{}, false }
func (d *dripping) Close() error              { return nil }

// simulated runs fn as a task of a simulated runtime.
func simulated(t *testing.T, fn func(rt core.Runtime)) {
	t.Helper()
	w := kernel.New(1)
	rt, done := w.Runtime("a"), false
	rt.Go("test", func() {
		fn(rt)
		done = true
	})
	if err := w.Run(time.Hour); err != nil {
		t.Fatal(err)
	}
	if !done {
		t.Fatal("the step never ended")
	}
}

func wantSilence(t *testing.T, err error, started bool) {
	t.Helper()
	down, ok := errors.AsType[port.ErrProviderDown](err)
	if !ok || down.Started != started || errors.Is(err, context.Canceled) {
		t.Errorf("the error is %v, want a provider that is down, with the answer begun: %t", err, started)
	}
}

// A step ends 120 s after the last thing that the provider said, and not while it says something or while the caller is
// busy with what it said.
func TestIdle(t *testing.T) {
	t.Run("no answer to the request", func(t *testing.T) {
		simulated(t, func(rt core.Runtime) {
			began := rt.Steady()
			_, err := Idle(mutePorts{rt}, rt, 0).Step(context.Background(), port.StepRequest{})
			wantSilence(t, err, false)
			if took := rt.Steady() - began; took < 120*time.Second || took > 121*time.Second {
				t.Errorf("the step ended after %v", took)
			}
		})
	})
	t.Run("a slow answer, and a slow reader", func(t *testing.T) {
		simulated(t, func(rt core.Runtime) {
			began := rt.Steady()
			stream, err := Idle(&dripping{rt: rt, bytes: 4, wait: 50 * time.Second}, rt, time.Minute).
				Step(context.Background(), port.StepRequest{})
			check(err)
			defer stream.Close()
			for i := range 4 {
				if n, err := stream.Read(make([]byte, 8)); n != 1 || err != nil {
					t.Fatalf("piece %d: %d bytes, %v", i, n, err)
				}
				rt.Sleep(10 * time.Minute)
			}
			quiet := rt.Steady()
			_, err = stream.Read(make([]byte, 8))
			wantSilence(t, err, true)
			if took := rt.Steady() - quiet; took < time.Minute || took > 61*time.Second || quiet-began < 40*time.Minute {
				t.Errorf("the silent stream ended after %v", took)
			}
		})
	})
	t.Run("the caller's end stays what it is", func(t *testing.T) {
		simulated(t, func(rt core.Runtime) {
			ctx, cancel := context.WithCancel(context.Background())
			rt.After(5*time.Second, cancel)
			began := rt.Steady()
			_, err := Idle(mutePorts{rt}, rt, 0).Step(ctx, port.StepRequest{})
			if !errors.Is(err, context.Canceled) || rt.Steady()-began > 6*time.Second {
				t.Errorf("the error is %v after %v", err, rt.Steady()-began)
			}
		})
	})
	t.Run("the end of an answer stays what it is", func(t *testing.T) {
		w := &idleStream{caller: context.Background()}
		w.silent.Store(true)
		for _, end := range []error{io.EOF, port.ErrCut{}} {
			if got := w.why(end); got != end {
				t.Errorf("%v became %v", end, got)
			}
		}
	})
}

// The time of the host's Config reaches the model of a run.
func TestConfigModelIdle(t *testing.T) {
	simulated(t, func(rt core.Runtime) {
		e := New(Deps{RT: rt, Model: mutePorts{rt}, Config: Config{ModelIdle: 3 * time.Second}})
		began := rt.Steady()
		_, err := e.d.Model.Step(context.Background(), port.StepRequest{})
		wantSilence(t, err, false)
		if took := rt.Steady() - began; took < 3*time.Second || took > 4*time.Second {
			t.Errorf("the step ended after %v", took)
		}
	})
}

// silent is an answer whose provider says nothing for an hour behind its first part.
func (r *rig) silent(parts ...fake.Part) fake.Answer {
	return fake.Answer{Parts: parts, Gap: time.Hour}
}

// A stream that says nothing is a broken answer like any other: it is withdrawn and the step is asked again (FG31).
func TestSilentStream(t *testing.T) {
	// A call whose arguments did not come to their end, as a provider streams it.
	half := fake.Part{Kind: fake.PartRaw, Text: `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_half",` +
		`"type":"function","function":{"name":"set","arguments":"{\"id\":"}}]}}]}`}
	never := fake.Text("never")
	for name, c := range map[string]struct {
		answer    func(r *rig) fake.Answer
		withdrawn int
	}{
		"before the first byte": {func(r *rig) fake.Answer {
			return fake.Answer{Parts: []fake.Part{never}, Wait: time.Hour}
		}, 0},
		"after text": {func(r *rig) fake.Answer { return r.silent(fake.Text("Half an answer"), never) }, 1},
		"inside the arguments of a call": {func(r *rig) fake.Answer {
			return r.silent(fake.Text("I change it."), half, never)
		}, 1},
		// A break and not a silence: behind reasoning alone there is something to withdraw too.
		"a break behind reasoning alone": {func(r *rig) fake.Answer {
			return fake.Answer{Parts: []fake.Part{fake.Thinking("Let me see.")}, Break: errors.New("the line is dead")}
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 5*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
				ends := r.withdrawn()
				m := r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(c.answer(r), r.says(allDone)))
				return func() {
					j.ended(core.OutcomeFinished)
					if s := m.e.Stats(); s.ModelRetries != 1 || *ends != c.withdrawn {
						t.Errorf("%d tries again, %d answers withdrawn", s.ModelRetries, *ends)
					}
					if r.count("model") != 2 || r.count("call") != 0 || r.count("row") != 0 || r.count("journal answer") != 1 {
						t.Errorf("something of the broken answer was used: %q", r.log)
					}
					if sent := j.sent(); len(sent) != 2 || sent[1] != sent[0] {
						t.Errorf("the requests are %q, want the same one twice", sent)
					}
				}
			})
		})
	}
	t.Run("signs of life only, for longer than the limit", func(t *testing.T) {
		play(t, 3, 10*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
			ends := r.withdrawn()
			m := r.add("a", 1, Hooks{})
			j := r.place(nil)
			ping := fake.Part{Kind: fake.PartRaw, Text: `{"type":"ping"}`}
			check(r.script.Add(fake.Answer{Parts: []fake.Part{ping, ping, ping, ping, fake.Text(allDone)}, Gap: 100 * time.Second}))
			return func() {
				j.ended(core.OutcomeFinished)
				if s := m.e.Stats(); s.ModelRetries != 0 || *ends != 0 || r.count("model") != 1 {
					t.Errorf("%d tries again, %d answers withdrawn: %q", s.ModelRetries, *ends, r.log)
				}
			}
		})
	})
	for name, models := range map[string][]port.ConnectionRef{
		"three times, and another model is there": {fake.ModelOpenAI(), fake.ModelAnthropic()},
		"three times, and no other model":         {fake.ModelOpenAI()},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 10*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
				r.add("a", 1, Hooks{Context: quitting{wait: time.Second, at: 3}})
				j := r.place(nil, models...)
				quiet := r.silent(fake.Text("Half"), never)
				check(r.script.Add(quiet, quiet, quiet))
				if len(models) > 1 {
					check(r.script.Add(r.says(allDone)))
				}
				return func() {
					if len(models) > 1 {
						j.ended(core.OutcomeFinished)
						if got := r.asked(); got != "small-1 small-1 small-1 large-1" {
							t.Errorf("the steps asked %s", got)
						}
						return
					}
					j.parked(core.ParkProviderDown)
					if r.count("model") != 3 || r.count("journal answer") != 0 {
						t.Errorf("the steps asked %s: %q", r.asked(), r.log)
					}
				}
			})
		})
	}
	// The run ends long before the limit on silence would: the simulation stops after one minute.
	t.Run("a person stops the run in the silence", func(t *testing.T) {
		play(t, 3, time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
			r.add("a", 1, Hooks{})
			j := r.place(nil)
			check(r.script.Add(r.silent(fake.Text("Half"), never)))
			r.when("model", 5*time.Second, func() {
				j.send(journal.SignalStop, 1, "")
				j.wake(WakeSignal)
			})
			return func() {
				j.ended(core.OutcomeStopped)
				if r.count("model") != 1 || r.count("call") != 0 {
					t.Errorf("the log is %q", r.log)
				}
			}
		})
	})
}
