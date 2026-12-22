package kernel

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The fingerprint of a schedule is FNV-1a with 64 bits, fed one number per step.
const (
	offset64 = 14695981039346656037
	prime64  = 1099511628211
)

// evKind names one kind of trace line.
type evKind uint8

const (
	evStart  evKind = iota // a step of a task that runs for the first time
	evSleep                // a step of a task that comes back from Sleep
	evTake                 // a step of a task that comes back from Queue.Take
	evPoint                // a step of a task that comes back from Point or PointErr
	evKill                 // a group was killed
	evFreeze               // a group was frozen
	evSkew                 // the skew of a group was set
	evDelay                // a Delay fault happened
	evFail                 // a Fail fault happened
)

// event is one trace line before it is written out.
type event struct {
	step uint64
	at   time.Duration
	kind evKind
	g    *group
	t    *task
	name string
	n    int64
}

// record adds one event to the fingerprint and to the kept part of the trace.
func (w *World) record(kind evKind, g *group, t *task, name string, n int64) {
	h := w.hash
	h = (h ^ uint64(kind)) * prime64
	h = (h ^ uint64(w.now)) * prime64
	h = (h ^ uint64(g.id)) * prime64
	if t != nil {
		h = (h ^ uint64(t.id+1)) * prime64
	}
	h = (h ^ uint64(n)) * prime64
	for i := 0; i < len(name); i++ {
		h = (h ^ uint64(name[i])) * prime64
	}
	w.hash = h

	if w.keep == 0 {
		return
	}
	e := event{step: w.steps, at: w.now, kind: kind, g: g, t: t, name: name, n: n}
	if w.keep < 0 || len(w.events) < w.keep {
		w.events = append(w.events, e)
	} else {
		w.events[w.count%uint64(w.keep)] = e
	}
	w.count++
}

// Fingerprint returns a number that stands for the whole schedule so far: two runs with
// the same fingerprint ran the same tasks in the same order at the same times.
func (w *World) Fingerprint() uint64 { return w.hash }

// Trace returns the kept part of the trace, the oldest line first. The format of a line
// is fixed in docs/architecture/failure-model.md.
func (w *World) Trace() []string {
	n := len(w.events)
	out := make([]string, 0, n)
	first := 0
	if w.keep > 0 && w.count > uint64(n) {
		first = int(w.count % uint64(w.keep))
	}
	for i := 0; i < n; i++ {
		out = append(out, w.events[(first+i)%n].String())
	}
	return out
}

// String writes the event as one trace line.
func (e event) String() string {
	var b strings.Builder
	b.WriteString(strconv.FormatUint(e.step, 10))
	b.WriteByte(' ')
	b.WriteString(e.at.String())
	b.WriteByte(' ')
	b.WriteString(e.g.name)
	if e.t != nil {
		b.WriteByte('/')
		b.WriteString(e.t.name)
		b.WriteByte('#')
		b.WriteString(strconv.Itoa(e.t.id))
	}
	b.WriteByte(' ')
	switch e.kind {
	case evStart:
		b.WriteString("start")
	case evSleep:
		b.WriteString("sleep")
	case evTake:
		b.WriteString("take")
	case evPoint:
		b.WriteString("point ")
		b.WriteString(e.name)
		return b.String()
	case evKill:
		b.WriteString("kill")
	case evFreeze:
		b.WriteString("freeze ")
		b.WriteString(time.Duration(e.n).String())
	case evSkew:
		b.WriteString("skew ")
		b.WriteString(strconv.FormatInt(e.n, 10))
	case evDelay:
		b.WriteString("delay ")
		b.WriteString(time.Duration(e.n).String())
	case evFail:
		b.WriteString("fail")
	}
	if e.name != "" {
		b.WriteString(" at ")
		b.WriteString(e.name)
	}
	return b.String()
}

// Failure is the first thing that went wrong in a run (FG30): which seed, what, when,
// and the tail of the trace. With the scenario and the seed the run can be repeated
// exactly.
type Failure struct {
	Scenario    string        // set by Explore and Replay; empty for a World run by hand
	Seed        uint64        // the seed of the World
	Kind        string        // "invariant", "panic", "livelock" or "fault"
	Name        string        // the invariant, or group/task for a panic and a fault
	Err         error         // what the invariant returned, or the panic as an error
	Step        uint64        // steps run when it happened
	At          time.Duration // true time when it happened
	Trace       []string      // the kept tail of the trace, the oldest line first
	Fingerprint uint64        // the fingerprint of the schedule up to the failure
	Stack       string        // the stack of a panic; not part of Error, it differs from build to build
}

// Unwrap returns the error behind the failure.
func (f *Failure) Unwrap() error { return f.Err }

// ReplayCommand returns the command that repeats the failure, or "" when the World was
// not run from a Scenario.
func (f *Failure) ReplayCommand() string {
	if f.Scenario == "" {
		return ""
	}
	return fmt.Sprintf("fingers-sim -scenario %s -seed %d", f.Scenario, f.Seed)
}

// Error writes the failure in the fixed form of docs/architecture/failure-model.md: one
// line that says what broke, the replay command, and the trace tail.
func (f *Failure) Error() string {
	var b strings.Builder
	b.WriteString("kernel: ")
	b.WriteString(f.Kind)
	if f.Name != "" {
		b.WriteString(" ")
		b.WriteString(strconv.Quote(f.Name))
	}
	fmt.Fprintf(&b, " at step %d, time %s, seed %d: %v", f.Step, f.At, f.Seed, f.Err)
	if cmd := f.ReplayCommand(); cmd != "" {
		b.WriteString("\nreplay: ")
		b.WriteString(cmd)
	}
	if len(f.Trace) > 0 {
		fmt.Fprintf(&b, "\ntrace, last %d lines:", len(f.Trace))
		for _, line := range f.Trace {
			b.WriteString("\n  ")
			b.WriteString(line)
		}
	}
	return b.String()
}
