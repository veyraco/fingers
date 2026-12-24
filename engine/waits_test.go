package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	statemem "github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/sim/kernel"
	"github.com/veyraco/fingers/toolcall"
)

// places returns a tool whose call placed a job and names it, so that the run waits for it.
func places(order core.OrderID) fake.Tool {
	t := tool("order", core.EffectRepeatableWithKey, 0)
	t.Do = func([]byte) port.ToolResult { return port.ToolResult{Body: []byte("placed"), WaitFor: order} }
	return t
}

// subJob takes in an order whose parent is the order of the job.
func (j *job) subJob(id core.OrderID) {
	check(j.r.db.AddOrder(runstate.OrderRow{
		Org: j.rc.Org, ID: id, ParentOrder: j.rc.Order, ParentRun: j.rc.Run, RootOrder: j.rc.Order, Depth: 1, State: core.OrderQueued,
	}))
}

// endSubJob closes a sub-job and wakes its parent, as the platform does.
func (j *job) endSubJob(id core.OrderID) {
	check(j.r.db.MoveOrder(j.rc.Org, id, core.OrderCancelled))
	must(j.r.db.WakeParent(j.rc.Org, j.rc.Order))
}

// A run whose call placed a sub-job parks. While the sub-job is open it parks again when it gets its place back, without a
// call to the model, and when the sub-job has ended the model is told once (FG49).
func TestARunWaitsForItsSubJob(t *testing.T) {
	child := core.OrderID{0xc1}
	play(t, 3, 5*time.Minute, []fake.Tool{places(child)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		j.subJob(child)
		check(r.script.Add(r.says("order>a"), r.says(allDone)))
		r.when("park sub_job", time.Second, func() {
			if row := j.row(); row.State != core.RunParked || !row.DueAt.IsZero() {
				t.Errorf("the run is %s and due %v while its sub-job is open", row.State, row.DueAt)
			}
			j.resume()
		})
		r.when("park sub_job", 3*time.Second, func() {
			j.parked(core.ParkSubJob)
			j.endSubJob(child)
			j.resume()
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if parks, steps := r.count("park sub_job"), len(j.sent()); parks != 2 || steps != 2 {
				t.Errorf("%d parks and %d requests, want two of each; the journal is %s", parks, steps, j.kinds())
			}
			note := texts.Get("engine/sub_job_ended.txt")
			if n := strings.Count(j.texts(), note); n != 1 {
				t.Errorf("the model was told %d times that its sub-jobs ended:\n%s", n, j.texts())
			}
		}
	})
}

// A sub-job that ended before its parent parked is not missed: the parent is due at once (FG49).
func TestASubJobThatEndedBeforeThePark(t *testing.T) {
	child := core.OrderID{0xc1}
	play(t, 3, 5*time.Minute, []fake.Tool{places(child)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		j.subJob(child)
		check(r.db.MoveOrder(j.rc.Org, child, core.OrderCancelled))
		check(r.script.Add(r.says("order>a"), r.says(allDone)))
		r.when("park sub_job", time.Second, func() {
			if row := j.row(); row.State != core.RunParked || row.DueAt.IsZero() {
				t.Errorf("the run is %s and due %v, want it due", row.State, row.DueAt)
			}
			j.resume()
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if n := r.count("park sub_job"); n != 1 || strings.Count(j.texts(), texts.Get("engine/sub_job_ended.txt")) != 1 {
				t.Errorf("%d parks, and the model was told:\n%s", n, j.texts())
			}
		}
	})
}

// A call can make a run wait for its own sub-jobs only: another order is not waited for (FG49).
func TestAnotherOrderIsNotWaitedFor(t *testing.T) {
	other := core.OrderID{0xc2}
	play(t, 3, 5*time.Minute, []fake.Tool{places(other)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.db.AddOrder(runstate.OrderRow{Org: j.rc.Org, ID: other, State: core.OrderQueued}))
		check(r.script.Add(r.says("order>a"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if n := r.count("park "); n != 0 {
				t.Errorf("the run parked %d times", n)
			}
		}
	})
}

// A person who says what became of a change is believed: one that was not made gets a result that says so, and the model may
// call again; one that was made is not made again (FG33).
func TestAPersonSaysWhatBecameOfAChange(t *testing.T) {
	pay := tool("pay", core.EffectNotRepeatable, 0)
	pay.Scope = core.ScopeOutside
	for name, made := range map[string]bool{"it was not made": false, "it was made": true} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 5*time.Minute, []fake.Tool{pay}, func(r *rig) func() {
				r.host.Owner.Silence("pay", fake.SilentUnchanged)
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(r.says("pay>shop")))
				calls, text, rows := 1, "engine/change_confirmed.txt", []core.ChangeState{core.ChangeDone}
				if !made {
					check(r.script.Add(r.says("pay>shop")))
					calls, text, rows = 2, "engine/change_not_made.txt", []core.ChangeState{core.ChangeRefused, core.ChangeDone}
				}
				check(r.script.Add(r.says(allDone)))
				r.when("park change_unknown", time.Minute, func() {
					r.host.Owner.Silence("pay", 0)
					row := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order))[0]
					result := ""
					if made {
						result = toolcall.StoredResult(port.ToolResult{
							Status: port.ToolOK, Label: port.LabelInside, Body: []byte(texts.Get("engine/change_confirmed.txt")),
						})
					}
					check(r.db.DecideChange(j.rc.Org, row.Key, made, result))
					j.resume()
				})
				return func() {
					j.ended(core.OutcomeFinished)
					if n := r.count("call "); n != calls || !slices.Equal(j.rows(), rows) {
						t.Errorf("%d calls and the rows %v, want %d and %v", n, j.rows(), calls, rows)
					}
					if n := strings.Count(j.texts(), texts.Get(text)); n != 1 {
						t.Errorf("the model was told %d times what the person said:\n%s", n, j.texts())
					}
				}
			})
		})
	}
}

// Only a row that says that a person decided it is a person's word. A row that a copy refuses when it takes the run up, before it
// dies, is of a call that was never sent: the call runs, and nobody says of it that a person was asked (FG33, FG59).
func TestARefusalOfTheEngineIsNoAnswerOfAPerson(t *testing.T) {
	pay := tool("pay", core.EffectNotRepeatable, 0)
	pay.Scope = core.ScopeOutside
	for name, resumed := range map[string]bool{"after the resume was written": true, "before the resume was written": false} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 10*time.Minute, []fake.Tool{pay}, func(r *rig) func() {
				r.host.Owner.Silence("pay", fake.SilentUnchanged)
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(r.says("pay>a", "pay>b"), r.says(allDone)))
				second := func() {
					r.w.OnPoint("b", "runstate/SettleChange/answer", kernel.KillHere().OnlyNth(1)) // the refusal of the second call
					r.add("b", 2, Hooks{})
				}
				r.when("park change_unknown", time.Minute, func() {
					if resumed { // the second copy resumes the run
						r.w.Kill("a")
						second()
					} else { // the first copy dies as soon as it has the run back
						r.w.OnPoint("a", "runstate/BeginRun/answer", kernel.KillHere())
					}
				})
				r.when("park change_unknown", 2*time.Minute, func() {
					if rows := j.rows(); !slices.Equal(rows, []core.ChangeState{core.ChangeUnknown, core.ChangePlanned}) {
						t.Errorf("the rows of the parked run are %v", rows)
						return
					}
					r.host.Owner.Silence("pay", 0)
					row := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order))[0]
					check(r.db.DecideChange(j.rc.Org, row.Key, false, ""))
				})
				r.when("park change_unknown", 2*time.Minute+time.Second, j.resume)
				if !resumed {
					r.when("park change_unknown", 3*time.Minute, second)
				}
				r.when("park change_unknown", 5*time.Minute, func() { r.add("c", 3, Hooks{}) })
				return func() {
					j.ended(core.OutcomeFinished)
					if !r.w.Killed("a") || !r.w.Killed("b") {
						t.Error("the first two copies did not both die")
					}
					if n := strings.Count(j.texts(), texts.Get("engine/change_not_made.txt")); n != 1 {
						t.Errorf("the model was told %d times that a change was not made, want once:\n%s", n, j.texts())
					}
					if got := r.changes(); len(got) != 1 || got["b"] != 1 {
						t.Errorf("the changes are %v, want b once; the rows are %v, the journal is %s", got, j.rows(), j.kinds())
					}
				}
			})
		})
	}
}

// ahead is a clock whose wall clock is ahead of the true time, or behind it.
type ahead struct {
	core.Clock
	by time.Duration
}

func (a ahead) Now() time.Time { return a.Clock.Now().Add(a.by) }

// The answer of a person counts by the mark in its row. The store and the copy do not agree about the time here: an answer that
// the store dates before the park, or after the resume, is an answer all the same (FG33).
func TestAPersonIsBelievedWhateverTheClocksSay(t *testing.T) {
	pay := tool("pay", core.EffectNotRepeatable, 0)
	pay.Scope = core.ScopeOutside
	for name, by := range map[string]time.Duration{"the clock of the store is behind": -time.Hour, "the clock of the store is ahead": time.Hour} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 10*time.Minute, []fake.Tool{pay}, func(r *rig) func() {
				r.db = statemem.New(ahead{r.w.Runtime("store"), by}, shards)
				r.host.Owner.Silence("pay", fake.SilentUnchanged)
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(r.says("pay>a"), r.says(allDone)))
				r.when("park change_unknown", time.Minute, func() {
					r.host.Owner.Silence("pay", 0)
					row := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order))[0]
					check(r.db.DecideChange(j.rc.Org, row.Key, false, ""))
				})
				r.when("park change_unknown", time.Minute+time.Second, j.resume)
				return func() {
					j.ended(core.OutcomeFinished)
					if n := strings.Count(j.texts(), texts.Get("engine/change_not_made.txt")); n != 1 || len(r.changes()) != 0 {
						t.Errorf("the model was told %d times that the change was not made, and the changes are %v", n, r.changes())
					}
				}
			})
		})
	}
}

// reads makes a tool bring private data from a host.
func reads(t fake.Tool) fake.Tool {
	do := t.Do
	t.Do = func(args []byte) port.ToolResult {
		result := do(args)
		result.Private, result.Hosts = true, []string{"example.com"}
		return result
	}
	return t
}

// flagged fails the test when the order does not say what the tool of reads has read.
func (j *job) flagged() {
	o := must(j.r.db.Connect(core.NewRuntime()).Order(context.Background(), j.rc.Org, j.rc.Order))
	if f := o.Flags; !f.PrivateRead || !slices.Equal(f.Hosts, []string{"example.com"}) {
		j.r.t.Errorf("the order has the flags %+v, want private data and example.com", f)
	}
}

// A run that is taken up and parks before it goes on gives its order what its journal says that it had read (FG51).
func TestFlagsOfARunThatParksWhileItIsTakenUp(t *testing.T) {
	child := core.OrderID{0xc1}
	play(t, 3, 5*time.Minute, []fake.Tool{reads(places(child))}, func(r *rig) func() {
		r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(3)) // behind the results, before the park
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		j.subJob(child)
		check(r.script.Add(r.says("order>a")))
		r.when("journal results", time.Minute, func() { r.add("b", 2, Hooks{}) })
		return func() {
			if !r.w.Killed("a") {
				t.Error("the first copy lives")
			}
			j.parked(core.ParkSubJob)
			j.flagged()
		}
	})
}

// forgetful parks a run as a copy did before the life cycle gave the flags to the store.
type forgetful struct{ *proving }

func (l forgetful) Park(ctx context.Context, r Run, why core.ParkReason, due time.Time, note string) error {
	a := r.(*actor)
	defer a.flagsRead.Store(a.flagsRead.Swap(nil))
	return l.proving.Park(ctx, r, why, due, note)
}

// A parked run that was stopped, and whose copy died behind the close entry, is ended by the next look at it, with what its
// journal says that it had read (FG51).
func TestFlagsOfAStoppedRunWhoseCopyDied(t *testing.T) {
	child := core.OrderID{0xc1}
	play(t, 3, 10*time.Minute, []fake.Tool{reads(places(child))}, func(r *rig) func() {
		life := &proving{r: r}
		life.m = r.add("a", 1, Hooks{Lifecycle: forgetful{life}})
		j := r.place(nil)
		j.subJob(child)
		check(r.script.Add(r.says("order>a")))
		r.when("park sub_job", time.Minute, func() {
			r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(2)) // counted from now on: the stop, the close entry
			j.send(journal.SignalStop, 1, "")
		})
		r.when("park sub_job", 2*time.Minute, func() { r.add("b", 2, Hooks{}) })
		return func() {
			if !r.w.Killed("a") {
				t.Error("the first copy lives")
			}
			j.ended(core.OutcomeStopped)
			if got := j.kinds(); got != "open answer results park steer close" {
				t.Errorf("the journal is %s", got)
			}
			j.flagged()
		}
	})
}

// An attempt begins with what the attempts and sub-jobs of its order have read: it stands in the start of the run, and the
// sandbox has it before the first command (FG51).
func TestAnAttemptBeginsWithTheFlagsOfItsOrder(t *testing.T) {
	list := tool("list", core.EffectReads, 0)
	list.Sandbox = true
	play(t, 2, time.Minute, []fake.Tool{list}, func(r *rig) func() {
		box := &boxed{}
		r.add("a", 1, Hooks{Sandbox: box})
		j := r.place(func(o *runstate.OrderRow) {
			o.Flags = runstate.Flags{PrivateRead: true, Hosts: []string{"earlier.example"}}
		})
		check(r.script.Add(r.says("list>a"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if len(box.log) == 0 || box.log[0] != "flags true [earlier.example]" {
				t.Errorf("the sandbox was asked for: %q", box.log)
			}
			first := j.entries()[0]
			body := must(journal.DecodeBody(first.Kind, first.Body)).(*journalv1.Open).GetStart()
			if !body.GetPrivateRead() || !slices.Equal(body.GetHosts(), []string{"earlier.example"}) {
				t.Errorf("the run starts with private %t and the hosts %v", body.GetPrivateRead(), body.GetHosts())
			}
		}
	})
}

// A notice is recorded with its kind, by which the life cycle counts and the run remembers what it was told.
func TestNoticeKinds(t *testing.T) {
	for text, want := range map[string]journalv1.NoticeKind{
		texts.Get("engine/proof_missing.txt") + "\n- the report": journalv1.NoticeKind_NOTICE_KIND_PROOF_MISSING,
		texts.Get("engine/sub_job_ended.txt"):                    journalv1.NoticeKind_NOTICE_KIND_SUB_JOB_ENDED,
		string(prompt.SandboxReplaced().Text):                    journalv1.NoticeKind_NOTICE_KIND_SANDBOX_REPLACED,
		"Something else.":                                        journalv1.NoticeKind_NOTICE_KIND_OTHER,
	} {
		if got := noticeKind([]byte(text)); got != want {
			t.Errorf("%q is of the kind %s, want %s", text, got, want)
		}
	}
}

// A call that gets no plan when it runs again after an approval was never sent: its row does not stay planned, it is refused
// (FG33).
func TestARowOfACallThatGetsNoPlanAgain(t *testing.T) {
	play(t, 3, 10*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		r.w.OnPoint("a", "tools/Plan", kernel.Fail().OnlyNth(2))
		check(r.script.Add(r.says("setprice>a"), r.says(allDone)))
		r.when("park approval", time.Second, j.resume)
		return func() {
			j.ended(core.OutcomeFinished)
			if rows := j.rows(); !slices.Equal(rows, []core.ChangeState{core.ChangeRefused}) || r.count("call ") != 0 {
				t.Errorf("%d calls, and the rows are %v", r.count("call "), rows)
			}
		}
	})
}
