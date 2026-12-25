// Package sched reads an execution trace of a benchmark and says where the own work of the turns went: whether their tasks
// worked or waited for a processor, what the collector did meanwhile, who held a processor without a break, and when the world
// was stopped. ReadLocks reads the profile of the locks that belongs to such a trace.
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
	left     string // of a working span that is a long hold: where the task was at its end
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
	marking     []interval            // the phases in which the collector marks
	stops       map[string][]interval // in which the world stood still, by their name with the reason in it
	stopped     []interval            // all of stops, without overlaps; Read fills it
	first, last int64
}

// read reads the text of a trace.
func read(r io.Reader) (*schedule, error) {
	s := &schedule{tasks: map[int64]*task{}, stops: map[string][]interval{}, first: math.MaxInt64}
	in := bufio.NewReaderSize(r, 1<<20)
	var where *string // what the stack that is being read names
	var files bool    // it names the file of its innermost function too
	var function string
	stacks := 0 // of the event
	for {
		line, err := in.ReadSlice('\n')
		switch {
		case bytes.HasPrefix(line, []byte("M=")):
			where, files = s.event(string(bytes.TrimSpace(line)))
			function, stacks = "", 0
		case where == nil:
		case bytes.HasSuffix(bytes.TrimSpace(line), []byte("Stack=")):
			if stacks++; stacks > 2 {
				where = nil // the first one is that of the task that changed its state, this one that of who did it
			}
		case bytes.HasPrefix(line, []byte("\t\t")):
			*where = frame(*where, function, string(bytes.TrimSpace(line)), files)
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
	for _, list := range s.stops {
		end(list, s.last)
	}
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

// frame adds one function of a stack, the innermost first, to where. That one is kept, with its file when files is set, and the
// first of the engine above it with its file.
func frame(where, function, file string, files bool) string {
	name, ours := strings.CutPrefix(function, home)
	if ours || files {
		if at := strings.LastIndexByte(file, ':'); at >= 0 {
			file = file[:at]
		}
		name += " (" + strings.TrimPrefix(file, home) + ")"
	}
	switch {
	case where == "" && strings.HasPrefix(function, "runtime.asyncPreempt"):
		return "" // the signal that interrupts a task, and not where it was
	case where == "":
		if ours {
			name += engine
		}
		return name
	case ours && !strings.HasSuffix(where, engine):
		return where + ", for " + name + engine
	}
	return where
}

// engine marks a text of frame that names a function of the engine already. named takes it away.
const engine = "\x00"

// named is the finished text of frame.
func named(where string) string {
	if where == "" {
		return "unknown"
	}
	return strings.TrimSuffix(where, engine)
}

func (s *schedule) task(id int64) *task {
	t := s.tasks[id]
	if t == nil {
		t = new(task)
		s.tasks[id] = t
	}
	return t
}

// longHold is how long a task holds a processor without a break before the hold is named: the runtime asks a task to give
// way after 10 ms.
const longHold = 10 * time.Millisecond

// event reads the first line of an event. When the stack behind it says where a sample was taken or where a long hold ended, it
// returns the place for that, and whether every file is wanted.
func (s *schedule) event(line string) (where *string, files bool) {
	at, ok := number(line, " Time=")
	words := strings.SplitN(line, " ", 5) // the thread, the processor, the task, the kind and the rest
	if !ok || len(words) < 5 {
		return nil, false
	}
	s.first, s.last = min(s.first, at), max(s.last, at)
	actor, _ := number(line, " G=") // not above zero: the event belongs to no task
	switch words[3] {
	case "StateTransition":
		id, ok := number(line, " GoID=")
		if !ok {
			return nil, false // of a processor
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
		if n := len(t.spans) - 1; n > 0 && t.spans[n-1].long() {
			return &t.spans[n-1].left, true
		}
	case "Label":
		id, ok := number(line, " Resource=Goroutine(")
		if kind, is := strings.CutPrefix(quoted(line, " Label="), "GC ("); ok && is {
			if t := s.task(id); len(t.spans) > 0 {
				t.spans[len(t.spans)-1].kind = strings.TrimSuffix(kind, ")")
			}
		}
	case "RangeBegin", "RangeActive", "RangeEnd":
		begins := words[3] != "RangeEnd"
		switch name := quoted(line, " Name="); name {
		case "GC concurrent mark phase":
			s.marking = edge(s.marking, at, begins)
		case "GC mark assist":
			if id, ok := number(line, " Scope=Goroutine("); ok {
				t := s.task(id)
				t.assists = edge(t.assists, at, begins)
			}
		default:
			if strings.HasPrefix(name, "stop-the-world (GC") {
				s.stops[name] = edge(s.stops[name], at, begins)
			}
		}
	case "Log":
		var began, asked, takes int64
		if quoted(line, " Category=") != turnWord {
			return nil, false
		}
		if n, _ := fmt.Sscan(quoted(line, " Message="), &began, &asked, &takes); n == 3 {
			s.turns = append(s.turns, turn{task: actor, began: at - began, asked: at - asked, takes: takes, end: at})
		}
	case "StackSample":
		if actor > 0 {
			t := s.task(actor)
			t.samples = append(t.samples, sample{at: at})
			return &t.samples[len(t.samples)-1].where, false
		}
	}
	return nil, false
}

// long reports whether a task held a processor in this span for longer than longHold. The workers of the collector are counted
// elsewhere.
func (p span) long() bool {
	return p.state == working && p.kind == "" && p.to != open && time.Duration(p.to-p.from) > longHold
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
