package external

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
	"github.com/veyraco/fingers/toolcall"
)

// A loop of ten tool calls completes. Each call is a turn of the journal, the session is mirrored in order, and the loop
// got what a run of the engine's own loop gets.
func TestALoopOfTenCalls(t *testing.T) {
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place(ten("")...)
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce(targets()...)
			if got := r.answers(r.runs[0]); !slices.Equal(got, []int{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 0}) {
				t.Errorf("the answers have %v calls", got)
			}
			if n := len(r.mirrored(r.runs[0])); n != 11 {
				t.Errorf("%d entries were mirrored, want 11", n)
			}
			for i, reply := range r.fake.Replies(rc.Run) {
				if reply.Stop || reply.Result.Status != port.ToolOK {
					t.Errorf("reply %d is %+v", i+1, reply)
				}
			}
			starts := r.fake.Starts()
			if len(starts) != 1 {
				t.Fatalf("the loop was started %d times", len(starts))
			}
			in := starts[0]
			var names []string
			for _, d := range in.Tools {
				names = append(names, d.Name)
			}
			if string(in.Prompt) != orderText || !strings.Contains(string(in.System), "You look after the garden shop.") ||
				in.MaxTurns != 200 || in.Conn != fake.ModelOpenAI() || len(in.Resume) != 0 || !slices.Equal(names, []string{"look", "set"}) {
				t.Errorf("the loop was started with %+v and the prompt %q", in, in.Prompt)
			}
			if r.stops != 0 {
				t.Errorf("a loop that had ended was stopped %d times", r.stops)
			}
		}
	})
}

// The copy dies at any moment: the loop goes on at its worker, the next holder serves it, and no change is made twice.
func TestATakeoverMakesNoChangeTwice(t *testing.T) {
	for name, kill := range map[string]func(r *rig){
		"at any time": func(r *rig) {
			r.later(time.Second+time.Duration(r.w.Seed())*400*time.Millisecond, func() { r.w.Kill("a") })
		},
		"after any entry": func(r *rig) {
			r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(int(r.w.Seed())))
		},
	} {
		t.Run(name, func(t *testing.T) {
			killed := 0
			play(t, 33, 5*time.Minute, tools(), func(r *rig) func() {
				r.add("a", 1)
				r.place(ten("")...)
				kill(r)
				r.later(20*time.Second, func() { r.add("b", 2) })
				return func() {
					if len(r.runs) != 1 {
						t.Fatalf("there were %d attempts", len(r.runs))
					}
					r.ended(r.runs[0], core.OutcomeFinished)
					r.changedOnce(targets()...)
					if n := len(r.mirrored(r.runs[0])); n != 11 {
						t.Errorf("%d entries were mirrored, want 11", n)
					}
					if n := len(r.fake.Starts()); n != 1 {
						t.Errorf("the loop was started %d times", n)
					}
					if r.w.Killed("a") {
						killed++
					}
				}
			})
			if killed < 30 {
				t.Errorf("the copy died in %d of 33 schedules", killed)
			}
		})
	}
}

// A copy that is told to end hands the run over. The loop does not notice.
func TestAHandOver(t *testing.T) {
	play(t, 20, 5*time.Minute, tools(), func(r *rig) func() {
		m := r.add("a", 1)
		r.place(ten("")...)
		r.later(time.Second+time.Duration(r.w.Seed())*500*time.Millisecond, func() {
			r.add("b", 2)
			m.drain()
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce(targets()...)
			if n := len(r.mirrored(r.runs[0])); n != 11 || len(r.runs) != 1 {
				t.Errorf("%d entries were mirrored in %d attempts, want 11 in one", n, len(r.runs))
			}
			if len(r.fake.Starts()) != 1 || r.stops != 0 {
				t.Errorf("the loop was started %d times and stopped %d times", len(r.fake.Starts()), r.stops)
			}
		}
	})
}

// The machine of the worker dies too. The loop goes on from the last mirrored entry when its session knows every change;
// otherwise the attempt ends, and the change rows protect the next one (FG58). The calls of a loop that was started again
// have other ids, as those of a model that is asked again have.
func TestALoopThatDies(t *testing.T) {
	for name, both := range map[string]bool{"alone": false, "with the copy": true} {
		t.Run(name, func(t *testing.T) {
			resumed, again := 0, 0
			play(t, 24, 10*time.Minute, tools(), func(r *rig) func() {
				r.times = Config{Quiet: 20 * time.Second}
				r.add("a", 1)
				rc := r.place(ten("")...)
				r.next = func(run core.RunID) { r.fake.Script(run, ten("second ")...) }
				known := 0
				r.later(2*time.Second+time.Duration(r.w.Seed())*400*time.Millisecond, func() {
					r.w.Kill("worker")
					if both {
						r.w.Kill("a")
					}
					known = len(r.mirrored(r.runs[0]))
					r.newWorker("worker-2")
					r.fake.Script(rc.Run, ten("")...)
				})
				r.later(15*time.Second, func() {
					if both {
						r.add("b", 2)
					}
				})
				return func() {
					last := r.runs[len(r.runs)-1]
					r.ended(last, core.OutcomeFinished)
					r.changedOnce(targets()...)
					if n := len(r.mirrored(last)); n != 11 {
						t.Errorf("%d entries were mirrored, want 11", n)
					}
					if len(r.runs) == 2 {
						r.ended(r.runs[0], core.OutcomeFailed)
						again++
						return
					}
					if starts := r.fake.Starts(); len(starts) == 1 && known > 0 {
						resumed++
						if len(starts[0].Resume) < known {
							t.Errorf("the loop went on from %d entries, and %d were mirrored", len(starts[0].Resume), known)
						}
						if string(starts[0].Prompt) != texts.Get("engine/loop_continues.txt") {
							t.Errorf("nobody said anything, and the loop went on with the prompt %q", starts[0].Prompt)
						}
					}
				}
			})
			if resumed == 0 || again == 0 {
				t.Errorf("the loop went on in %d schedules and a second attempt was needed in %d; want some of both", resumed, again)
			}
		})
	}
}

// A batch of the session is lost on its way. The attempt ends after the tool that runs, and the next attempt makes no change
// again that this one made (FG8, FG58).
func TestALostBatchEndsTheAttempt(t *testing.T) {
	play(t, 5, 10*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		script := ten("")
		script[3].LoseMirror = true // the turn that changes the second target
		r.place(script...)
		r.next = func(run core.RunID) { r.fake.Script(run, ten("second ")...) }
		return func() {
			if len(r.runs) != 2 {
				t.Fatalf("there were %d attempts, want 2", len(r.runs))
			}
			r.ended(r.runs[0], core.OutcomeFailed)
			r.ended(r.runs[1], core.OutcomeFinished)
			r.changedOnce(targets()...)
			// The worker says it with the batch of the turn behind the lost one.
			if got := r.answers(r.runs[0]); !slices.Equal(got, []int{1, 1, 1, 1, 1}) {
				t.Errorf("the first attempt ran the calls %v", got)
			}
			if n := len(r.mirrored(r.runs[0])); n != 3 {
				t.Errorf("%d entries of the first attempt are in the journal, want the 3 before the hole", n)
			}
			if n := len(r.fake.Starts()[1].Resume); n != 0 {
				t.Errorf("the second attempt went on from %d entries of the first", n)
			}
		}
	})
}

// The word that a batch was lost comes while a tool runs: the tool ends, and nothing starts behind it. A batch that comes at
// such a moment without that word counts as lost too, because nobody can say whether it knows the change.
func TestALostBatchDuringACall(t *testing.T) {
	for name, dropped := range map[string]bool{"the worker says so": true, "it came too early": false} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
				r.add("a", 1)
				rc := r.place()
				h := r.hand()
				var during, behind []engine.ExternalResult
				r.later(5*time.Second, func() { during = h.asks(rc, "set>a") })
				r.later(5*time.Second+150*time.Millisecond, func() { _, _ = h.mirrors(rc, 1, dropped, "e2") })
				r.later(5*time.Second+250*time.Millisecond, func() { behind = h.asks(rc, "set>b") })
				return func() {
					r.ended(r.runs[0], core.OutcomeFailed)
					r.changedOnce("a")
					if len(during) != 1 || during[0].Result.Status != port.ToolOK || !during[0].Stop {
						t.Errorf("the call that ran got %+v", during)
					}
					if len(behind) != 1 || string(behind[0].Result.Body) != texts.Get("loop/aborted.txt") || !behind[0].Stop {
						t.Errorf("the call behind it got %+v", behind)
					}
					if n := len(r.mirrored(r.runs[0])); n != 0 || r.stops != 1 {
						t.Errorf("%d entries are in the journal, and the worker was stopped %d times", n, r.stops)
					}
				}
			})
		})
	}
}

// ringer is a run that can only be rung.
type ringer struct{ engine.ExternalRun }

func (ringer) Ring() {}

// Whether a batch came beside a call is settled when it comes, and not when the run looks at the call. One that names the call as
// open says itself what it does not know.
func TestABatchBesideACallThatHasNotBegun(t *testing.T) {
	for name, look := range map[string]bool{"the call waits": false, "the run has just taken it": true} {
		for _, open := range [][]string{nil, {"b"}, {"b", "a"}} {
			l := &loop{run: ringer{}, id: "1-2"}
			check(l.post(&request{start: "1-2", call: &engine.ExternalCall{ID: "a", Tool: "set"}}))
			if look {
				l.next()
			}
			check(l.post(&request{start: "1-2", batch: &batch{ExternalBatch: engine.ExternalBatch{Sequence: 1, OpenCallIDs: open}}}))
			if l.dropped() != !slices.Contains(open, "a") {
				t.Errorf("%s: that the batch with the open calls %q is lost is %t", name, open, l.dropped())
			}
		}
	}
}

// A call with an id that has a result gets that result and runs nothing: at once, much later, and at the next holder.
func TestARepeatedCallGetsTheFirstResult(t *testing.T) {
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		var got []engine.ExternalResult
		r.later(5*time.Second, func() {
			got = append(got, h.asks(rc, "set>a", "set>a")...)
			got = append(got, h.asks(rc, "set>a")...)
			h.asks(rc, "look>b")
			got = append(got, h.asks(rc, "set>a")...)
			r.w.Kill("a")
			r.add("b", 2)
			h.rt.Sleep(40 * time.Second)
			got = append(got, h.asks(rc, "set>a")...)
			h.ends(rc, fake.ExternalFinished, "All records agree.")
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("a")
			if len(got) != 5 || got[0].Result.Status != port.ToolOK || got[0].Stop {
				t.Fatalf("the calls got %+v", got)
			}
			for i, g := range got {
				if !reflect.DeepEqual(g, got[0]) {
					t.Errorf("answer %d is %+v, the first was %+v", i+1, g, got[0])
				}
			}
			if a := r.answers(r.runs[0]); !slices.Equal(a, []int{1, 1, 0}) {
				t.Errorf("the answers have %v calls", a)
			}
		}
	})
}

// The copy dies before the first of two calls has run. The loop still waits for both and repeats them in the other order: both
// run, each once.
func TestATakeoverWithCallsInParallel(t *testing.T) {
	play(t, 8, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(3)) // the answer entry with the first call
		var first, second []engine.ExternalResult
		r.later(5*time.Second, func() { h.sends(rc, "set>a") })
		r.later(5*time.Second+50*time.Millisecond, func() { h.sends(rc, "set>b") })
		r.later(6*time.Second, func() { r.add("b", 2) })
		r.later(50*time.Second, func() { second = h.asks(rc, "set>b") })
		r.later(50*time.Second+50*time.Millisecond, func() { first = h.asks(rc, "set>a") })
		r.later(55*time.Second, func() { h.ends(rc, fake.ExternalFinished, "All records agree.") })
		return func() {
			if !r.w.Killed("a") {
				t.Fatal("the copy did not die")
			}
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("a", "b")
			for _, got := range [][]engine.ExternalResult{first, second} {
				if len(got) != 1 || got[0].Result.Status != port.ToolOK || got[0].Stop {
					t.Errorf("a call got %+v", got)
				}
			}
			if n := len(h.starts); n != 1 {
				t.Errorf("the loop was started %d times", n)
			}
		}
	})
}

// A notice that a hook gives during a call reaches the loop with the result of the call, also when the call is repeated and
// at the next holder.
func TestANoticeComesWithTheResult(t *testing.T) {
	const notice = "The sandbox is a new one."
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		r.calls = gives{notice}
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		var got []engine.ExternalResult
		r.later(5*time.Second, func() {
			got = append(got, h.asks(rc, "set>a")...)
			got = append(got, h.asks(rc, "set>a")...)
			r.w.Kill("a")
			r.add("b", 2)
			h.rt.Sleep(40 * time.Second)
			got = append(got, h.asks(rc, "set>a")...)
			h.ends(rc, fake.ExternalFinished, "All records agree.")
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("a")
			if len(got) != 3 {
				t.Fatalf("there were %d answers", len(got))
			}
			for i, g := range got {
				if body := string(g.Result.Body); !strings.HasSuffix(body, "\n\n"+notice) || !reflect.DeepEqual(g, got[0]) {
					t.Errorf("answer %d is %q, the first was %q", i+1, body, got[0].Result.Body)
				}
			}
			if n := r.notices(r.runs[0]); !slices.Equal(n, []string{notice}) {
				t.Errorf("the journal has the notices %q", n)
			}
		}
	})
}

// The session does not hold the result with a notice, and the loop goes away. The next one is told the notice.
func TestANoticeThatTheSessionDoesNotHold(t *testing.T) {
	const notice = "The sandbox is a new one."
	play(t, 3, 5*time.Minute, tools(), func(r *rig) func() {
		r.calls, r.times = gives{notice}, Config{Quiet: 20 * time.Second}
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		r.later(5*time.Second, func() {
			h.asks(rc, "look>a")
			if _, err := h.Mirror(context.Background(), rc, fake.MirrorBatch{
				Start: h.id(), Sequence: 1, Entries: [][]byte{[]byte("e1")}, OpenCalls: []string{"look>a"},
			}); err != nil {
				t.Errorf("the batch got %v", err)
			}
			h.runs = false
			h.rt.Sleep(time.Minute)
			h.ends(rc, fake.ExternalFinished, "All records agree.")
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			if n := len(h.starts); n != 2 || string(h.starts[n-1].Prompt) != notice {
				t.Errorf("the loop was started %d times, the last time with %q", n, h.starts[n-1].Prompt)
			}
			if n := r.notices(r.runs[0]); !slices.Equal(n, []string{notice}) {
				t.Errorf("the journal has the notices %q", n)
			}
		}
	})
}

// Calls that wait at the same moment run as the calls of one answer do, and batches are stored once and without a gap.
func TestWhatTheWorkerSends(t *testing.T) {
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		r.later(5*time.Second, func() { h.asks(rc, "set>a") })
		r.later(5*time.Second+200*time.Millisecond, func() { h.asks(rc, "look>1", "look>2", "look>3") })
		r.later(10*time.Second, func() {
			// Behind a gap the answer is the number of the last stored batch, and no error.
			if n, err := h.mirrors(rc, 2, false, "later"); n != 0 || err != nil {
				t.Errorf("batch 2 before batch 1 was answered with %d, %v", n, err)
			}
			for range 2 {
				if n, err := h.mirrors(rc, 1, false, "e1", "e2"); n != 1 || err != nil {
					t.Errorf("batch 1 was answered with %d, %v", n, err)
				}
			}
			if n, err := h.mirrors(rc, 3, false, "later"); n != 1 || err != nil {
				t.Errorf("batch 3 before batch 2 was answered with %d, %v", n, err)
			}
			if n, err := h.mirrors(rc, 2, false, "e3"); n != 2 || err != nil {
				t.Errorf("batch 2 was answered with %d, %v", n, err)
			}
			// A stored batch that comes once more beside a call has nothing new, so nothing is lost.
			h.rt.Go("late", func() {
				h.rt.Sleep(150 * time.Millisecond)
				if n, err := h.mirrors(rc, 2, false, "e3"); n != 2 || err != nil {
					t.Errorf("batch 2 was answered with %d, %v", n, err)
				}
			})
			if got := h.asks(rc, "look>4"); got[0].Stop {
				t.Error("a repeated batch ended the loop")
			}
			_, err := r.copies[0].e.ExternalToolCall(context.Background(), rc.Org, rc.Run, engine.ExternalCall{
				Origin: port.OriginSandboxScript, ID: "s1", Tool: "look", Arguments: []byte(arguments("4")),
			})
			if !errors.Is(err, engine.ErrNoCommand) {
				t.Errorf("the call of a script got %v", err)
			}
			h.ends(rc, fake.ExternalFinished, "")
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			if a := r.answers(r.runs[0]); !slices.Equal(a, []int{1, 3, 1, 0}) {
				t.Errorf("the answers have %v calls", a)
			}
			if got := r.mirrored(r.runs[0]); len(got) != 3 || string(got[0])+string(got[1])+string(got[2]) != "e1e2e3" {
				t.Errorf("the journal has the entries %q", got)
			}
		}
	})
}

// A batch behind a gap covers no call. The change before it stays uncovered, so when the loop is gone no other one is started,
// which would make the change again.
func TestABatchBehindAGapCoversNothing(t *testing.T) {
	for sequence, want := range map[uint64]int{1: 2, 2: 1} { // the starts of loops
		play(t, 3, 5*time.Minute, tools(), func(r *rig) func() {
			r.add("a", 1)
			rc := r.place()
			h := r.hand()
			r.later(5*time.Second, func() {
				h.asks(rc, "set>a")
				if n, err := h.mirrors(rc, sequence, false, "e1"); n != 2-sequence || err != nil {
					t.Errorf("batch %d was answered with %d, %v", sequence, n, err)
				}
				h.ends(rc, fake.ExternalStopped, "")
			})
			return func() {
				if n := len(h.starts); n != want {
					t.Errorf("batch %d: %d loops were started, want %d", sequence, n, want)
				}
			}
		})
	}
}

// A stop ends the run at once: the worker is told, and no call starts any more.
func TestStop(t *testing.T) {
	play(t, 8, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		r.place(ten("")...)
		calls := 0
		r.later(4*time.Second+time.Duration(r.w.Seed())*200*time.Millisecond, func() { r.signal(r.runs[0], journal.SignalStop, "") })
		r.later(9*time.Second, func() { calls = len(r.answers(r.runs[0])) })
		return func() {
			r.ended(r.runs[0], core.OutcomeStopped)
			if n := len(r.answers(r.runs[0])); n != calls || n == 0 || n > 8 {
				t.Errorf("%d calls ran, %d of them soon after the stop", n, calls)
			}
			if r.stops != 1 {
				t.Errorf("the worker was stopped %d times", r.stops)
			}
		}
	})
}

// A worker that did not hear the stop is told again: once the run has ended, nothing else would tell it.
func TestAStopThatIsNotHeard(t *testing.T) {
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		r.place()
		h := r.hand()
		h.deaf = 2
		r.later(5*time.Second, func() { r.signal(r.runs[0], journal.SignalStop, "") })
		return func() {
			r.ended(r.runs[0], core.OutcomeStopped)
			if h.runs || r.stops != 3 {
				t.Errorf("the worker was told %d times, and the loop runs: %t", r.stops, h.runs)
			}
		}
	})
}

// An emergency stop acts at the next call: nothing runs, the loop is told to end, and the run waits.
func TestEmergencyStop(t *testing.T) {
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place(ten("")...)
		calls := 0
		r.later(5*time.Second, func() {
			calls = len(r.answers(r.runs[0]))
			r.host.Definitions.Stop(fake.AgentGardener, "it misbehaves")
		})
		return func() {
			if row, _ := r.db.Run(rc.Org, rc.Run); row.State != core.RunParked || row.ParkReason != core.ParkEmergencyStop {
				t.Errorf("the run is %s for %s", row.State, row.ParkReason)
			}
			if n := len(r.answers(r.runs[0])); n > calls+1 || n == 0 { // one can have been on its way
				t.Errorf("%d calls ran, %d of them before the stop", n, calls)
			}
			if replies := r.fake.Replies(rc.Run); !replies[len(replies)-1].Stop {
				t.Error("the loop was not told to end")
			}
		}
	})
}

// The limits of the run act at each call: the answer says that the loop must end, and the run closes with the limit.
func TestLimits(t *testing.T) {
	same := func(n int) (out []fake.ExternalTurn) {
		for i := range n {
			next := turn("", "look>a")
			next.Calls[0].ID = string(rune('a' + i))
			out = append(out, next)
		}
		return append(out, done())
	}
	for name, c := range map[string]struct {
		config engine.Config
		script []fake.ExternalTurn
		calls  int
		stop   bool
	}{
		"the same call again and again": {script: same(9), calls: 5, stop: true},
		"the turns":                     {config: engine.Config{Turns: 3}, script: ten(""), calls: 3},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 5*time.Minute, tools(), func(r *rig) func() {
				r.config = c.config
				r.add("a", 1)
				rc := r.place(c.script...)
				return func() {
					r.ended(r.runs[0], core.OutcomeLimit)
					replies := r.fake.Replies(rc.Run)
					if len(replies) != c.calls || replies[len(replies)-1].Stop != c.stop {
						t.Errorf("the replies are %+v", replies)
					}
				}
			})
		})
	}
}

// A message of a person ends the loop as soon as its session knows every change, and the loop goes on with the message.
func TestSteer(t *testing.T) {
	play(t, 8, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		r.place(ten("")...)
		r.later(4*time.Second+time.Duration(r.w.Seed())*200*time.Millisecond, func() {
			r.signal(r.runs[0], journal.SignalSteer, "Look at the autumn too.")
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce(targets()...)
			starts := r.fake.Starts()
			if len(starts) != 2 || string(starts[1].Prompt) != "Look at the autumn too." || len(starts[1].Resume) == 0 {
				t.Errorf("the loop was started %d times, the last time with %q", len(starts), starts[len(starts)-1].Prompt)
			}
			if n := len(r.mirrored(r.runs[0])); n != 11 {
				t.Errorf("%d entries were mirrored, want 11", n)
			}
		}
	})
}

// A message of a person ends the loop while a second call waits behind the first. That call does not start: its change would be
// one that the session does not know, and the attempt would end for it.
func TestSteerWithCallsInParallel(t *testing.T) {
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		var first, second, third []engine.ExternalResult
		r.later(2*time.Second, func() { r.signal(r.runs[0], journal.SignalSteer, "Look at the autumn too.") })
		r.later(8*time.Second, func() { first = h.asks(rc, "look>1") })
		r.later(8*time.Second+100*time.Millisecond, func() { second = h.asks(rc, "set>2") })
		r.later(10*time.Second, func() { h.ends(rc, fake.ExternalStopped, "") })
		r.later(15*time.Second, func() {
			third = h.asks(rc, "set>3")
			_, _ = h.mirrors(rc, 1, false, "e1")
			h.ends(rc, fake.ExternalFinished, "All records agree.")
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("3")
			if len(first) != 1 || first[0].Result.Status != port.ToolOK || !first[0].Stop {
				t.Errorf("the call that ran got %+v", first)
			}
			if len(second) != 1 || string(second[0].Result.Body) != texts.Get("loop/aborted.txt") || !second[0].Stop {
				t.Errorf("the call behind it got %+v", second)
			}
			if len(third) != 1 || third[0].Result.Status != port.ToolOK || third[0].Stop {
				t.Errorf("the call of the next loop got %+v", third)
			}
			if len(h.starts) != 2 || !strings.HasSuffix(string(h.starts[1].Prompt), "Look at the autumn too.") {
				t.Errorf("the loop was started %d times, the last time with %q", len(h.starts), h.starts[len(h.starts)-1].Prompt)
			}
		}
	})
}

// The proof decides whether the job is done. A loop that ends too early goes on with what is missing, also when the copy dies
// before it has asked for the proof, or when it has written the next start and nobody has heard of it.
func TestTheProofDecides(t *testing.T) {
	for name, c := range map[string]struct {
		point string // where the first copy dies
		nth   int
	}{
		"on one copy": {}, "on two": {"engine/journaled", 7}, // the seventh entry is the last text of the loop
		"on two, around the start": {"external/Start", 2},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 5*time.Minute, tools(), func(r *rig) func() {
				check(r.host.Proofs.Set("done", port.ProofResult{State: port.ProofMissing, Points: []string{"the autumn"}}, proved()))
				r.add("a", 1)
				r.place(turn("", "look>a"), done(), turn("", "set>b"), done())
				if c.nth > 0 {
					r.w.OnPoint("a", c.point, kernel.KillHere().OnlyNth(c.nth))
					r.later(10*time.Second, func() { r.add("b", 2) })
				}
				return func() {
					r.ended(r.runs[0], core.OutcomeFinished)
					r.changedOnce("b")
					starts := r.fake.Starts()
					if len(starts) != 2 || string(starts[1].Prompt) != "Not done yet: the autumn" || len(starts[1].Resume) != 2 {
						t.Errorf("the loop was started %d times, the last time with %q", len(starts), starts[len(starts)-1].Prompt)
					}
					// The life cycle counts in the journal how often it sent the run back.
					if got := r.notices(r.runs[0]); !slices.Equal(got, []string{"Not done yet: the autumn"}) {
						t.Errorf("the journal has the notices %q", got)
					}
				}
			})
		})
	}
}

// A loop that is started again runs, and the engine does not know it: the answer to the start was lost, or the copy died with
// it. The loop is served all the same.
func TestARestartThatNobodyHeardOf(t *testing.T) {
	for name, fault := range map[string]kernel.Fault{"the answer is lost": kernel.Fail(), "the copy dies": kernel.KillHere()} {
		t.Run(name, func(t *testing.T) {
			play(t, 8, 5*time.Minute, tools(), func(r *rig) func() {
				check(r.host.Proofs.Set("done", port.ProofResult{State: port.ProofMissing, Points: []string{"the autumn"}}, proved()))
				r.add("a", 1)
				r.place(turn("", "look>a"), done(), turn("", "set>b"), done())
				r.w.OnPoint("a", "external/Start/answer", fault.OnlyNth(2))
				r.later(10*time.Second, func() {
					if r.w.Killed("a") {
						r.add("b", 2)
					}
				})
				return func() {
					r.ended(r.runs[0], core.OutcomeFinished)
					r.changedOnce("b")
					if n := len(r.fake.Starts()); n != 2 || len(r.runs) != 1 {
						t.Errorf("the loop was started %d times in %d attempts, want twice in one", n, len(r.runs))
					}
					if n := len(r.mirrored(r.runs[0])); n != 4 {
						t.Errorf("%d entries were mirrored, want 4", n)
					}
				}
			})
		})
	}
}

// The answer to the report of an end was lost, and so was the first start behind it. The worker reports the old end once more,
// and it is not taken for the end of the new loop.
func TestAnOldEndIsReportedAgain(t *testing.T) {
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		check(r.host.Proofs.Set("done", port.ProofResult{State: port.ProofMissing, Points: []string{"the autumn"}}, proved()))
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		r.later(5*time.Second, func() {
			_, _ = h.mirrors(rc, 1, false, "e1")
			old := fake.ExternalEnd{Start: h.id(), Outcome: fake.ExternalFinished, FinalText: "I am done."}
			h.lost = 1
			h.ends(rc, old.Outcome, old.FinalText)
			h.rt.Sleep(10 * time.Second)
			if err := h.End(context.Background(), rc, old); !errors.Is(err, port.ErrOldStart) {
				t.Errorf("the old end got the answer %v", err)
			}
			h.rt.Sleep(10 * time.Second)
			h.asks(rc, "set>b")
			_, _ = h.mirrors(rc, 2, false, "e2")
			h.ends(rc, fake.ExternalFinished, "All records agree.")
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("b")
			if len(h.starts) != 2 {
				t.Errorf("the loop was started %d times, want 2", len(h.starts))
			}
		}
	})
}

// A call that needs a person parks the run when nobody answers. The yes brings the run back, the loop goes on from its
// mirrored entries, and the call runs once. What the life cycle says before the loop starts stands in its prompt.
func TestApproval(t *testing.T) {
	price := tool("price", core.EffectRepeatableWithKey, 0)
	price.AskPerson = true
	play(t, 3, 30*time.Minute, append(tools(), price), func(r *rig) func() {
		r.resumed = "A person has said yes."
		r.add("a", 1)
		rc := r.place(turn("", "look>a"), turn("", "price>b"), done())
		yes := core.DigestOf("price", []byte(arguments("b")))
		r.later(15*time.Minute, func() {
			if row, _ := r.db.Run(rc.Org, rc.Run); row.State != core.RunParked || row.ParkReason != core.ParkApproval {
				t.Errorf("the run is %s for %s", row.State, row.ParkReason)
			}
			r.approve = []core.Digest{yes}
			r.host.Tools.Approve(rc, port.ToolPlan{Digest: yes})
			check(r.db.ResumeRun(rc.Org, rc.Run, rc.Handle))
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("b")
			replies := r.fake.Replies(rc.Run)
			if len(replies) != 3 || !replies[1].Stop || replies[2].Stop || replies[2].Result.Status != port.ToolOK {
				t.Errorf("the replies are %+v", replies)
			}
			if starts := r.fake.Starts(); len(starts) != 2 || len(starts[1].Resume) != 1 || string(starts[1].Prompt) != r.resumed {
				t.Errorf("the loop was started %d times, the last time with %q", len(starts), starts[len(starts)-1].Prompt)
			}
		}
	})
}

// watching reads the flags of the run after each call, as a hook does. From the first call on it also reads them from a goroutine
// that the simulator does not know, so nothing puts these reads and the writes of the run into an order: the race detector sees
// every place where the run does not do it itself.
type watching struct {
	seen  []runstate.Flags // after each call
	over  atomic.Bool
	reads sync.WaitGroup
	back  bool // a flag was taken back; read it when reads has ended
}

func (*watching) Before(context.Context, engine.Run, toolcall.Planned) (*engine.Refusal, error) {
	return nil, nil
}

func (w *watching) After(_ context.Context, r engine.Run, _ toolcall.Planned, result port.ToolResult) (port.ToolResult, error) {
	if w.seen = append(w.seen, r.Flags()); len(w.seen) == 1 {
		w.reads.Add(1)
		go func() {
			defer w.reads.Done()
			for last := (runstate.Flags{}); !w.over.Load(); runtime.Gosched() {
				now := r.Flags()
				w.back = w.back || !now.Holds(last)
				last = now
			}
		}()
	}
	return result, nil
}

// What a run has read can be asked for at any moment, also while calls of its loop run side by side (FG51). It is known from the
// moment at which the results are noted, and nothing of it is ever taken back.
func TestFlagsWhileCallsRunSideBySide(t *testing.T) {
	look := tool("look", core.EffectReads, 300*time.Millisecond)
	look.Do = func(arguments []byte) port.ToolResult {
		var in struct{ ID string }
		check(json.Unmarshal(arguments, &in))
		return port.ToolResult{Body: []byte("ok"), Private: in.ID == "0", Hosts: []string{in.ID + ".example"}}
	}
	play(t, 3, 5*time.Minute, []fake.Tool{look}, func(r *rig) func() {
		w := &watching{}
		r.calls = w
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		r.later(5*time.Second, func() { h.sends(rc, "look>0") })
		r.later(5*time.Second+100*time.Millisecond, func() { // both wait for the first call, so they run together
			h.asks(rc, "look>1", "look>2")
			h.asks(rc, "look>3")
			h.ends(rc, fake.ExternalFinished, "All records agree.")
		})
		return func() {
			w.over.Store(true)
			w.reads.Wait()
			r.ended(r.runs[0], core.OutcomeFinished)
			if got := r.answers(r.runs[0]); !slices.Equal(got, []int{1, 2, 1, 0}) {
				t.Errorf("the answers have %v calls", got)
			}
			first := []string{"0.example"}
			want := [][]string{nil, first, first, {"0.example", "1.example", "2.example"}}
			if len(w.seen) != len(want) {
				t.Fatalf("the hook saw %d calls", len(w.seen))
			}
			for i, got := range w.seen {
				if slices.Sort(got.Hosts); got.PrivateRead != (i > 0) || !slices.Equal(got.Hosts, want[i]) {
					t.Errorf("after call %d the flags are %+v, want the hosts %v", i, got, want[i])
				}
			}
			if w.back {
				t.Error("a flag was taken back")
			}
		}
	})
}

// A call of an external loop that placed a sub-job parks the run, like one of the engine's own loop. While the sub-job is open
// the run parks again when it gets its place back, without a start of the loop, and when the sub-job has ended the loop is told
// once (FG49).
func TestALoopWaitsForItsSubJob(t *testing.T) {
	child := core.OrderID{0xc1}
	order := tool("order", core.EffectRepeatableWithKey, 0)
	order.Do = func([]byte) port.ToolResult { return port.ToolResult{Body: []byte("placed"), WaitFor: child} }
	play(t, 3, 30*time.Minute, append(tools(), order), func(r *rig) func() {
		r.add("a", 1)
		places := turn("", "order>a")
		places.MirrorsLast = true // or the next start would not know that the order was placed, and the attempt would end
		rc := r.place(places, done())
		check(r.db.AddOrder(runstate.OrderRow{
			Org: rc.Org, ID: child, ParentOrder: rc.Order, ParentRun: rc.Run, RootOrder: rc.Order, Depth: 1, State: core.OrderQueued,
		}))
		r.later(10*time.Minute, func() {
			r.parkedFor(rc, core.ParkSubJob)
			check(r.db.ResumeRun(rc.Org, rc.Run, rc.Handle))
		})
		r.later(15*time.Minute, func() {
			r.parkedFor(rc, core.ParkSubJob)
			if starts := r.fake.Starts(); len(starts) != 1 {
				t.Errorf("the loop was started %d times while the sub-job is open", len(starts))
			}
			check(r.db.MoveOrder(rc.Org, child, core.OrderCancelled))
			must(r.db.WakeParent(rc.Org, rc.Order))
			check(r.db.ResumeRun(rc.Org, rc.Run, rc.Handle))
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("a")
			if parks, starts := r.parks(r.runs[0]), len(r.fake.Starts()); parks != 2 || starts != 2 {
				t.Errorf("%d parks and %d starts, want two of each", parks, starts)
			}
			told := 0
			for _, text := range r.notices(r.runs[0]) {
				if text == texts.Get("engine/sub_job_ended.txt") {
					told++
				}
			}
			if told != 1 {
				t.Errorf("the loop was told %d times that its sub-jobs ended", told)
			}
		}
	})
}
