package kernel

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
)

// mustRun runs the World and fails the test on any failure.
func mustRun(t *testing.T, w *World, until time.Duration) {
	t.Helper()
	if err := w.Run(until); err != nil {
		t.Fatal(err)
	}
}

// schedule runs a scenario with one seed and returns its whole trace, its fingerprint and
// its failure.
func schedule(s Scenario, seed uint64) ([]string, uint64, *Failure) {
	w := New(seed)
	w.KeepTrace(-1)
	s.Build(w)
	var f *Failure
	_ = errors.As(w.Run(s.Until), &f)
	return w.Trace(), w.Fingerprint(), f
}

func TestSameSeedGivesTheSameTrace(t *testing.T) {
	for _, s := range []Scenario{ToyLease(false), ToyLease(true)} {
		fingerprints := map[uint64]bool{}
		for seed := uint64(1); seed <= 20; seed++ {
			lines1, fp1, f1 := schedule(s, seed)
			lines2, fp2, f2 := schedule(s, seed)
			if len(lines1) == 0 {
				t.Fatalf("%s seed %d: the trace is empty", s.Name, seed)
			}
			if fp1 != fp2 || !slices.Equal(lines1, lines2) {
				t.Fatalf("%s seed %d: two runs gave two traces", s.Name, seed)
			}
			if (f1 == nil) != (f2 == nil) || f1 != nil && f1.Error() != f2.Error() {
				t.Fatalf("%s seed %d: two runs ended differently:\n%v\n%v", s.Name, seed, f1, f2)
			}
			fingerprints[fp1] = true
		}
		if len(fingerprints) < 15 {
			t.Fatalf("%s: twenty seeds gave only %d different schedules", s.Name, len(fingerprints))
		}
	}
}

func TestVirtualTimeNeverRunsBackwards(t *testing.T) {
	names := []string{"a", "b", "c"}
	for seed := uint64(1); seed <= 40; seed++ {
		w := New(seed)
		plan := w.Rand()
		skew := func() int { return plan.IntN(MaxSkew-MinSkew+1) + MinSkew }
		rts := make([]core.Runtime, len(names))
		for i, name := range names {
			rt := w.Runtime(name)
			rts[i] = rt
			w.Skew(name, skew())
			for range 3 {
				rt.Go("sleeper", func() {
					for {
						d := time.Duration(plan.IntN(2_000_000_000))
						before := rt.Steady()
						rt.Sleep(d)
						if got := rt.Steady() - before; got < d {
							panic(fmt.Sprintf("Sleep(%s) returned after %s", d, got))
						}
					}
				})
			}
		}
		ctl := w.Runtime("faults")
		ctl.Go("faults", func() {
			for {
				ctl.Sleep(time.Duration(1+plan.IntN(3000)) * time.Millisecond)
				name := names[plan.IntN(len(names))]
				if plan.IntN(2) == 0 {
					w.Freeze(name, time.Duration(plan.IntN(5000))*time.Millisecond)
				} else {
					w.Skew(name, skew())
				}
			}
		})
		lastTrue := time.Duration(0)
		lastSteady := make([]time.Duration, len(rts))
		lastWall := rts[0].Now()
		w.Check("clocks", func() error {
			if w.Now() < lastTrue {
				return fmt.Errorf("true time went from %s back to %s", lastTrue, w.Now())
			}
			lastTrue = w.Now()
			wall := rts[0].Now()
			if wall.Before(lastWall) {
				return fmt.Errorf("the wall clock went from %s back to %s", lastWall, wall)
			}
			lastWall = wall
			for i, rt := range rts {
				s := rt.Steady()
				if s < lastSteady[i] {
					return fmt.Errorf("the steady clock of %s went from %s back to %s", names[i], lastSteady[i], s)
				}
				lastSteady[i] = s
			}
			return nil
		})
		mustRun(t, w, time.Minute)
		if w.Now() != time.Minute {
			t.Fatalf("seed %d: the run ended at %s, want 1m0s", seed, w.Now())
		}
		if w.Steps() < 100 {
			t.Fatalf("seed %d: only %d steps ran", seed, w.Steps())
		}
	}
}

func TestScaleAndUnscale(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 50_000 {
		ppm := int64(rng.IntN(MaxSkew-MinSkew+1) + MinSkew)
		dt := time.Duration(rng.Int64N(int64(48 * time.Hour)))
		if scale(dt+1, ppm) < scale(dt, ppm) {
			t.Fatalf("scale falls between %d and %d at %d ppm", dt, dt+1, ppm)
		}
		need := time.Duration(rng.Int64N(int64(48 * time.Hour)))
		got := unscale(need, ppm)
		if scale(got, ppm) < need {
			t.Fatalf("unscale(%d, %d) = %d is too early", need, ppm, got)
		}
		if got > 0 && scale(got-1, ppm) >= need {
			t.Fatalf("unscale(%d, %d) = %d is not the earliest", need, ppm, got)
		}
	}
	if got := scale(10*time.Second, 100_000); got != 11*time.Second {
		t.Fatalf("a clock 10%% fast shows %s after 10s, want 11s", got)
	}
	if got := scale(10*time.Second, -100_000); got != 9*time.Second {
		t.Fatalf("a clock 10%% slow shows %s after 10s, want 9s", got)
	}
}

func TestSkewedClocksWakeByTheirOwnTime(t *testing.T) {
	w := New(1)
	w.Skew("fast", 100_000)
	w.Skew("slow", -100_000)
	fast, slow := w.Runtime("fast"), w.Runtime("slow")
	var fastWoke, slowWoke, slowSteady time.Duration
	fast.Go("sleeper", func() {
		fast.Sleep(11 * time.Second)
		fastWoke = w.Now()
	})
	slow.Go("sleeper", func() {
		slow.Sleep(9 * time.Second)
		slowWoke, slowSteady = w.Now(), slow.Steady()
	})
	mustRun(t, w, time.Minute)
	if fastWoke != 10*time.Second {
		t.Fatalf("the fast copy woke at %s, want 10s", fastWoke)
	}
	if d := slowWoke - 10*time.Second; d < -2 || d > 2 {
		t.Fatalf("the slow copy woke at %s, want 10s", slowWoke)
	}
	if slowSteady < 9*time.Second {
		t.Fatalf("the slow copy woke when its clock showed %s, before 9s", slowSteady)
	}
	if got := fast.Now().Sub(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); got != time.Minute {
		t.Fatalf("the wall clock moved by %s in a run of one minute", got)
	}
}

func TestFrozenGroupDoesNotRun(t *testing.T) {
	const freezeAt, thawAt = 5500 * time.Millisecond, 15500 * time.Millisecond
	w := New(7)
	rt := w.Runtime("copy")
	var ticks, steady []time.Duration
	rt.Go("ticker", func() {
		for {
			rt.Sleep(time.Second)
			ticks = append(ticks, w.Now())
			steady = append(steady, rt.Steady())
		}
	})
	other := w.Runtime("other")
	otherTicks := 0
	other.Go("ticker", func() {
		for {
			other.Sleep(time.Second)
			otherTicks++
		}
	})
	w.Runtime("faults").After(freezeAt, func() { w.Freeze("copy", thawAt-freezeAt) })
	mustRun(t, w, 30*time.Second)

	for _, at := range ticks {
		if at > freezeAt && at < thawAt {
			t.Fatalf("the frozen copy ran at %s", at)
		}
	}
	if len(ticks) != 20 {
		t.Fatalf("the copy ticked %d times, want 5 before the freeze and 15 after: %v", len(ticks), ticks)
	}
	if ticks[4] != 5*time.Second || ticks[5] != thawAt {
		t.Fatalf("ticks around the freeze at %s and %s, want 5s and %s", ticks[4], ticks[5], thawAt)
	}
	if steady[5] != thawAt {
		t.Fatalf("after the freeze the steady clock showed %s, want %s: it counts while frozen", steady[5], thawAt)
	}
	if otherTicks != 30 {
		t.Fatalf("the other group ticked %d times, want 30", otherTicks)
	}
}

func TestKilledGroupRunsNoFurtherStep(t *testing.T) {
	w := New(3)
	rt := w.Runtime("copy")
	ticks, ticksAtKill := 0, -1
	deferred, afterRan, got := false, false, false
	rt.Go("ticker", func() {
		defer func() { deferred = true }()
		for {
			rt.Sleep(time.Second)
			ticks++
		}
	})
	rt.After(20*time.Second, func() { afterRan = true })
	q := rt.NewQueue(1)
	rt.Go("taker", func() {
		q.Take(-1)
		got = true
	})
	ctl := w.Runtime("faults")
	ctl.After(5500*time.Millisecond, func() {
		w.Kill("copy")
		ticksAtKill = ticks
	})
	ctl.After(10*time.Second, func() { q.Put("late") })
	w.Check("dead stays dead", func() error {
		if !w.Killed("copy") {
			return nil
		}
		if ticks != ticksAtKill {
			return errors.New("a task of the killed group ran")
		}
		if deferred {
			return errors.New("a deferred function of the killed group ran during the run")
		}
		return nil
	})
	mustRun(t, w, 30*time.Second)

	if !w.Killed("copy") || w.Killed("faults") {
		t.Fatal("Killed does not report the killed group")
	}
	if ticks != 5 {
		t.Fatalf("the copy ticked %d times, want 5", ticks)
	}
	if afterRan {
		t.Fatal("a timer of the killed group fired")
	}
	if got || q.Len() != 1 {
		t.Fatalf("a value was delivered to the killed group (queue holds %d)", q.Len())
	}
	if !deferred {
		t.Fatal("the task of the killed group was not unwound when the run ended")
	}
}

// readyTicks is what the tasks of readyTogether did.
type readyTicks struct {
	at      []time.Duration // the true time of every tick
	atFault int             // ticks so far when the fault happened, or -1 before it
}

// readyTogether starts eight tasks of the group "copy" that all become ready at 1s and
// count one tick each, and a task of another group that causes the fault at the same
// moment. The seed decides how many of the eight are still ready and have not ticked yet
// when the fault happens.
func readyTogether(w *World, fault func()) *readyTicks {
	r := &readyTicks{atFault: -1}
	rt := w.Runtime("copy")
	for range 8 {
		rt.Go("ticker", func() {
			rt.Sleep(time.Second)
			r.at = append(r.at, w.Now())
		})
	}
	w.Runtime("faults").After(time.Second, func() {
		fault()
		r.atFault = len(r.at)
	})
	return r
}

func TestFreezeHoldsTasksThatAreReady(t *testing.T) {
	const thawAt = 9 * time.Second
	held := 0
	for seed := uint64(1); seed <= 20; seed++ {
		w := New(seed)
		r := readyTogether(w, func() { w.Freeze("copy", 8*time.Second) })
		w.Check("frozen stands still", func() error {
			if r.atFault >= 0 && w.Now() < thawAt && len(r.at) != r.atFault {
				return errors.New("a task that was ready ran while its group was frozen")
			}
			return nil
		})
		mustRun(t, w, 30*time.Second)
		if r.atFault < 0 || len(r.at) != 8 {
			t.Fatalf("seed %d: %d of 8 tasks ticked (%d before the freeze)", seed, len(r.at), r.atFault)
		}
		for i, at := range r.at {
			want := time.Second
			if i >= r.atFault {
				want = thawAt
				held++
			}
			if at != want {
				t.Fatalf("seed %d: tick %d fell at %s, want %s", seed, i, at, want)
			}
		}
	}
	if held == 0 {
		t.Fatal("no seed froze the group while one of its tasks was ready")
	}
}

func TestKillStopsTasksThatAreReady(t *testing.T) {
	stopped := 0
	for seed := uint64(1); seed <= 20; seed++ {
		w := New(seed)
		r := readyTogether(w, func() { w.Kill("copy") })
		w.Check("dead stays dead", func() error {
			if r.atFault >= 0 && len(r.at) != r.atFault {
				return errors.New("a task that was ready ran after its group was killed")
			}
			return nil
		})
		mustRun(t, w, 30*time.Second)
		if r.atFault < 0 {
			t.Fatalf("seed %d: the group was not killed", seed)
		}
		stopped += 8 - len(r.at)
	}
	if stopped == 0 {
		t.Fatal("no seed killed the group while one of its tasks was ready")
	}
}

func TestInvariantsRunAtTheEndOfTheRun(t *testing.T) {
	w := New(41)
	rt := w.Runtime("copy")
	rt.Go("holder", func() { rt.Sleep(time.Second) })
	w.Check("held", func() error {
		if w.Now() > 30*time.Second {
			return errors.New("nobody held the lease for 30s")
		}
		return nil
	})
	var f *Failure
	if err := w.Run(time.Minute); !errors.As(err, &f) || f.Kind != "invariant" || f.Name != "held" || f.At != time.Minute {
		t.Fatalf("Run returned %v, want the invariant broken at 1m0s", err)
	}

	// The invariants read skewed clocks at the end, however far away it is.
	w = New(41)
	w.Skew("copy", MaxSkew)
	rt = w.Runtime("copy")
	w.Check("clock", func() error {
		if rt.Steady() < w.Now() {
			return fmt.Errorf("a clock at twice the rate shows %d after %d", rt.Steady(), w.Now())
		}
		return nil
	})
	mustRun(t, w, math.MaxInt64)
}

func TestKillHereStopsTheGroupAtThePoint(t *testing.T) {
	w := New(5)
	rt := w.Runtime("copy")
	var reached []int
	sibling := 0
	rt.Go("worker", func() {
		for i := 1; ; i++ {
			rt.Point("work")
			reached = append(reached, i)
			rt.Sleep(time.Second)
		}
	})
	rt.Go("sibling", func() {
		for {
			rt.Sleep(time.Second)
			sibling++
		}
	})
	w.OnPoint("copy", "work", KillHere().OnlyNth(3))
	mustRun(t, w, 30*time.Second)
	if !slices.Equal(reached, []int{1, 2}) {
		t.Fatalf("the worker passed the point at visits %v, want [1 2]", reached)
	}
	if !w.Killed("copy") || sibling > 2 {
		t.Fatalf("the group was not killed at the third visit (sibling ticked %d times)", sibling)
	}
}

func TestDelayHoldsOneTask(t *testing.T) {
	w := New(9)
	rt := w.Runtime("copy")
	var at []time.Duration
	sibling := 0
	rt.Go("worker", func() {
		for range 3 {
			rt.Point("send")
			at = append(at, w.Now())
			rt.Sleep(time.Second)
		}
	})
	rt.Go("sibling", func() {
		for {
			rt.Sleep(time.Second)
			sibling++
		}
	})
	w.OnPoint("copy", "send", Delay(4*time.Second).OnlyNth(2))
	mustRun(t, w, 10*time.Second)
	want := []time.Duration{0, 5 * time.Second, 6 * time.Second}
	if !slices.Equal(at, want) {
		t.Fatalf("the worker passed the point at %v, want %v", at, want)
	}
	if sibling != 10 {
		t.Fatalf("the sibling ticked %d times, want 10: a delay holds one task only", sibling)
	}
}

func TestFreezeHereFreezesTheGroup(t *testing.T) {
	w := New(13)
	rt := w.Runtime("copy")
	var trueTime, steady time.Duration
	sibling := 0
	rt.Go("worker", func() {
		rt.Sleep(time.Second)
		before := rt.Steady()
		rt.Point("mid")
		trueTime, steady = w.Now(), rt.Steady()-before
	})
	rt.Go("sibling", func() {
		for {
			rt.Sleep(time.Second)
			sibling++
		}
	})
	w.OnPoint("copy", "mid", FreezeHere(8*time.Second))
	mustRun(t, w, 9500*time.Millisecond)
	if trueTime != 9*time.Second || steady != 8*time.Second {
		t.Fatalf("the worker went on at %s after %s on its clock, want 9s and 8s", trueTime, steady)
	}
	if sibling > 2 {
		t.Fatalf("the sibling ticked %d times in a run with 8s of freeze", sibling)
	}
}

func TestFailFault(t *testing.T) {
	w := New(17)
	rt := w.Runtime("copy")
	var errs []error
	rt.Go("writer", func() {
		for range 3 {
			errs = append(errs, PointErr(rt, "write"))
		}
	})
	w.OnPoint("copy", "write", Fail().OnlyNth(2))
	mustRun(t, w, time.Second)
	if len(errs) != 3 || errs[0] != nil || !errors.Is(errs[1], ErrInjected) || errs[2] != nil {
		t.Fatalf("PointErr returned %v, want [nil, injected, nil]", errs)
	}
	if err := PointErr(core.NewRuntime(), "write"); err != nil {
		t.Fatalf("PointErr on the real runtime returned %v", err)
	}

	w = New(17)
	rt = w.Runtime("copy")
	rt.Go("writer", func() { rt.Point("write") })
	w.OnPoint("copy", "write", Fail())
	var f *Failure
	if err := w.Run(time.Second); !errors.As(err, &f) || f.Kind != "fault" || f.Name != "copy/writer" {
		t.Fatalf("a Fail fault on a plain Point gave %v, want a failure of kind fault", err)
	}
}

func TestQueue(t *testing.T) {
	w := New(11)
	rt := w.Runtime("copy")
	q := rt.NewQueue(2)
	if v, ok := q.Take(0); ok {
		t.Fatalf("Take(0) on an empty queue gave %v", v)
	}
	var got []any
	var puts []bool
	timedOut, timedOutAt := false, time.Duration(0)
	rt.Go("consumer", func() {
		for range 3 {
			v, ok := q.Take(-1)
			if !ok {
				panic("Take(-1) returned without a value")
			}
			got = append(got, v)
		}
		_, ok := q.Take(2 * time.Second)
		timedOut, timedOutAt = !ok, w.Now()
	})
	rt.Go("producer", func() {
		rt.Sleep(time.Second)
		for i := 1; i <= 4; i++ {
			puts = append(puts, q.Put(i))
		}
	})
	mustRun(t, w, time.Minute)
	if !slices.Equal(got, []any{1, 2, 3}) {
		t.Fatalf("the consumer took %v, want [1 2 3]", got)
	}
	if !slices.Equal(puts, []bool{true, true, true, false}) {
		t.Fatalf("Put returned %v: one value goes to the waiting taker, two fit, the fourth does not", puts)
	}
	if !timedOut || timedOutAt != 3*time.Second {
		t.Fatalf("Take(2s) ended at %s (timed out: %v), want a timeout at 3s", timedOutAt, timedOut)
	}
	if q.Len() != 0 {
		t.Fatalf("Len() = %d, want 0", q.Len())
	}
	if w.Runtime("copy") != rt {
		t.Fatal("one group name gave two runtimes")
	}
}

func TestAfterAndCancel(t *testing.T) {
	w := New(19)
	rt := w.Runtime("copy")
	ran := 0
	cancel1 := rt.After(time.Second, func() { ran++ })
	cancel2 := rt.After(2*time.Second, func() { ran += 10 })
	if !cancel2() || cancel2() {
		t.Fatal("cancel must report true once, then false")
	}
	mustRun(t, w, 10*time.Second)
	if ran != 1 {
		t.Fatalf("ran = %d, want 1: one timer fired, the cancelled one did not", ran)
	}
	if cancel1() {
		t.Fatal("cancel reported true after the function ran")
	}
}

func TestFailureCarriesSeedAndTrace(t *testing.T) {
	w := New(42)
	rt := w.Runtime("copy")
	n := 0
	rt.Go("counter", func() {
		for {
			rt.Sleep(time.Second)
			n++
		}
	})
	w.Check("small", func() error {
		if n >= 3 {
			return errors.New("n reached 3")
		}
		return nil
	})
	err := w.Run(time.Minute)
	var f *Failure
	if !errors.As(err, &f) {
		t.Fatalf("Run returned %v, want a *Failure", err)
	}
	if f.Seed != 42 || f.Kind != "invariant" || f.Name != "small" || f.Step != 4 || f.At != 3*time.Second {
		t.Fatalf("failure = %+v", f)
	}
	want := `kernel: invariant "small" at step 4, time 3s, seed 42: n reached 3
trace, last 4 lines:
  1 0s copy/counter#0 start
  2 1s copy/counter#0 sleep
  3 2s copy/counter#0 sleep
  4 3s copy/counter#0 sleep`
	if err.Error() != want {
		t.Fatalf("the failure reads\n%s\nwant\n%s", err, want)
	}
	if f.ReplayCommand() != "" {
		t.Fatalf("a World run by hand has the replay command %q", f.ReplayCommand())
	}
	if again := w.Run(time.Minute); again == nil || errors.As(again, &f) {
		t.Fatalf("a second Run returned %v, want an error that is no failure", again)
	}
}

func TestTraceLinesOfFaults(t *testing.T) {
	w := New(23)
	w.KeepTrace(-1)
	rt := w.Runtime("copy")
	rt.Go("worker", func() {
		rt.Point("a")
		_ = PointErr(rt, "b")
		rt.Point("c")
		rt.Point("d")
	})
	w.Skew("copy", -250)
	w.OnPoint("copy", "a", Delay(2*time.Second))
	w.OnPoint("copy", "b", Fail())
	w.OnPoint("copy", "c", FreezeHere(3*time.Second))
	w.OnPoint("copy", "d", KillHere())
	mustRun(t, w, time.Minute)
	want := []string{
		"0 0s copy skew -250",
		"1 0s copy/worker#0 start",
		"1 0s copy/worker#0 delay 2s at a",
		"2 2s copy/worker#0 point a",
		"2 2s copy/worker#0 fail at b",
		"3 2s copy/worker#0 point b",
		"3 2s copy freeze 3s at c",
		"4 5s copy/worker#0 point c",
		"4 5s copy kill at d",
	}
	if got := w.Trace(); !slices.Equal(got, want) {
		t.Fatalf("trace:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// The kept tail is the last n lines.
	w = New(23)
	w.KeepTrace(3)
	rt = w.Runtime("copy")
	rt.Go("worker", func() {
		for range 5 {
			rt.Sleep(time.Second)
		}
	})
	mustRun(t, w, time.Minute)
	tail := []string{"4 3s copy/worker#0 sleep", "5 4s copy/worker#0 sleep", "6 5s copy/worker#0 sleep"}
	if got := w.Trace(); !slices.Equal(got, tail) {
		t.Fatalf("tail:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tail, "\n"))
	}
}

func TestPanicAndLivelockAreFailures(t *testing.T) {
	w := New(29)
	rt := w.Runtime("copy")
	rt.Go("bad", func() {
		rt.Sleep(time.Second)
		panic("boom")
	})
	var f *Failure
	if err := w.Run(time.Minute); !errors.As(err, &f) {
		t.Fatalf("Run returned %v, want a failure", err)
	}
	if f.Kind != "panic" || f.Name != "copy/bad" || f.Err.Error() != "boom" || f.Stack == "" {
		t.Fatalf("failure = %+v", f)
	}

	w = New(29)
	w.StepLimit(100)
	rt = w.Runtime("copy")
	rt.Go("spinner", func() {
		for {
			rt.Point("spin")
		}
	})
	if err := w.Run(time.Minute); !errors.As(err, &f) || f.Kind != "livelock" || f.Step != 101 {
		t.Fatalf("a task that never waits gave %v, want a livelock at step 101", err)
	}
}

func TestBlockingOutsideATask(t *testing.T) {
	w := New(31)
	rt := w.Runtime("copy")
	rt.Point("nothing happens here")
	defer func() {
		if recover() == nil {
			t.Fatal("Sleep outside a task did not panic")
		}
	}()
	rt.Sleep(time.Second)
}

func TestRunEndsTasksThatSwallowPanics(t *testing.T) {
	w := New(37)
	rt := w.Runtime("copy")
	cleaned := 0
	rt.Go("first", func() {
		defer func() { cleaned++ }()
		rt.Sleep(time.Hour)
	})
	rt.Go("stubborn", func() {
		for {
			func() {
				defer func() { _ = recover() }()
				rt.Sleep(time.Second)
			}()
		}
	})
	rt.Go("last", func() {
		defer func() { cleaned++ }()
		for {
			rt.Sleep(time.Second)
		}
	})
	done := make(chan error, 1)
	go func() { done <- w.Run(10 * time.Second) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return: a task that swallows panics was not ended")
	}
	if cleaned != 2 {
		t.Fatalf("%d of 2 tasks ran their deferred functions when the run ended", cleaned)
	}
}

func TestEntropyFollowsFromTheSeed(t *testing.T) {
	read := func(seed uint64, group string) []byte {
		b := make([]byte, 32)
		if _, err := io.ReadFull(core.EntropyOf(New(seed).Runtime(group)), b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	if !bytes.Equal(read(1, "copy-a"), read(1, "copy-a")) {
		t.Fatal("one seed and one group gave two streams of random bytes")
	}
	if bytes.Equal(read(1, "copy-a"), read(1, "copy-b")) || bytes.Equal(read(1, "copy-a"), read(2, "copy-a")) {
		t.Fatal("two groups or two seeds gave the same random bytes")
	}
}

func TestPlantedBugIsFoundAndReplays(t *testing.T) {
	s := ToyLease(true)
	r := Explore(s, Seeds(1, 1000), 0)
	if r.OK() {
		t.Fatalf("the planted bug was not found: %s", r)
	}
	first := r.Failures[0]
	if first.Kind != "invariant" || first.Name != "one holder" {
		t.Fatalf("the first failure is not the planted bug:\n%v", first)
	}
	seed := strconv.FormatUint(first.Seed, 10)
	if want := "fingers-sim -scenario toy-lease-planted-bug -seed " + seed; first.ReplayCommand() != want {
		t.Fatalf("replay command %q, want %q", first.ReplayCommand(), want)
	}
	if !strings.Contains(first.Error(), "\nreplay: "+first.ReplayCommand()+"\n") {
		t.Fatalf("the failure does not print its replay command:\n%v", first)
	}
	for range 3 {
		again := Replay(s, first.Seed)
		if again == nil || again.Error() != first.Error() || again.Fingerprint != first.Fingerprint {
			t.Fatalf("seed %s did not replay:\n%v\nfirst:\n%v", seed, again, first)
		}
	}

	var out strings.Builder
	code := Main([]string{"-scenario", s.Name, "-seed", seed, "-trace", strconv.Itoa(DefaultTrace)}, &out, ToyLease(false), s)
	if code != ExitFailure || out.String() != first.Error()+"\n" {
		t.Fatalf("the command replayed seed %s with code %d and\n%s", seed, code, out.String())
	}

	// The result does not depend on the number of workers.
	one := Explore(s, Seeds(1, 1000), 1)
	if one.Failed != r.Failed || len(one.Failures) != len(r.Failures) {
		t.Fatalf("one worker found %d failures, many workers found %d", one.Failed, r.Failed)
	}
	for i := range one.Failures {
		if one.Failures[i].Error() != r.Failures[i].Error() {
			t.Fatalf("failure %d differs between one worker and many", i)
		}
	}
}

func TestToyLeaseHoldsOver2000Seeds(t *testing.T) {
	r := Explore(ToyLease(false), Seeds(1, 2000), 0)
	if !r.OK() {
		t.Fatalf("%s\n%v", r, r.Failures[0])
	}
	if r.Seeds != 2000 || r.Steps < 2000*90 {
		t.Fatalf("%s: too little ran", r)
	}
	if !raceEnabled && r.Elapsed > 10*time.Second {
		t.Fatalf("%s: 2,000 seeds must run in under 10s", r)
	}
}

func TestCommand(t *testing.T) {
	scenarios := []Scenario{ToyLease(false), ToyLease(true)}
	run := func(args ...string) (int, string) {
		var out strings.Builder
		code := Main(args, &out, scenarios...)
		return code, out.String()
	}
	if code, out := run("-list"); code != ExitOK || out != "toy-lease\ntoy-lease-planted-bug\n" {
		t.Fatalf("-list: code %d, output %q", code, out)
	}
	if code, out := run("-scenario", "missing"); code != ExitUsage || !strings.Contains(out, `no scenario "missing"`) {
		t.Fatalf("an unknown scenario: code %d, output %q", code, out)
	}
	if code, _ := run("-scenario", "toy-lease", "-seeds", "0"); code != ExitUsage {
		t.Fatalf("-seeds 0: code %d, want %d", code, ExitUsage)
	}
	if code, out := run("-scenario", "toy-lease", "-seeds", "50", "-first", "100", "-workers", "2"); code != ExitOK ||
		!strings.HasPrefix(out, "scenario toy-lease: 50 seeds, 0 failed, ") || strings.Count(out, "\n") != 1 {
		t.Fatalf("exploring 50 seeds: code %d, output %q", code, out)
	}
	steps, f := runSeed(scenarios[0], 5, DefaultTrace)
	if f != nil {
		t.Fatal(f)
	}
	want := fmt.Sprintf("scenario toy-lease seed 5: ok, %d steps\n", steps)
	if code, out := run("-scenario", "toy-lease", "-seed", "5"); code != ExitOK || out != want {
		t.Fatalf("replaying seed 5: code %d, output %q, want %q", code, out, want)
	}
}

// turnPoints is the number of scheduling points of one simulated turn of buildTurns.
const turnPoints = 24

// buildTurns sets up a run of the given number of turns with the shape of an engine turn:
// seven named steps, four tool calls that a second task carries out, and one wait.
func buildTurns(w *World, turns int) {
	rt := w.Runtime("copy")
	calls, results := rt.NewQueue(4), rt.NewQueue(4)
	steps := [...]string{"turn.start", "limits", "context", "request", "answer", "journal.1", "rows"}
	rt.Go("tools", func() {
		for {
			call, _ := calls.Take(-1)
			rt.Point("tool.run")
			results.Put(call)
		}
	})
	finished := 0
	rt.Go("run", func() {
		for range turns {
			for _, step := range steps {
				rt.Point(step)
			}
			for call := range 4 {
				calls.Put(call)
				results.Take(-1)
				rt.Point("journal.2")
			}
			rt.Sleep(time.Millisecond)
			finished++
		}
	})
	w.Check("turns", func() error {
		if finished > turns {
			return errors.New("more turns ran than were asked for")
		}
		return nil
	})
}

func TestSpeed(t *testing.T) {
	const turns = 20_000
	if raceEnabled || testing.Short() {
		t.Skip("the speed of the kernel is measured without the race detector")
	}
	best := 0.0
	for range 3 {
		started := time.Now()
		w := New(1)
		buildTurns(w, turns)
		mustRun(t, w, time.Hour)
		if w.Steps() < turns*turnPoints {
			t.Fatalf("%d steps ran, want at least %d", w.Steps(), turns*turnPoints)
		}
		best = max(best, turns/time.Since(started).Seconds())
	}
	if best < 50_000 {
		t.Fatalf("%.0f simulated turns a second, want at least 50,000", best)
	}
}

func BenchmarkTurn(b *testing.B) {
	w := New(1)
	buildTurns(w, b.N)
	b.ResetTimer()
	if err := w.Run(time.Duration(b.N+1) * time.Second); err != nil {
		b.Fatal(err)
	}
}
