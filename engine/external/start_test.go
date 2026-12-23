package external

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// The example of docs/architecture/external-loop.md. The first copy dies with a call that it has not sent, and the loop dies with
// its worker. The second copy starts a loop, and dies or stands still at one of the places around that start. The loop asks for
// the same change under a new id. Wherever it happened, the change is made once. A start of the second copy that comes late is
// refused by the worker; when it comes before the start of the third copy, its loop runs and the engine refuses it.
func TestTwoCopiesDieAndTheChangeIsMadeOnce(t *testing.T) {
	for name, c := range map[string]struct {
		point string
		fault kernel.Fault
		third time.Duration // how long the start of the third copy takes to the worker
	}{
		"before the entry of the start":   {"engine/journaled", kernel.KillHere(), 0}, // the first entry closes the old call
		"between the entry and the start": {"external/Start", kernel.KillHere(), 0},
		"after the start":                 {"external/Start/answer", kernel.KillHere(), 0},
		"the start comes late":            {"external/Start", kernel.FreezeHere(time.Minute), 0},
		"the late start comes first":      {"external/Start", kernel.FreezeHere(time.Minute), 45 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			old := 0 // loops of the second copy that ran although the third had written its start
			play(t, 8, 5*time.Minute, tools(), func(r *rig) func() {
				if c.third > 0 {
					r.times.CallFor = 2 * time.Minute
					r.w.OnPoint("c", "external/Start", kernel.Delay(c.third).OnlyNth(1))
				}
				r.add("a", 1)
				rc := r.place(turn("", "set>a"), done())
				r.w.OnPoint("a", "tools/Execute", kernel.KillHere())
				r.w.OnPoint("b", c.point, c.fault.OnlyNth(1))
				r.later(5*time.Second, func() {
					r.w.Kill("worker")
					r.newWorker("worker-2")
					r.fake.Script(rc.Run, turn("again ", "set>a"), done())
					r.add("b", 2)
				})
				r.later(40*time.Second, func() { r.add("c", 3) })
				return func() {
					if !r.w.Killed("a") {
						t.Error("the first copy did not die")
					}
					if len(r.runs) != 1 {
						t.Fatalf("there were %d attempts", len(r.runs))
					}
					r.ended(r.runs[0], core.OutcomeFinished)
					r.changedOnce("a")
					n := len(r.fake.Starts())
					if n == 2 {
						old++
					}
					if n > 2 || n == 2 && c.third == 0 {
						t.Errorf("the second worker started %d loops", n)
					}
				}
			})
			if c.third > 0 && old == 0 { // a copy that learns first that it lost the run sends nothing
				t.Error("the late start came first in no schedule")
			}
		})
	}
}

// The first copy dies when the change was made, and the loop with it, before a batch had the result. A loop that goes on would
// make the change again, so the attempt ends as soon as the worker says that no loop runs, and the next one gets the result of
// the first (FG58).
func TestAMadeChangeEndsTheAttemptAtOnce(t *testing.T) {
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		r.place(turn("", "set>a"), done())
		r.next = func(run core.RunID) { r.fake.Script(run, turn("second ", "set>a"), done()) }
		r.w.OnPoint("a", "tools/Execute/answer", kernel.KillHere())
		r.later(5*time.Second, func() {
			r.w.Kill("worker")
			r.newWorker("worker-2")
			r.add("b", 2)
		})
		return func() {
			if len(r.runs) != 2 {
				t.Fatalf("there were %d attempts, want 2", len(r.runs))
			}
			r.ended(r.runs[0], core.OutcomeFailed)
			r.ended(r.runs[1], core.OutcomeFinished)
			r.changedOnce("a")
		}
	})
}

// price returns a tool whose calls need the yes of a person.
func price() fake.Tool {
	out := tool("price", core.EffectRepeatableWithKey, 0)
	out.AskPerson = true
	return out
}

// A person has said yes, the copy starts the loop again and dies. The next copy knows the yes: nobody is asked twice. The call
// that the run had parked with never ran, so it has not used the yes.
func TestAYesIsKnownToTheNextCopy(t *testing.T) {
	play(t, 3, 40*time.Minute, append(tools(), price()), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place(turn("", "look>a"), turn("", "price>b"), done())
		yes := core.DigestOf("price", []byte(arguments("b")))
		r.w.OnPoint("a", "external/Start/answer", kernel.KillHere().OnlyNth(2))
		r.later(15*time.Minute, func() {
			r.approve = []core.Digest{yes}
			r.host.Tools.Approve(rc, port.ToolPlan{Digest: yes})
			check(r.db.ResumeRun(rc.Org, rc.Run, rc.Handle))
		})
		r.later(16*time.Minute, func() { r.add("b", 2) })
		return func() {
			if !r.w.Killed("a") {
				t.Error("the copy did not die")
			}
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("b")
			if n := r.parks(r.runs[0]); n != 1 {
				t.Errorf("the run waited for a person %d times", n)
			}
		}
	})
}

// One yes lets one call pass, also when the copy that used it dies: the next copy hears the yes again, and finds in the journal
// that it is used. The loop asks for the same change a second time, so a person is asked again.
func TestAYesIsUsedOnce(t *testing.T) {
	play(t, 3, 15*time.Minute, append(tools(), price()), func(r *rig) func() {
		m := r.add("a", 1)
		rc := r.place(turn("", "price>b"), turn("again ", "price>b"), done())
		yes := core.DigestOf("price", []byte(arguments("b")))
		r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(5)) // the batch that knows the first change
		r.later(30*time.Second, func() {
			r.approve = []core.Digest{yes}
			r.host.Tools.Approve(rc, port.ToolPlan{Digest: yes})
			m.e.Approve(r.org, rc.Run, yes)
		})
		r.later(time.Minute, func() { r.add("b", 2) })
		return func() {
			if !r.w.Killed("a") {
				t.Error("the copy did not die")
			}
			if row, _ := r.db.Run(rc.Org, rc.Run); row.State != core.RunParked || row.ParkReason != core.ParkApproval {
				t.Errorf("the run is %s for %s", row.State, row.ParkReason)
			}
			r.changedOnce("b")
		}
	})
}

// The tool of an approved call answers with the text that the engine gives an aborted call. Its call ran and has used the yes, so
// the next copy lets the second one wait for a person: only the mark of the engine gives a yes back, whatever a tool says.
func TestAToolThatSaysAbortedHasUsedTheYes(t *testing.T) {
	for name, c := range map[string]struct {
		status  port.ToolStatus
		label   port.TrustLabel
		changed []string
	}{
		"an error from outside": {port.ToolError, port.LabelOutsideContent, nil},
		"an error from inside":  {port.ToolError, port.LabelInside, nil},
		"a success from inside": {port.ToolOK, port.LabelInside, []string{"b"}},
	} {
		t.Run(name, func(t *testing.T) {
			says := price()
			says.Do = func([]byte) port.ToolResult {
				return port.ToolResult{Status: c.status, Label: c.label, Body: []byte(texts.Get("loop/aborted.txt"))}
			}
			play(t, 3, 15*time.Minute, append(tools(), says), func(r *rig) func() {
				m := r.add("a", 1)
				rc := r.place(turn("", "price>b"), turn("again ", "price>b"), done())
				yes := core.DigestOf("price", []byte(arguments("b")))
				r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(5)) // the batch that knows the first result
				r.later(30*time.Second, func() {
					r.approve = []core.Digest{yes}
					r.host.Tools.Approve(rc, port.ToolPlan{Digest: yes})
					m.e.Approve(r.org, rc.Run, yes)
				})
				r.later(time.Minute, func() { r.add("b", 2) })
				return func() {
					if !r.w.Killed("a") {
						t.Error("the copy did not die")
					}
					if n := len(r.mirrored(r.runs[0])); n == 0 {
						t.Error("no batch is in the journal")
					}
					if row, _ := r.db.Run(rc.Org, rc.Run); row.State != core.RunParked || row.ParkReason != core.ParkApproval {
						t.Errorf("the run is %s for %s", row.State, row.ParkReason)
					}
					r.changedOnce(c.changed...)
				}
			})
		})
	}
}

// The change was made and no entry could be written any more, so the run parked without one. Its loop is over when it goes on. The
// owner says that the change was made, no batch knows it, and the attempt ends.
func TestAResultThatCouldNotBeWritten(t *testing.T) {
	play(t, 3, 10*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place(turn("", "set>a"), done())
		r.next = func(run core.RunID) { r.fake.Script(run, turn("second ", "set>a"), done()) }
		for n := 4; n < 26; n++ { // three entries are written, and then none for more than half a minute
			r.w.OnPoint("a", "engine/journal", kernel.Fail().OnlyNth(n))
		}
		r.later(2*time.Minute, func() {
			if row, _ := r.db.Run(rc.Org, rc.Run); row.State != core.RunParked || row.ParkReason != core.ParkJournalUnavailable {
				t.Errorf("the run is %s for %s", row.State, row.ParkReason)
				return
			}
			check(r.db.ResumeRun(rc.Org, rc.Run, rc.Handle))
		})
		return func() {
			if len(r.runs) != 2 {
				t.Fatalf("there were %d attempts, want 2", len(r.runs))
			}
			r.ended(r.runs[0], core.OutcomeFailed)
			r.ended(r.runs[1], core.OutcomeFinished)
			r.changedOnce("a")
		}
	})
}

// Only the last start of the journal is served. A loop of an older one ends, and a later one than this copy knows means that
// somebody else holds the run.
func TestOnlyTheLastStartIsServed(t *testing.T) {
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		ctx := context.Background()
		r.later(5*time.Second, func() {
			old := h.id()
			h.asks(rc, "look>1")
			_, _ = h.mirrors(rc, 1, false, "e1")
			r.signal(r.runs[0], journal.SignalSteer, "Look at the autumn too.")
			h.rt.Sleep(3 * time.Second)
			h.asks(rc, "look>2")
			h.ends(rc, fake.ExternalStopped, "")
			h.rt.Sleep(3 * time.Second)
			if h.id() == old {
				t.Error("no new loop was started")
			}
			for _, c := range []struct {
				id   string
				want error
			}{{old, port.ErrOldStart}, {"", port.ErrOldStart}, {"no start", port.ErrOldStart}, {"99-1", engine.ErrLost}} {
				_, call := h.ToolCall(ctx, rc, c.id, port.ToolCall{
					Origin: port.OriginSDKLoop, ExternalID: "set>x", Tool: "set", Arguments: []byte(arguments("x")),
				})
				_, batch := h.Mirror(ctx, rc, fake.MirrorBatch{Start: c.id, Sequence: 2, Entries: [][]byte{[]byte("old")}})
				end := h.End(ctx, rc, fake.ExternalEnd{Start: c.id, Outcome: fake.ExternalFinished, FinalText: "old"})
				for _, err := range []error{call, batch, end} {
					if !errors.Is(err, c.want) {
						t.Errorf("a request of the start %q got %v, want %v", c.id, err, c.want)
					}
				}
			}
			h.asks(rc, "set>3")
			_, _ = h.mirrors(rc, 2, false, "e2")
			h.ends(rc, fake.ExternalFinished, "All records agree.")
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("3")
			if got := r.mirrored(r.runs[0]); len(got) != 2 || string(got[1]) != "e2" {
				t.Errorf("the journal has the entries %q", got)
			}
		}
	})
}

// The worker knows a later start, which this copy does not. Asking again would not help, so the attempt ends at once.
func TestAStartThatIsRefused(t *testing.T) {
	play(t, 3, 30*time.Second, tools(), func(r *rig) func() {
		r.add("a", 1)
		r.place()
		h := r.hand()
		h.starts = []port.ExternalStart{{ID: "99-1"}}
		return func() {
			r.ended(r.runs[0], core.OutcomeFailed)
			if len(h.starts) != 1 {
				t.Errorf("the loop was started %d times", len(h.starts)-1)
			}
		}
	})
}

// The next copy asks the worker whether the loop runs, and starts nothing to find out. It asks for a minute while the worker does
// not say it, and again after five minutes without a request. The call that the first copy left open runs only when the loop
// asks for it.
func TestAWorkerThatDoesNotSay(t *testing.T) {
	for name, c := range map[string]struct {
		mute    int
		outcome core.Outcome
	}{
		"for a while": {3, core.OutcomeFinished}, "for good": {1000, core.OutcomeFailed},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 15*time.Minute, tools(), func(r *rig) func() {
				r.add("a", 1)
				rc := r.place()
				h := r.hand()
				r.w.OnPoint("a", "tools/Execute", kernel.KillHere())
				r.later(5*time.Second, func() { h.sends(rc, "set>a") })
				r.later(8*time.Second, func() {
					h.mute = c.mute
					r.add("b", 2)
				})
				r.later(8*time.Minute, func() {
					if c.outcome != core.OutcomeFinished {
						return
					}
					r.changedOnce()
					h.asks(rc, "set>a")
					h.ends(rc, fake.ExternalFinished, "All records agree.")
				})
				return func() {
					r.ended(r.runs[0], c.outcome)
					if n := len(h.starts); n != 1 {
						t.Errorf("the loop was started %d times", n)
					}
					if c.outcome != core.OutcomeFinished {
						r.changedOnce()
						return
					}
					r.changedOnce("a")
					if r.asked != 5 { // three times without an answer, then once, and once more after five minutes
						t.Errorf("the worker was asked %d times", r.asked)
					}
				}
			})
		})
	}
}

// A batch names the calls whose results its session does not hold. Their changes stay uncovered until a batch does not name them
// any more, and a loop that goes away before that is not started again.
func TestABatchNamesItsOpenCalls(t *testing.T) {
	for name, c := range map[string]struct {
		beside  bool // the batch comes while the call runs
		covered bool // another batch comes that names no call
		outcome core.Outcome
		starts  int
	}{
		"beside the call":                     {true, false, core.OutcomeFailed, 1},
		"beside the call, and one behind it":  {true, true, core.OutcomeFinished, 2},
		"behind the call":                     {false, false, core.OutcomeFailed, 1},
		"behind the call, and one more comes": {false, true, core.OutcomeFinished, 2},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 5*time.Minute, tools(), func(r *rig) func() {
				r.times = Config{Quiet: 20 * time.Second}
				r.add("a", 1)
				rc := r.place()
				h := r.hand()
				mirror := func(sequence uint64, open ...string) {
					b := fake.MirrorBatch{Start: h.id(), Sequence: sequence, Entries: [][]byte{[]byte("e")}, OpenCalls: open}
					if n, err := h.Mirror(context.Background(), rc, b); n != sequence || err != nil {
						t.Errorf("batch %d was answered with %d, %v", sequence, n, err)
					}
				}
				if c.beside {
					r.later(5*time.Second+150*time.Millisecond, func() { mirror(1, "set>a") })
				}
				r.later(5*time.Second, func() {
					if got := h.asks(rc, "set>a"); got[0].Stop {
						t.Error("the call ended the loop")
					}
					if !c.beside {
						mirror(1, "set>a")
					}
					if c.covered {
						mirror(2)
					}
					h.runs = false // it goes away without a word
					h.rt.Sleep(time.Minute)
					if c.covered {
						h.ends(rc, fake.ExternalFinished, "All records agree.")
					}
				})
				return func() {
					r.ended(r.runs[0], c.outcome)
					r.changedOnce("a")
					if n := len(h.starts); n != c.starts {
						t.Errorf("the loop was started %d times, want %d", n, c.starts)
					}
				}
			})
		})
	}
}

// A loop that failed says so until the run has written what came of it. The copy dies before that: the next one hears it too, and
// does not take the loop for one that went away.
func TestAFailureIsNotForgotten(t *testing.T) {
	play(t, 8, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		r.later(5*time.Second, func() {
			r.w.OnPoint("a", "engine/journal", kernel.KillHere()) // the entry that closes the attempt
			for h.End(context.Background(), rc, fake.ExternalEnd{Start: h.id(), Outcome: fake.ExternalFailed}) != nil {
				h.rt.Sleep(time.Second)
			}
			h.runs = false
		})
		r.later(20*time.Second, func() { r.add("b", 2) })
		return func() {
			if !r.w.Killed("a") {
				t.Error("the copy did not die")
			}
			r.ended(r.runs[0], core.OutcomeFailed)
			if n := len(h.starts); n != 1 {
				t.Errorf("the loop was started %d times", n)
			}
		}
	})
}

// A loop that has to end for a message of a person and does not is ended by the engine after ten seconds, so the message does not
// wait for it.
func TestAMessageDoesNotWaitForTheLoop(t *testing.T) {
	play(t, 5, 5*time.Minute, tools(), func(r *rig) func() {
		r.add("a", 1)
		rc := r.place()
		h := r.hand()
		r.later(5*time.Second, func() {
			r.signal(r.runs[0], journal.SignalSteer, "Look at the autumn too.")
			h.rt.Sleep(3 * time.Second)
			if got := h.asks(rc, "look>1"); !got[0].Stop {
				t.Error("the loop was not told to end")
			}
			h.rt.Sleep(15 * time.Second)
			if len(h.starts) != 2 || r.stops != 1 {
				t.Errorf("the loop was started %d times and stopped %d times", len(h.starts), r.stops)
				return
			}
			h.asks(rc, "set>2")
			_, _ = h.mirrors(rc, 1, false, "e1")
			h.ends(rc, fake.ExternalFinished, "All records agree.")
		})
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			r.changedOnce("2")
		}
	})
}

// box is a sandbox that carries out every call and counts them.
type box struct {
	rt    core.Runtime
	calls *int
}

func (b box) Exec(context.Context, engine.Run, port.ToolPlan, core.ToolKey) (port.ToolResult, error) {
	*b.calls++
	b.rt.Point("box/Exec")
	return port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte("ok")}, nil
}

func (box) Flags(context.Context, engine.Run, bool, []string) error { return nil }
func (box) EndOfTurn(context.Context, engine.Run) error             { return nil }
func (box) Release(context.Context, engine.Run) (string, error)     { return "", nil }

// The copy dies while a command works in the sandbox. The next one plans the call as one of an external loop, finds that it is one
// for the sandbox, and runs it again under the same key. The tool gateway knows no such key.
func TestACommandInTheSandboxGoesOn(t *testing.T) {
	command := tool("run", core.EffectRepeatableWithKey, 0)
	command.Sandbox = true
	play(t, 3, 5*time.Minute, append(tools(), command), func(r *rig) func() {
		calls := 0
		r.box = &calls
		r.add("a", 1)
		r.place(turn("", "run>a"), done())
		r.w.OnPoint("a", "box/Exec", kernel.KillHere())
		r.later(10*time.Second, func() { r.add("b", 2) })
		return func() {
			r.ended(r.runs[0], core.OutcomeFinished)
			if calls != 2 {
				t.Errorf("the command was started %d times, want 2", calls)
			}
		}
	})
}

// parks returns how often a run parked.
func (r *rig) parks(ref journal.Ref) int {
	r.t.Helper()
	n := 0
	for _, b := range r.bodies(ref) {
		if _, ok := b.(*journalv1.Park); ok {
			n++
		}
	}
	return n
}
