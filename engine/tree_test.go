package engine

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// sub places a sub-job as the run of the job does.
func (j *job) sub() *job {
	return j.r.place(func(o *runstate.OrderRow) {
		above := must(j.r.db.Connect(core.NewRuntime()).Order(context.Background(), j.rc.Org, j.rc.Order))
		o.ParentOrder, o.ParentRun, o.RootOrder, o.Depth = j.rc.Order, j.rc.Run, above.RootOrder, above.Depth+1
	})
}

// rests waits until the run has ended or is parked.
func (j *job) rests() *job {
	rt := j.r.w.Runtime("test")
	for {
		if s := j.row().State; s == core.RunEnded || s == core.RunParked {
			rt.Sleep(5 * time.Second)
			return j
		}
		rt.Sleep(100 * time.Millisecond)
	}
}

// The first attempt of an order pays and places sub-jobs that pay, one of them below another. They are one attempt, so nobody is
// asked. The second attempt places a sub-job anew, in other words, and its payment waits for a person behind all of them; so does
// one of a sub-job below it (FG49, FG58).
func TestAPaymentOfASubJobThatIsPlacedAnew(t *testing.T) {
	play(t, 3, 40*time.Minute, []fake.Tool{pays()}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		var paid, wait []*job
		dies := r.says("I go on.")
		dies.Break, dies.Wait = port.ErrHandleRejected{Started: true}, 50*time.Second
		slowly := func(wait time.Duration) fake.Answer {
			a := r.says(allDone)
			a.Wait = wait
			return a
		}
		check(r.script.Add(r.says("pay>rent"), dies, r.says("pay>shop"), r.says(allDone), r.says("pay>mill"), slowly(20*time.Second),
			r.says("pay>farm"), r.says(allDone), slowly(50*time.Second), r.says("pay>baker"), r.says("pay>tailor")))
		root := r.place(nil)
		r.when("model", 2*time.Second, func() { // a run places sub-jobs only until it ends
			rt := r.w.Runtime("test")
			paid = append(paid, root.sub().rests())
			paid = append(paid, root.sub())
			rt.Sleep(2 * time.Second)
			paid = append(paid, paid[1].sub().rests())
			root.rests().ended(core.OutcomeFailed)
			anew := root.again()
			rt.Sleep(2 * time.Second)
			wait = append(wait, anew.sub().rests())
			wait = append(wait, wait[0].sub().rests())
		})
		return func() {
			if len(paid) != 3 || len(wait) != 2 {
				t.Fatalf("%d sub-jobs of the first attempt and %d of the second one were placed", len(paid), len(wait))
			}
			for _, j := range paid {
				j.ended(core.OutcomeFinished)
			}
			var keys []core.ToolKey
			for _, c := range r.host.Owner.Changes() {
				keys = append(keys, c.Key)
			}
			if got := r.changes(); len(keys) != 4 || got["rent"] != 1 || got["shop"] != 1 || got["mill"] != 1 || got["farm"] != 1 {
				t.Fatalf("the payments are %v", got)
			}
			slices.Reverse(keys)
			for _, j := range wait {
				j.parked(core.ParkEarlierPayment)
			}
			wait[1].parkedBehind(core.ParkEarlierPayment, keys...)
		}
	})
}
