package sched

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// The texts here have the form that "go tool trace -d=parsed" prints, with times that are easy to add up.

// goes is a task that changes its state, as Go 1.27 prints it; by is the task whose event it is, and -1 is none.
func goes(at, by, id int64, change, reason string) string {
	return fmt.Sprintf("M=1 P=0 G=%d StateTransition Time=%d GoID=%d %s Reason=%q\n", by, at, id, change, reason)
}

// ends is a turn that ends at a moment, with the moments of its beginning and of its request.
func ends(at, task, began, asked, takes int64) string {
	return fmt.Sprintf("M=1 P=0 G=%d Log Time=%d Task=0 Category=\"bench.turn\" Message=\"%d %d %d\"\nStack=\n\tmain.turn @ 0x1\n\t\tmain.go:1\n",
		task, at, at-began, at-asked, takes)
}

func ranges(at int64, kind, name, scope string) string {
	return fmt.Sprintf("M=1 P=0 G=1 %s Time=%d Name=%q Scope=%s\n", kind, at, name, scope)
}

const (
	marking = "GC concurrent mark phase"
	assist  = "GC mark assist"
)

func readAll(t *testing.T, slow time.Duration, processors int, lines ...string) Summary {
	t.Helper()
	s, err := Read(strings.NewReader(strings.Join(lines, "")), slow, processors)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The parts of the own work say whether a turn worked or waited. A part that is counted wrongly names a wrong cause.
func TestOwnWorkIsSplitAlongTheWayOfTheTurn(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		want  Where
	}{
		{"it worked, and once in the system", []string{
			goes(0, -1, 1, "Undetermined->Running", ""), goes(30, 1, 1, "Running->Syscall", ""), goes(40, 1, 1, "Syscall->Running", ""),
			ends(100, 1, 0, 0, 0),
		}, Where{Worked: 90, System: 10}},
		{"it waited for a processor, and so did the task that woke it", []string{
			goes(0, -1, 1, "Undetermined->Waiting", ""), goes(0, -1, 2, "Undetermined->Waiting", ""),
			goes(10, -1, 2, "Waiting->Runnable", ""), goes(50, 2, 2, "Runnable->Running", ""),
			goes(60, 2, 1, "Waiting->Runnable", ""), goes(90, 1, 1, "Runnable->Running", ""),
			ends(100, 1, 0, 0, 0),
		}, Where{Worked: 20, Waited: 70, Slept: 10}},
		{"it had to mark, and then waited for marking to do", []string{
			goes(0, -1, 1, "Undetermined->Running", ""),
			ranges(20, "RangeBegin", assist, "Goroutine(1)"), ranges(40, "RangeEnd", assist, "Goroutine(1)"),
			goes(50, 1, 1, "Running->Waiting", "GC mark assist wait for work"),
			goes(70, 9, 1, "Waiting->Runnable", ""), goes(80, 1, 1, "Runnable->Running", ""),
			ends(100, 1, 0, 0, 0),
		}, Where{Worked: 50, Collected: 40, Waited: 10}},
		{"the model takes 50 of it, and the timer is late", []string{
			goes(0, -1, 1, "Undetermined->Running", ""), goes(10, 1, 1, "Running->Waiting", "sleep"),
			goes(75, -1, 1, "Waiting->Runnable", ""), goes(80, 1, 1, "Runnable->Running", ""),
			ends(100, 1, 0, 10, 50),
		}, Where{Worked: 30, Slept: 15, Waited: 5}},
		{"it began before the trace", []string{
			goes(40, -1, 1, "Undetermined->Running", ""), ends(100, 1, 0, 0, 0),
		}, Where{Worked: 60, Unknown: 40}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := readAll(t, 0, 1, c.lines...).All.Where; got != c.want {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

// A phase that runs when the trace begins has no beginning in it. Without it a turn would count as undisturbed.
func TestATurnIsInsideAMarkingPhaseWhenItsOwnWorkIs(t *testing.T) {
	s := readAll(t, 40, 1,
		goes(0, -1, 1, "Undetermined->Running", ""), ranges(0, "RangeActive", marking, "Global"), ranges(10, "RangeEnd", marking, "Global"),
		ends(30, 1, 0, 0, 0),
		ranges(60, "RangeBegin", marking, "Global"), ranges(70, "RangeEnd", marking, "Global"), // while the model answers
		ends(100, 1, 30, 50, 30))
	if !slices.Equal(s.All.Marking, []time.Duration{30}) || !slices.Equal(s.All.Calm, []time.Duration{40}) || s.All.InPhases != 10 {
		t.Errorf("inside %v, outside %v, in phases %v; want 30, 40 and 10 ns", s.All.Marking, s.All.Calm, s.All.InPhases)
	}
	if s.Phases != 2 || s.Marking != 20 {
		t.Errorf("%d phases of %v, want 2 of 20 ns", s.Phases, s.Marking)
	}
	if n := len(s.Slow.Marking) + len(s.Slow.Calm); n != 0 {
		t.Errorf("%d turns are slow, want none: a turn at the bound is not above it", n)
	}
}

// Only what the turn itself did explains it, and the page names the function of the engine and its file.
func TestASampleNamesTheFunctionOfTheEngine(t *testing.T) {
	stack := "Stack=\n\truntime.mapassign @ 0x1\n\t\truntime/map.go:7\n" +
		"\tgithub.com/veyraco/fingers/prompt.(*Pieces).Add @ 0x2\n\t\tgithub.com/veyraco/fingers/prompt/pieces.go:12\n" +
		"\tgithub.com/veyraco/fingers/engine.(*actor).run @ 0x3\n\t\tgithub.com/veyraco/fingers/engine/actor.go:9\n"
	s := readAll(t, 0, 1,
		goes(0, -1, 1, "Undetermined->Running", ""), goes(0, -1, 2, "Undetermined->Running", ""),
		"M=1 P=0 G=1 StackSample Time=20\n"+stack, "M=2 P=1 G=2 StackSample Time=30\n"+stack, "M=1 P=0 G=1 StackSample Time=40\n"+stack,
		ends(100, 1, 0, 0, 0))
	want := []Function{{"runtime.mapassign, for prompt.(*Pieces).Add (prompt/pieces.go)", 2}}
	if !slices.Equal(s.All.Functions, want) {
		t.Errorf("got  %+v\nwant %+v", s.All.Functions, want)
	}
}

// Who has the processors while a slow turn waits is the difference between the collector and too much other work.
func TestTheProcessorsAreCountedWhileSlowTurnsWait(t *testing.T) {
	s := readAll(t, 50, 2,
		goes(0, -1, 1, "Undetermined->Running", ""), goes(0, -1, 2, "Undetermined->Waiting", ""), goes(0, -1, 9, "Undetermined->Waiting", ""),
		goes(10, 9, 9, "Runnable->Running", ""), "M=2 P=1 G=9 Label Time=10 Label=\"GC (dedicated)\" Resource=Goroutine(9)\n",
		goes(20, 1, 1, "Running->Runnable", ""), goes(30, 2, 2, "Runnable->Running", ""), goes(50, 9, 9, "Running->Waiting", ""),
		goes(60, 1, 1, "Runnable->Running", ""), ends(100, 1, 0, 0, 0))
	if s.MeanwhileCollector != 30 || s.MeanwhileTasks != 30 || s.MeanwhileNothing != 20 {
		t.Errorf("collector %d, tasks %d, nothing %d; want 30, 30 and 20", s.MeanwhileCollector, s.MeanwhileTasks, s.MeanwhileNothing)
	}
	if want := map[string]time.Duration{"dedicated": 40, "assist": 0}; !maps.Equal(s.Collector, want) {
		t.Errorf("the collector had %v, want %v", s.Collector, want)
	}
}

// A thread that stands still shows as a hold without samples, and the function at its end is what the page can name. The stack of
// who changed the state of the task comes second and names somebody else.
func TestALongHoldIsNamedByItsEnd(t *testing.T) {
	const ms = int64(time.Millisecond)
	interrupted := "TransitionStack=\n\truntime.asyncPreempt @ 0x1\n\t\truntime/preempt.s:7\n\truntime.memmove @ 0x2\n\t\truntime/memmove.s:9\n" +
		"\tgithub.com/veyraco/fingers/journal.pack @ 0x3\n\t\tgithub.com/veyraco/fingers/journal/record.go:12\n" +
		"\nStack=\n\tgithub.com/veyraco/fingers/engine.other @ 0x4\n\t\tgithub.com/veyraco/fingers/engine/actor.go:1\n"
	slept := "TransitionStack=\n\ttime.Sleep @ 0x5\n\t\truntime/time.go:3\n" + interrupted[strings.Index(interrupted, "\nStack="):]
	s := readAll(t, 0, 2,
		goes(0, -1, 1, "Undetermined->Running", ""), goes(0, -1, 2, "Undetermined->Waiting", ""),
		"M=1 P=0 G=1 StackSample Time=5\n",
		goes(30*ms, 1, 1, "Running->Runnable", "preempted")+interrupted, goes(35*ms, 1, 1, "Runnable->Running", ""),
		goes(45*ms, 1, 1, "Running->Runnable", "preempted")+interrupted, goes(50*ms, 1, 1, "Runnable->Running", ""), // not above 10 ms
		goes(52*ms, 2, 2, "Runnable->Running", ""), goes(72*ms, 2, 2, "Running->Waiting", "")+slept,
		goes(72*ms, 1, 1, "Running->Runnable", "preempted")+interrupted, goes(73*ms, 1, 1, "Runnable->Running", ""),
		ends(80*ms, 1, 0, 0, 0))
	want := []Hold{
		{"runtime.memmove (runtime/memmove.s), for journal.pack (journal/record.go)", 2, 52 * time.Millisecond, 30 * time.Millisecond, 1},
		{"time.Sleep (runtime/time.go)", 1, 20 * time.Millisecond, 20 * time.Millisecond, 0},
	}
	if !slices.Equal(s.Holds, want) {
		t.Errorf("got  %+v\nwant %+v", s.Holds, want)
	}
}

// Whether the slow turns wait for tasks that keep a processor is the part of their waiting that lies in long holds.
func TestLongHoldsAreCountedWhileSlowTurnsWait(t *testing.T) {
	const ms = int64(time.Millisecond)
	s := readAll(t, 0, 1,
		goes(0, -1, 1, "Undetermined->Waiting", ""), goes(0, -1, 2, "Undetermined->Running", ""), goes(0, -1, 3, "Undetermined->Waiting", ""),
		goes(5*ms, -1, 1, "Waiting->Runnable", ""), // only from here on
		goes(20*ms, 2, 2, "Running->Waiting", ""), goes(20*ms, 3, 3, "Runnable->Running", ""), goes(25*ms, 3, 3, "Running->Waiting", ""),
		goes(25*ms, 1, 1, "Runnable->Running", ""), ends(30*ms, 1, 30*ms, 0, 0))
	if s.MeanwhileTasks != 20*time.Millisecond || s.MeanwhileHeld != 15*time.Millisecond {
		t.Errorf("tasks %v, in long holds %v; want 20 ms and 15 ms", s.MeanwhileTasks, s.MeanwhileHeld)
	}
}

// When the world is stopped, no task works, whatever its state says. So the stops of all reasons count, and only their part in
// the own work of a turn explains it.
func TestStopsOfTheWorldAreCounted(t *testing.T) {
	const sweep, start = "stop-the-world (GC sweep termination)", "stop-the-world (start trace)"
	s := readAll(t, 0, 1,
		goes(0, -1, 1, "Undetermined->Running", ""), ranges(0, "RangeActive", start, "Goroutine(9)"), ranges(5, "RangeEnd", start, "Goroutine(9)"),
		ranges(20, "RangeBegin", sweep, "Goroutine(1)"), ranges(50, "RangeEnd", sweep, "Goroutine(1)"),
		ranges(60, "RangeBegin", sweep, "Goroutine(1)"), ranges(70, "RangeEnd", sweep, "Goroutine(1)"),
		ends(100, 1, 60, 55, 5)) // the model answers from 45 to 50
	want := map[string]Stop{start: {1, 5, 5}, sweep: {2, 40, 30}}
	if !maps.Equal(s.Stops, want) {
		t.Errorf("got  %v\nwant %v", s.Stops, want)
	}
	if s.All.InStops != 15 {
		t.Errorf("%d ns of the own work lie in stops, want 15", s.All.InStops)
	}
}

// The text that package runtime/pprof writes for the profile "mutex".
const profile = "--- mutex:\ncycles/second=2000000000\nsampling period=1\n" +
	"6000000 3 @ 0x1 0x2 0x3\n#\t0x1\t\truntime.unlock+0x1f\t\t\t\t\truntime/lock_spinbit.go:261\n" +
	"#\t0x2\t\truntime.(*mheap).allocSpan+0x2a\t\t\truntime/mheap.go:1300\n" +
	"#\t0x3\t\tgithub.com/veyraco/fingers/journal.pack+0x3\tgithub.com/veyraco/fingers/journal/record.go:12\n\n" +
	"2000000 1 @ 0x1 0x2 0x4\n#\t0x1\t\truntime.unlock+0x1f\t\t\t\t\truntime/lock_spinbit.go:261\n" +
	"#\t0x2\t\truntime.(*mheap).allocSpan+0x2b\t\t\truntime/mheap.go:1390\n" +
	"#\t0x4\t\tgithub.com/veyraco/fingers/journal.pack+0x9\tgithub.com/veyraco/fingers/journal/record.go:44\n\n" +
	"20000000 2 @ 0x5 0x6\n#\t0x5\tsync.(*Mutex).Unlock+0x5\t\t\t\t\tsync/mutex.go:65\n" +
	"#\t0x6\tgithub.com/veyraco/fingers/journal/mem.(*Store).Append+0x6\tgithub.com/veyraco/fingers/journal/mem/mem.go:80\n\n"

// The function that only lets a lock go is the same for all of them. The one above it held the lock, and that one is to be named.
func TestALockIsNamedByWhoHeldIt(t *testing.T) {
	got, err := ReadLocks(strings.NewReader(profile))
	want := []Lock{
		{"journal/mem.(*Store).Append (journal/mem/mem.go)", false, 10 * time.Millisecond, 2},
		{"runtime.(*mheap).allocSpan (runtime/mheap.go), for journal.pack (journal/record.go)", true, 4 * time.Millisecond, 4},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got  %+v, %v\nwant %+v", got, err, want)
	}
}

// A profile that was not understood would look like a hold without a wait.
func TestATextThatIsNoLockProfileIsRefused(t *testing.T) {
	for _, text := range []string{"", "something else\n", "--- mutex:\n6000000 3 @ 0x1\n", "cycles/second=1\nmany 3 @ 0x1\n"} {
		if got, err := ReadLocks(strings.NewReader(text)); err == nil {
			t.Errorf("%q was read as %v", text, got)
		}
	}
}

// Another version of Go may print another text. Zeros would then look like a result.
func TestATextWithoutATurnIsRefused(t *testing.T) {
	for _, text := range []string{
		"", "something else\n", goes(0, -1, 1, "Undetermined->Running", ""),
		"M=1 P=0 G=-1 StateTransition Time=0 GoID=1 other words\n" + ends(100, 1, 0, 0, 0),
	} {
		if _, err := Read(strings.NewReader(text), 0, 1); err == nil {
			t.Errorf("%q was read", text)
		}
	}
}
