package external

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// The tests of this file are about a run with an external loop whose shard is given away and kept (FG29). A second run of the shard
// has a long call, so the shard does not leave.

// A request of a loop for a run that has no actor here is answered by the shard that the run's row names: the request is
// sent again here when the copy holds that shard, and to its holder when not.
func TestARequestForARunThatIsNotHere(t *testing.T) {
	play(t, 1, time.Minute, nil, func(r *rig) func() {
		m := r.add("a", 1)
		rc := r.place(done())
		var held, lost, unknown error
		rt := r.w.Runtime("test")
		rt.Go("asks", func() {
			for row, _ := r.db.Run(rc.Org, rc.Run); row.State != core.RunEnded; row, _ = r.db.Run(rc.Org, rc.Run) {
				rt.Sleep(50 * time.Millisecond)
			}
			rt.Sleep(5 * time.Second)
			ask := func(run core.RunID) error {
				return m.e.EndExternalLoop(context.Background(), rc.Org, run, engine.ExternalOutcome{})
			}
			held, unknown = ask(rc.Run), ask(core.RunID{7})
			m.e.Lose(core.ShardOf(rc.Run, shards))
			lost = ask(rc.Run)
		})
		return func() {
			if !errors.Is(held, engine.ErrNoLoop) || !errors.Is(unknown, engine.ErrNoLoop) || !errors.Is(lost, engine.ErrLost) {
				t.Errorf("held shard: %v, unknown run: %v, lost shard: %v", held, unknown, lost)
			}
		}
	})
}

// slow returns a changing tool whose call takes 40 s.
func slow() fake.Tool {
	out := tool("slow", core.EffectRepeatableWithKey, 40*time.Second)
	out.Limit.Timeout = 2 * out.Takes
	return out
}

// keeps gives the shard of a run away once ready says so, and takes the hand-over back after 10 s. away runs in the middle of that
// time, and then runs 8 s after its end. gaveUp is how many runs have to give their place up for it.
func (r *rig) keeps(m *member, rc port.RunContext, gaveUp uint64, ready func() bool, away, then func()) (kept *bool) {
	id := core.ShardOf(rc.Run, shards)
	busy := r.place(done())
	for core.ShardOf(busy.Run, shards) != id {
		busy = r.place(done())
	}
	r.fake.Script(busy.Run, turn("", "slow>long"), done())
	kept = new(bool)
	rt := r.w.Runtime("test")
	rt.Go("keeps", func() {
		for len(r.rows(busy)) == 0 || !ready() {
			rt.Sleep(50 * time.Millisecond)
		}
		m.rt.Go("lose", func() { *kept = !m.e.Lose(id) })
		rt.Sleep(5 * time.Second)
		if m.e.Stats().Lost != gaveUp {
			r.t.Errorf("%d runs gave their place up, want %d", m.e.Stats().Lost, gaveUp)
		}
		away()
		rt.Sleep(5 * time.Second)
		if !m.e.Keep(id) {
			r.t.Error("the shard could not be kept while a call ran")
		}
		rt.Sleep(8 * time.Second)
		then()
	})
	return kept
}

// goesOn fails the test when the shard was not kept, when the run did not finish in its first attempt, or when the loops of all runs
// were not started that often or one of them was stopped by the engine.
func (r *rig) goesOn(kept *bool, rc port.RunContext, starts int) {
	r.t.Helper()
	if !*kept {
		r.t.Error("the shard was not kept")
	}
	r.ended(journal.Ref{Org: rc.Org, Run: rc.Run}, core.OutcomeFinished)
	if got := len(r.fake.Starts()); got != starts || r.stops != 0 {
		r.t.Errorf("the loops were started %d times and stopped %d times, want %d and 0", got, r.stops, starts)
	}
}

// yes gives the yes of a person to the call that waits.
func (r *rig) yes(m *member, rc port.RunContext, id string) {
	d := core.DigestOf("price", []byte(arguments(id)))
	r.host.Tools.Approve(rc, port.ToolPlan{Digest: d})
	if !m.e.Approve(r.org, rc.Run, d) {
		r.t.Error("the run does not wait for its yes again")
	}
}

// The loop is between a change that was made and the batch that knows it. It goes on when the shard is kept: no new start, which
// would not know of the change, and no end of the attempt.
func TestAKeptShardBetweenAChangeAndItsBatch(t *testing.T) {
	play(t, 10, 4*time.Minute, append(tools(), slow()), func(r *rig) func() {
		m := r.add("a", 1)
		first := turn("", "set>a", "look>1", "look>2", "look>3", "look>4", "look>5", "look>6", "look>7", "look>8")
		first.Takes = 3 * time.Second
		rc := r.place(first, done())
		ref := journal.Ref{Org: rc.Org, Run: rc.Run}
		kept := r.keeps(m, rc, 1, func() bool { return slices.Equal(r.rows(rc), []string{"done"}) }, func() {
			if n := len(r.mirrored(ref)); n != 0 {
				t.Errorf("%d batches were stored before the shard was kept", n)
			}
		}, func() {})
		return func() {
			r.goesOn(kept, rc, len(r.runs))
			r.changedOnce("a", "long")
			if n := len(r.mirrored(ref)); n != 2 {
				t.Errorf("%d entries were mirrored, want 2", n)
			}
		}
	})
}

// A call of the loop waits for a yes. When the shard is kept the call waits again under its first key, and with the yes the change is
// made once: its row was not refused in the meantime.
func TestAKeptShardWhileACallWaitsForAYes(t *testing.T) {
	play(t, 10, 4*time.Minute, append(tools(), price(), slow()), func(r *rig) func() {
		m := r.add("a", 1)
		rc := r.place(turn("", "price>b"), done())
		kept := r.keeps(m, rc, 1, func() bool { return len(r.rows(rc)) == 1 }, func() {}, func() { r.yes(m, rc, "b") })
		return func() {
			r.goesOn(kept, rc, len(r.runs))
			r.changedOnce("b", "long")
			if got := r.rows(rc); !slices.Equal(got, []string{"done"}) {
				t.Errorf("the rows are %v, want one that is done", got)
			}
		}
	})
}

// The same, and the loop ends while nobody serves it. The next start closes its call, which was never sent: the row of that call says
// so and does not stay planned.
func TestALoopThatEndsBeforeItsShardIsKept(t *testing.T) {
	play(t, 10, 4*time.Minute, append(tools(), price(), slow()), func(r *rig) func() {
		m := r.add("a", 1)
		rc := r.place(turn("", "price>c"), done())
		kept := r.keeps(m, rc, 1, func() bool { return len(r.rows(rc)) == 1 }, func() {
			check(r.fake.Connect(r.w.Runtime("test")).Stop(context.Background(), rc, r.lastStart(rc)))
		}, func() { r.yes(m, rc, "c") })
		return func() {
			r.goesOn(kept, rc, len(r.runs)+1)
			r.changedOnce("c", "long")
			if got := r.rows(rc); !slices.Equal(got, []string{"refused", "done"}) {
				t.Errorf("the rows are %v, want one that is refused and one that is done", got)
			}
		}
	})
}

// The loop fails, the end of its run cannot be written, and the shard is given away in that moment. The run did not give its place up, so
// it does not count as one whose loop still runs. When the shard is kept it goes on with a new start, and it does not ask the
// worker for the old loop: here the worker would not say.
func TestAnEndThatWasNotWrittenBeforeItsShardIsKept(t *testing.T) {
	play(t, 10, 4*time.Minute, append(tools(), slow()), func(r *rig) func() {
		m := r.add("a", 1)
		rc := r.place(turn("", "set>a"), turn("", "nothing>a")) // the loop fails: there is no such tool
		r.w.OnPoint("a", "external/Running", kernel.Fail())
		ends := false
		r.closes = func(run core.RunID) error {
			if run != rc.Run || ends {
				return nil
			}
			ends = true
			m.rt.Sleep(4 * time.Second)
			return errors.New("the end cannot be written")
		}
		kept := r.keeps(m, rc, 0, func() bool { return ends }, func() {
			if n := m.e.Stats().Unsettled; n != 1 {
				t.Errorf("the end of %d runs was not written, want one", n)
			}
			r.fake.Script(rc.Run, turn("", "set>a"), done())
		}, func() {})
		return func() {
			r.goesOn(kept, rc, len(r.runs)+1)
			r.changedOnce("a", "long")
			if r.asked != 0 {
				t.Errorf("the worker was asked %d times for a loop that is over", r.asked)
			}
		}
	})
}

// lastStart returns the id of the last start that the journal of a run has.
func (r *rig) lastStart(rc port.RunContext) (id string) {
	entries, _, err := journal.Load(context.Background(), r.kept, r.sealer(), journal.Ref{Org: rc.Org, Run: rc.Run})
	check(err)
	for _, e := range entries {
		if _, ok := must(journal.DecodeBody(e.Kind, e.Body)).(*journalv1.LoopStart); ok {
			id = port.StartID(e.Pos.Epoch, e.Pos.Number)
		}
	}
	return id
}
