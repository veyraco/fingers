package storetest

import (
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// intervals reads the held time of a run.
func (w *world) intervals(r core.RunID) []runstate.IntervalRow {
	return w.db.Intervals(org, r)
}

// A run got its place while copy A held the shard, and another holder begins it. Nobody has worked in a run that had not
// begun, so the interval of the place ends where it started, and the held time counts from the begin (FG42).
func testBeginClosesTheIntervalOfAnEarlierHolder(t *testing.T, mk Maker) {
	cases := map[string]func(w *world, a core.Fence) core.Fence{
		"another copy takes the shard over": func(w *world, _ core.Fence) core.Fence {
			w.clock.advance(3 * lease)
			return w.take(copyB)
		},
		"another copy gets the shard in a hand-over": func(w *world, a core.Fence) core.Fence {
			w.must(w.st.ReleaseShard(ctx, a))
			w.clock.advance(time.Second)
			return w.take(copyB)
		},
		"the same copy takes its shard back from a copy that died": func(w *world, a core.Fence) core.Fence {
			w.must(w.st.ReleaseShard(ctx, a))
			w.take(copyB)
			w.clock.advance(3 * lease)
			return w.take(copyA)
		},
	}
	for name, move := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, mk, 1)
			a := w.take(copyA)
			o := w.order(1)
			r := w.place(o, 1)
			w.clock.advance(time.Second)
			now := move(w, a)
			w.clock.advance(time.Second)
			begun := w.db.Now()
			w.begin(now, r)

			got := w.intervals(r)
			if len(got) != 2 {
				t.Fatalf("%d intervals, want the one of the place and one of the holder: %+v", len(got), got)
			}
			if old := got[0]; old.Copy != copyA || !old.EndedAt.Equal(old.StartedAt) || old.Cause != core.IntervalCrash {
				t.Errorf("the interval of the place is %+v, want it to end at its own start by a crash", old)
			}
			if next := got[1]; next.Copy != now.Copy || !next.StartedAt.Equal(begun) || !next.Open() || next.Segment != 2 {
				t.Errorf("the second interval is %+v, want an open one of the holder from the begin", next)
			}

			w.clock.advance(2 * time.Second)
			res, err := w.st.EndRun(ctx, now, doneInput(o, r))
			w.must(err)
			if res.IntervalSeconds != 2 || res.SpentSeconds != 2 {
				t.Errorf("EndRun = %+v; want the 2 s from the begin", res)
			}
		})
	}
}

// The holder that placed a run begins it: one interval from the place, which a second begin leaves as it is.
func testBeginKeepsTheIntervalOfTheHolder(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	a := w.take(copyA)
	r := w.place(w.order(1), 1)
	placed := w.intervals(r)
	w.clock.advance(time.Second)
	w.begin(a, r)
	if got := w.intervals(r); !slices.Equal(got, placed) {
		t.Errorf("the begin changed the intervals from %+v to %+v", placed, got)
	}
	writes := w.written()
	w.clock.advance(time.Second)
	w.begin(a, r)
	if got := w.intervals(r); !slices.Equal(got, placed) || w.written() != writes {
		t.Errorf("a second begin changed the intervals to %+v and the writes to %+v", got, w.written())
	}
}

// A run that is running has one closer of the interval of the copy before: CrashInterval at the adoption, which knows the
// last sign of life. BeginRun leaves the interval alone.
func testBeginOfARunningRunLeavesTheIntervalToCrashInterval(t *testing.T, mk Maker) {
	w := newWorld(t, mk, 1)
	a := w.take(copyA)
	r := w.place(w.order(1), 1)
	w.begin(a, r)
	before := w.intervals(r)
	w.clock.advance(3 * lease)
	w.begin(w.take(copyB), r)
	if got := w.intervals(r); !slices.Equal(got, before) {
		t.Errorf("the begin of a running run changed the intervals from %+v to %+v", before, got)
	}
}

// No interval opens without a holder: a run that gets its place while its shard is free has none, and the holder that
// begins it opens one.
func testNoIntervalOpensWithoutAHolder(t *testing.T, mk Maker) {
	t.Run("a new run", func(t *testing.T) {
		w := newWorld(t, mk, 1)
		r := w.place(w.order(1), 1)
		if got := w.intervals(r); len(got) != 0 {
			t.Errorf("a run on a free shard has the intervals %+v", got)
		}
		w.clock.advance(time.Minute)
		a := w.take(copyA)
		begun := w.db.Now()
		w.begin(a, r)
		if got := w.intervals(r); len(got) != 1 || got[0].Copy != copyA || !got[0].StartedAt.Equal(begun) || got[0].Segment != 1 {
			t.Errorf("the intervals are %+v, want one of the holder from the begin", got)
		}
	})

	for name, reason := range map[string]core.ParkReason{"a resume": core.ParkApproval, "go on": core.ParkNoProgress} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, mk, 1)
			a := w.take(copyA)
			o := w.order(1)
			r := w.place(o, 1)
			w.begin(a, r)
			park := parkInput(o, r)
			park.Reason = reason
			w.must(w.st.Park(ctx, a, park))
			w.must(w.st.ReleaseShard(ctx, a))
			if reason == core.ParkNoProgress {
				w.must(w.db.GoOn(org, r, nil))
			} else {
				w.must(w.db.ResumeRun(org, r, nil))
			}
			if got := w.intervals(r); len(got) != 1 || got[0].Open() {
				t.Errorf("a run on a free shard has the intervals %+v, want only the closed one", got)
			}
			w.begin(w.take(copyB), r)
			if got := w.intervals(r); len(got) != 2 || got[1].Copy != copyB || !got[1].Open() {
				t.Errorf("the intervals are %+v, want an open one of the holder", got)
			}
		})
	}
}
