package scenarios

import (
	"context"
	"fmt"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
)

// notBegun: a copy holds the shards and has runs that it has not begun, as one whose runs wait for their place. A stop reaches
// some of them, and it ends them (EndRun). Others wait for their turn first (PauseInterval) and are stopped then, and some of
// those are begun before that. Nothing was worked before a run began, so none of that time is charged (FG42). The copy is
// written here and not an engine: an engine begins a placed run at once, and only rare paths close one that it has not begun.
func notBegun(w *kernel.World, s setup, t *tally) {
	in := install(w, s)
	z := core.CopyID{9}
	rt := w.Runtime("z")
	state := in.store(rt)
	rt.Go("holds", func() {
		ctx := context.Background()
		_, _, err := state.RenewLease(ctx, runstate.LeaseInput{Copy: z, Length: time.Minute})
		check(err)
		epochs := map[core.RunShard]core.Epoch{}
		for _, g := range must(state.ClaimShards(ctx, z, 1<<16)) {
			epochs[g.Shard] = g.Epoch
		}
		for i := range 4 {
			j := in.place(core.PriorityOrdered, in.answer("look>1"))
			shard := j.row().RunShard
			f := core.Fence{Shard: shard, Copy: z, Epoch: epochs[shard]}
			rt.Sleep(between(w, 100*time.Millisecond, time.Second)) // the run waits for its place
			if i%2 == 1 {
				check(state.PauseInterval(ctx, f, in.org, j.run(), time.Time{}))
				t.note("paused", true)
				rt.Sleep(between(w, 100*time.Millisecond, time.Second))
			}
			if i == 3 {
				_, err := state.BeginRun(ctx, f, in.org, j.run())
				check(err)
				t.note("begun after a pause", true)
				rt.Sleep(between(w, time.Second, 2*time.Second))
			}
			j.stop()
			_, err := state.EndRun(ctx, f, runstate.EndInput{
				Org: in.org, Run: j.run(), Order: j.rc.Order, Outcome: core.OutcomeStopped, OrderState: core.OrderNotFinished,
			})
			check(err)
			t.note("ended", true)
		}
	})
	in.ends(20*time.Second, func() error {
		if len(in.jobs) != 4 {
			return fmt.Errorf("%d runs were placed, want 4", len(in.jobs))
		}
		for _, j := range in.jobs {
			if err := j.ended(core.OutcomeStopped, core.OrderNotFinished); err != nil {
				return err
			}
		}
		return nil
	})
}

// eagerEnd and eagerPause are planted faults: they begin a run before they end or pause it, so the time in which it waited for
// its place is charged.
type eagerEnd struct{ runstate.Store }

func (e eagerEnd) EndRun(ctx context.Context, f core.Fence, in runstate.EndInput) (runstate.EndResult, error) {
	_, _ = e.Store.BeginRun(ctx, f, in.Org, in.Run) // a run that cannot be begun ends as it is
	return e.Store.EndRun(ctx, f, in)
}

type eagerPause struct{ runstate.Store }

func (e eagerPause) PauseInterval(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID, endedAt time.Time) error {
	_, _ = e.Store.BeginRun(ctx, f, org, run)
	return e.Store.PauseInterval(ctx, f, org, run, endedAt)
}
