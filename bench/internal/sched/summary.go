package sched

import (
	"cmp"
	"io"
	"maps"
	"slices"
	"time"
)

// Where says where time went.
type Where struct {
	Worked    time.Duration // on a processor
	System    time.Duration // in calls of the system
	Collected time.Duration // marking for the collector, or waiting because no marking was left to do
	Waited    time.Duration // for a processor
	Slept     time.Duration // for a timer or the network: here a timer that fired late
	Unknown   time.Duration // the trace does not say
}

func (w *Where) add(o Where) {
	w.Worked, w.System, w.Collected = w.Worked+o.Worked, w.System+o.System, w.Collected+o.Collected
	w.Waited, w.Slept, w.Unknown = w.Waited+o.Waited, w.Slept+o.Slept, w.Unknown+o.Unknown
}

// Sum returns all of it.
func (w Where) Sum() time.Duration {
	return w.Worked + w.System + w.Collected + w.Waited + w.Slept + w.Unknown
}

// Turns are the turns of a trace, or some of them.
type Turns struct {
	Marking []time.Duration // the own work of the turns that did some of it while the collector marked
	Calm    []time.Duration // that of the others
	Where   Where           // all their own work
	// Waiters counts the turns that waited for a processor for more than half of their own work.
	Waiters int
	// InPhases is the part of their own work, in time, that lies in the phases in which the collector marks.
	InPhases time.Duration
	// InStops is the part of their own work, in time, in which the world was stopped.
	InStops   time.Duration
	Functions []Function
}

// Function is what the profile of the processors saw on the way of the turns.
type Function struct {
	Name    string // the innermost function, and the one of the engine that called it
	Samples int
}

// Hold is what tasks did with a processor that they kept for more than 10 ms without a break, by the function at the end.
type Hold struct {
	Name              string // the innermost function at the end of the hold and the one of the engine that called it, with files
	Times             int
	Together, Longest time.Duration
	Samples           int // of the processor profile in it: one for each 10 ms in which the thread ran
}

// Stop is what the world stood still for one reason.
type Stop struct {
	Times             int
	Together, Longest time.Duration
}

// Summary is what a trace says.
type Summary struct {
	Took      time.Duration            // the trace
	Phases    int                      // in which the collector marks
	Marking   time.Duration            // the time in them
	Collector map[string]time.Duration // on processors, by the kind of the worker, and "assist"
	All, Slow Turns
	// While slow turns waited for a processor, the processors were busy with the collector, with other tasks, and with none.
	MeanwhileCollector, MeanwhileTasks, MeanwhileNothing time.Duration
	MeanwhileHeld                                        time.Duration // the part of MeanwhileTasks that lies in Holds
	Holds                                                []Hold        // the most time first
	Stops                                                map[string]Stop
}

// Read reads the text of a trace taken with so many processors. A turn is slow when its own work took longer than slow.
func Read(text io.Reader, slow time.Duration, processors int) (Summary, error) {
	s, err := read(text)
	if err != nil {
		return Summary{}, err
	}
	out := Summary{
		Took: time.Duration(s.last - s.first), Phases: len(s.marking), Marking: length(s.marking), Collector: map[string]time.Duration{},
	}
	out.Stops = map[string]Stop{}
	for name, list := range s.stops {
		stop := Stop{Times: len(list), Together: length(list)}
		for _, i := range list {
			stop.Longest = max(stop.Longest, time.Duration(i.to-i.from))
		}
		out.Stops[name] = stop
		s.stopped = append(s.stopped, list...)
	}
	s.stopped = joined(s.stopped)
	holds := map[string]Hold{}
	var all, slowOnes gathered
	for _, t := range s.turns {
		w := s.way(t)
		all.turn(w)
		if w.Sum() > slow {
			slowOnes.turn(w)
		}
	}
	out.All, out.Slow = all.turns(), slowOnes.turns()

	windows := joined(slowOnes.waits)
	for _, t := range s.tasks {
		out.Collector["assist"] += length(t.assists)
		for _, p := range t.spans {
			if p.state != working {
				continue
			}
			busy := time.Duration(within(p.from, p.to, windows))
			if p.kind == "" {
				out.MeanwhileTasks += busy
				if p.long() {
					out.MeanwhileHeld += time.Duration(p.to - p.from)
					h, took := holds[named(p.left)], time.Duration(p.to-p.from)
					h.Name, h.Times, h.Together, h.Longest = named(p.left), h.Times+1, h.Together+took, max(h.Longest, took)
					h.Samples += t.sampled(p.from, p.to)
					holds[h.Name] = h
				}
				continue
			}
			out.MeanwhileCollector += busy
			out.Collector[p.kind] += time.Duration(p.to - p.from)
		}
	}
	out.Holds = slices.SortedFunc(maps.Values(holds), func(a, b Hold) int {
		return cmp.Or(cmp.Compare(b.Together, a.Together), cmp.Compare(a.Name, b.Name))
	})
	out.MeanwhileNothing = max(0, length(windows)*time.Duration(processors)-out.MeanwhileCollector-out.MeanwhileTasks)
	return out, nil
}

// sampled counts the samples from a to b.
func (t *task) sampled(a, b int64) (n int) {
	for _, sample := range t.samples {
		if sample.at >= a && sample.at < b {
			n++
		}
	}
	return n
}

// way is how a turn came to its end.
type way struct {
	Where
	phases  time.Duration
	stops   time.Duration
	waits   []interval // for a processor
	samples []string
}

// way goes back from the end of a turn to its beginning, along what the turn had to wait for: a task that was woken by
// another one goes on in that one. So the parts add up to the own work of the turn, whatever tasks did it, and nothing counts
// that ran beside it.
func (s *schedule) way(t turn) way {
	var w way
	own := []interval{{t.began, t.asked}, {min(t.asked+t.takes, t.end), t.end}}
	id := t.task
	for at := t.end; at > t.began; {
		known := s.tasks[id]
		var p span
		i := -1
		if known != nil {
			i, _ = slices.BinarySearchFunc(known.spans, at, func(p span, at int64) int { return cmp.Compare(p.from, at) })
			i-- // the last one that began before
		}
		if i < 0 {
			w.Unknown += time.Duration(within(t.began, at, own))
			break
		}
		p = known.spans[i]
		from := max(p.from, t.began)
		for _, part := range own {
			if a, b := max(from, part.from), min(at, part.to); a < b {
				w.span(known, p, a, b)
				w.phases += time.Duration(within(a, b, s.marking))
				w.stops += time.Duration(within(a, b, s.stopped))
			}
		}
		if at = from; p.state != ready || p.by <= 0 {
			continue
		}
		if i == 0 || known.spans[i-1].state == waiting && !known.spans[i-1].stopped {
			id = p.by
		}
	}
	return w
}

// span counts the time from a to b, which lies in the span p of a task.
func (w *way) span(t *task, p span, a, b int64) {
	took := time.Duration(b - a)
	switch p.state {
	case working:
		assist := time.Duration(within(a, b, t.assists))
		w.Collected += assist
		w.Worked += took - assist
		for _, sample := range t.samples {
			if sample.at >= a && sample.at < b {
				w.samples = append(w.samples, named(sample.where))
			}
		}
	case calling:
		w.System += took
	case ready:
		w.Waited += took
		w.waits = append(w.waits, interval{a, b})
	case waiting:
		if p.stopped {
			w.Collected += took
		} else {
			w.Slept += took
		}
	}
}

// gathered adds turns up.
type gathered struct {
	out     Turns
	waits   []interval
	samples map[string]int
}

func (g *gathered) turn(w way) {
	own := w.Sum()
	if w.phases > 0 {
		g.out.Marking = append(g.out.Marking, own)
	} else {
		g.out.Calm = append(g.out.Calm, own)
	}
	if 2*w.Waited > own {
		g.out.Waiters++
	}
	g.out.Where.add(w.Where)
	g.out.InPhases += w.phases
	g.out.InStops += w.stops
	g.waits = append(g.waits, w.waits...)
	if g.samples == nil {
		g.samples = map[string]int{}
	}
	for _, name := range w.samples {
		g.samples[name]++
	}
}

func (g *gathered) turns() Turns {
	for name, n := range g.samples {
		g.out.Functions = append(g.out.Functions, Function{name, n})
	}
	slices.SortFunc(g.out.Functions, func(a, b Function) int {
		return cmp.Or(cmp.Compare(b.Samples, a.Samples), cmp.Compare(a.Name, b.Name))
	})
	return g.out
}

// joined makes a sorted list without overlaps.
func joined(list []interval) []interval {
	list = slices.SortedFunc(slices.Values(list), func(a, b interval) int { return cmp.Compare(a.from, b.from) })
	var out []interval
	for _, i := range list {
		if n := len(out); n > 0 && i.from <= out[n-1].to {
			out[n-1].to = max(out[n-1].to, i.to)
		} else {
			out = append(out, i)
		}
	}
	return out
}

// within returns how much of the time from a to b lies in the intervals of a sorted list without overlaps.
func within(a, b int64, list []interval) (n int64) {
	first, _ := slices.BinarySearchFunc(list, a, func(i interval, a int64) int { return cmp.Compare(i.to, a) })
	for _, i := range list[first:] {
		if i.from >= b {
			break
		}
		n += max(0, min(b, i.to)-max(a, i.from))
	}
	return n
}

func length(list []interval) (n time.Duration) {
	for _, i := range list {
		n += time.Duration(i.to - i.from)
	}
	return n
}
