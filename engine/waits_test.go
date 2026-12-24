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
		Org: j.rc.Org, ID: id, ParentOrder: j.rc.Order, RootOrder: j.rc.Order, Depth: 1, State: core.OrderQueued,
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
		texts.Get("engine/proof_missing.txt") + "\n- the invoice": journalv1.NoticeKind_NOTICE_KIND_PROOF_MISSING,
		texts.Get("engine/sub_job_ended.txt"):                     journalv1.NoticeKind_NOTICE_KIND_SUB_JOB_ENDED,
		string(prompt.SandboxReplaced().Text):                     journalv1.NoticeKind_NOTICE_KIND_SANDBOX_REPLACED,
		"Something else.":                                         journalv1.NoticeKind_NOTICE_KIND_OTHER,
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
