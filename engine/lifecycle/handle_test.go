package lifecycle

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
)

// failing notes the job handle of every run that the engine ends as failed or stopped.
type failing struct {
	engine.Lifecycle
	handles *[][]byte
}

func (f failing) Fail(ctx context.Context, r engine.Run, c engine.Cause) (engine.Verdict, error) {
	*f.handles = append(*f.handles, bytes.Clone(r.Context().Handle))
	return f.Lifecycle.Fail(ctx, r, c)
}

// The engine finds a parked run in a list, and a list carries no job handle. The stop of such a run reaches the life cycle
// with the handle all the same, because the engine reads the one run.
func TestStopOfParkedRunCarriesTheJobHandle(t *testing.T) {
	play(t, 1, 20*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		var handles [][]byte
		r.wrap = func(l engine.Lifecycle) engine.Lifecycle { return failing{l, &handles} }
		r.add("a", 1)
		j := r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says("setprice>a")))
		r.when(j.is(core.RunParked), time.Minute, func() { j.send(journal.SignalStop, 1, "") })
		return func() {
			j.ended(core.OutcomeStopped, core.OrderNotFinished, "open answer park steer close")
			if len(handles) != 1 || !bytes.Equal(handles[0], j.rc.Handle) {
				t.Errorf("the life cycle got the job handles %q, want %q once", handles, j.rc.Handle)
			}
		}
	})
}

// The job handle of a run may stay closed, when a key is destroyed for instance. A person's stop of a parked run is applied
// all the same: the run ends, and the life cycle gets no handle.
func TestStopOfParkedRunWhoseJobHandleDoesNotOpen(t *testing.T) {
	play(t, 1, 5*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		var handles [][]byte
		r.wrap = func(l engine.Lifecycle) engine.Lifecycle { return failing{l, &handles} }
		r.add("a", 1)
		j := r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says("setprice>a")))
		r.when(j.is(core.RunParked), time.Minute, func() {
			r.runsAway = true
			j.send(journal.SignalStop, 1, "")
		})
		return func() {
			j.ended(core.OutcomeStopped, core.OrderNotFinished, "open answer park steer close")
			if len(handles) != 1 || len(handles[0]) != 0 {
				t.Errorf("the life cycle got the job handles %q, want one empty", handles)
			}
		}
	})
}
