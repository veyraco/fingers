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
