// Package sched reads an execution trace of a benchmark and says where the own work of the turns went: whether their tasks
// worked or waited for a processor, and what the collector did meanwhile.
//
// It reads the text that "go tool trace -d=parsed" prints, because the standard library has no public reader of traces. Read
// refuses a text without a turn, so another form of it in a later version of Go shows as an error and never as zeros.
package sched

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"runtime/trace"
	"slices"
	"strconv"
	"strings"
	"time"
)

// turnWord is the category of the notes that Turn leaves in a trace.
const turnWord = "bench.turn"

// Turn notes in the trace, when one is taken, that a turn ends now. The task that ends the turn calls it. The turn began so
// long ago, its request went to the model so long ago, and the answer was asked to take so long. What is left is own work.
func Turn(began, asked, takes time.Duration) {
	if trace.IsEnabled() {
		trace.Logf(context.Background(), turnWord, "%d %d %d", int64(began), int64(asked), int64(takes))
	}
}

// state is what a task does during a span.
type state uint8

const (
	waiting state = iota // for something else than a processor, or it has ended
	ready                // it could go on and has no processor
	working              // on a processor
	calling              // in a call of the system
)

// stateOf reads the word of the tool for a state.
func stateOf(word string) state {
	switch word {
	case "Runnable":
		return ready
	case "Running":
		return working
	case "Syscall":
		return calling
	}
	return waiting
}

// span is a time in which a task did not change its state. The next span of the task begins where it ends.
type span struct {
	from, to int64
	state    state
	stopped  bool   // waiting for the collector: the task owes marking and finds none to do
	by       int64  // of a ready span: the task whose event made it so; not above zero: a timer or the network did
	kind     string // of a worker of the collector: dedicated, fractional or idle; "" for every other task
}

type interval struct{ from, to int64 }

// open is the end of an interval that has none yet.
const open = math.MaxInt64

type sample struct {
	at    int64
	where string
}

type task struct {
	spans   []span
	assists []interval // in which it marks for the collector, because it allocates
	samples []sample   // of the processor profile
}

// turn is one turn. Its own work lies before asked and behind asked+takes.
type turn struct{ task, began, asked, takes, end int64 }

// schedule is what a trace says about the tasks.
type schedule struct {
	tasks       map[int64]*task
	turns       []turn
	marking     []interval // the phases in which the collector marks
	first, last int64
}

// read reads the text of a trace.
func read(r io.Reader) (*schedule, error) {
	s := &schedule{tasks: map[int64]*task{}, first: math.MaxInt64}
	in := bufio.NewReaderSize(r, 1<<20)
	var sampled *sample // the sample whose stack is being read
	var function string
	for {
		line, err := in.ReadSlice('\n')
		switch {
		case bytes.HasPrefix(line, []byte("M=")):
			sampled, function = s.event(string(bytes.TrimSpace(line))), ""
		case sampled == nil:
		case bytes.HasPrefix(line, []byte("\t\t")):
			sampled.frame(function, string(bytes.TrimSpace(line)))
		case bytes.HasPrefix(line, []byte("\t")):
			function, _, _ = strings.Cut(string(bytes.TrimSpace(line)), " @ ")
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	for _, t := range s.tasks {
		if n := len(t.spans); n > 0 {
			t.spans[n-1].to = s.last
		}
		end(t.assists, s.last)
	}
	end(s.marking, s.last)
	if len(s.turns) == 0 {
		return nil, errors.New("the trace has no turn that could be read")
	}
	if !s.worked() {
		return nil, errors.New("no task of the trace is ever on a processor: this version of Go prints another text")
	}
	return s, nil
}

// worked reports whether a task was on a processor. Without one the changes of state were not understood.
func (s *schedule) worked() bool {
	for _, t := range s.tasks {
		if slices.ContainsFunc(t.spans, func(p span) bool { return p.state == working }) {
			return true
		}
	}
	return false
}

// home is the path of the engine in the name of a function and, in a program built with -trimpath, in that of a file.
const home = "github.com/veyraco/fingers/"

// frame adds one function of the stack, the innermost first. The sample keeps that one, and the first of the engine above it
// with its file.
func (s *sample) frame(function, file string) {
	name, ours := strings.CutPrefix(function, home)
	if ours {
		if at := strings.LastIndexByte(file, ':'); at >= 0 {
			file = file[:at]
		}
		name += " (" + strings.TrimPrefix(file, home) + ")"
	}
	switch {
	case s.where == "":
		s.where = name
	case ours && !strings.HasSuffix(s.where, ".go)"):
		s.where += ", for " + name
	}
}

func (s *schedule) task(id int64) *task {
	t := s.tasks[id]
	if t == nil {
		t = new(task)
		s.tasks[id] = t
	}
	return t
}

// event reads the first line of an event. It returns the new sample when the event is one: its stack follows.
func (s *schedule) event(line string) *sample {
	at, ok := number(line, " Time=")
	words := strings.SplitN(line, " ", 5) // the thread, the processor, the task, the kind and the rest
	if !ok || len(words) < 5 {
		return nil
	}
	s.first, s.last = min(s.first, at), max(s.last, at)
	actor, _ := number(line, " G=") // not above zero: the event belongs to no task
	switch words[3] {
	case "StateTransition":
		id, ok := number(line, " GoID=")
		if !ok {
			return nil // of a processor
		}
		_, change, _ := strings.Cut(line, " GoID=") // "7 Runnable->Running"; Go 1.27 prints the reason behind it, Go 1.25 in front
		_, after, _ := strings.Cut(change, "->")
		after, _, _ = strings.Cut(after, " ")
		t := s.task(id)
		if n := len(t.spans); n > 0 {
			t.spans[n-1].to = at
		}
		stopped := quoted(line, " Reason=") == "GC mark assist wait for work"
		t.spans = append(t.spans, span{from: at, to: open, state: stateOf(after), stopped: stopped, by: actor})
	case "Label":
		id, ok := number(line, " Resource=Goroutine(")
		if kind, is := strings.CutPrefix(quoted(line, " Label="), "GC ("); ok && is {
			if t := s.task(id); len(t.spans) > 0 {
				t.spans[len(t.spans)-1].kind = strings.TrimSuffix(kind, ")")
			}
		}
	case "RangeBegin", "RangeActive", "RangeEnd":
		begins := words[3] != "RangeEnd"
		switch quoted(line, " Name=") {
		case "GC concurrent mark phase":
			s.marking = edge(s.marking, at, begins)
		case "GC mark assist":
			if id, ok := number(line, " Scope=Goroutine("); ok {
				t := s.task(id)
				t.assists = edge(t.assists, at, begins)
			}
		}
	case "Log":
		var began, asked, takes int64
		if quoted(line, " Category=") != turnWord {
			return nil
		}
		if n, _ := fmt.Sscan(quoted(line, " Message="), &began, &asked, &takes); n == 3 {
			s.turns = append(s.turns, turn{task: actor, began: at - began, asked: at - asked, takes: takes, end: at})
		}
	case "StackSample":
		if actor > 0 {
			t := s.task(actor)
			t.samples = append(t.samples, sample{at: at})
			return &t.samples[len(t.samples)-1]
		}
	}
	return nil
}

// edge adds the beginning or the end of an interval. An open one that is named again, as every part of a trace does it, stays.
func edge(list []interval, at int64, begins bool) []interval {
	n := len(list)
	running := n > 0 && list[n-1].to == open
	switch {
	case begins && !running:
		return append(list, interval{at, open})
	case !begins && running:
		list[n-1].to = at
	}
	return list
}

// end closes the last interval, when the trace ended in it.
func end(list []interval, at int64) {
	if n := len(list); n > 0 && list[n-1].to == open {
		list[n-1].to = at
	}
}

// number reads the number behind a key.
func number(line, key string) (int64, bool) {
	_, text, ok := strings.Cut(line, key)
	if !ok {
		return 0, false
	}
	if at := strings.IndexAny(text, " )"); at >= 0 {
		text = text[:at]
	}
	n, err := strconv.ParseInt(text, 10, 64)
	return n, err == nil
}

// quoted reads the text in quotes behind a key.
func quoted(line, key string) string {
	_, text, ok := strings.Cut(line, key)
	if !ok {
		return ""
	}
	prefix, err := strconv.QuotedPrefix(text)
	if err != nil {
		return ""
	}
	text, _ = strconv.Unquote(prefix)
	return text
}
