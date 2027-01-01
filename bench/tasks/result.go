package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
)

// resultForm is the version of the form of a result file. It rises when results of before and after a change must not
// be set beside each other. A file without it is of the first form. 2: the order says that only the working folder may
// be changed, and every run has an empty TMPDIR of its own.
const resultForm = 2

// results is one pass of a harness over the set.
type results struct {
	Form    int      `json:"form"`
	Set     string   `json:"set"` // the hash of the job files
	Command []string `json:"command"`
	Jobs    []result `json:"jobs"`
	Total   total    `json:"total"`
}

// total sums a pass. A figure that is not known for one job is not known for the pass.
type total struct {
	Jobs          int      `json:"jobs"`
	Solved        int      `json:"solved"`
	CostPerSolved *float64 `json:"cost_usd_per_solved_job"` // all that was spent, the failed jobs too, for each solved one
	Steps         *int     `json:"steps"`
	Seconds       float64  `json:"seconds"`        // of all jobs together
	MiddleSeconds float64  `json:"seconds_middle"` // the middle value of the time of the jobs
	CachedShare   *float64 `json:"cached_input_share"`
}

func sum(jobs []result) total {
	t := total{Jobs: len(jobs)}
	cost, costKnown, steps, stepsKnown := 0.0, true, 0, true
	var seconds []float64
	var usage []tokens
	usageKnown := true
	for _, r := range jobs {
		if r.Solved {
			t.Solved++
		}
		t.Seconds += r.Seconds
		seconds = append(seconds, r.Seconds)
		if r.Cost == nil {
			costKnown = false
		} else {
			cost += *r.Cost
		}
		if r.Steps == nil {
			stepsKnown = false
		} else {
			steps += *r.Steps
		}
		usageKnown = usageKnown && len(r.Usage) > 0
		usage = append(usage, r.Usage...)
	}
	t.MiddleSeconds = middle(seconds)
	if costKnown && t.Solved > 0 {
		per := cost / float64(t.Solved)
		t.CostPerSolved = &per
	}
	if stepsKnown {
		t.Steps = &steps
	}
	if usageKnown {
		t.CachedShare = cachedShare(usage)
	}
	return t
}

// middle returns the middle value, the mean of the two middle ones when their number is even, and 0 for none.
func middle(values []float64) float64 {
	n := len(values)
	if n == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(values))
	return (sorted[(n-1)/2] + sorted[n/2]) / 2
}

// line is the verdict on one figure of a comparison.
type line struct {
	Name        string
	Base, Other *float64
	Floor       float64
	Verdict     string // "no difference", "higher", "lower" or "not known"
}

const noDifference, notKnown = "no difference", "not known"

// compare compares other with two passes of the base harness. What those two differ by is the noise floor; a
// difference from their mean that is not above it is no difference. For the solved jobs the floor is the number of
// jobs that the two passes decided differently, so that two opposite changes do not cancel each other.
func compare(first, second, other results) ([]line, error) {
	ids := func(r results) []string {
		var out []string
		for _, j := range r.Jobs {
			out = append(out, j.ID)
		}
		slices.Sort(out)
		return out
	}
	if first.Form != second.Form || first.Form != other.Form {
		return nil, errors.New("the results are not of one form: results of before and after a change of it are not compared")
	}
	if first.Set != second.Set || first.Set != other.Set || !slices.Equal(ids(first), ids(second)) || !slices.Equal(ids(first), ids(other)) {
		return nil, errors.New("the results are not of one set and the same jobs")
	}
	if !slices.Equal(first.Command, second.Command) {
		return nil, errors.New("the first two results are not of one command: they cannot give the noise floor")
	}
	solved := map[string]bool{}
	for _, j := range first.Jobs {
		solved[j.ID] = j.Solved
	}
	flips := 0
	for _, j := range second.Jobs {
		if solved[j.ID] != j.Solved {
			flips++
		}
	}
	a, b, c := sum(first.Jobs), sum(second.Jobs), sum(other.Jobs)
	number := func(n int) *float64 { f := float64(n); return &f }
	steps := func(n *int) *float64 {
		if n == nil {
			return nil
		}
		return number(*n)
	}
	figure := func(name string, x, y, z *float64, floor *float64) line {
		l := line{Name: name, Other: z, Verdict: notKnown}
		if x != nil && y != nil {
			mean := (*x + *y) / 2
			l.Base, l.Floor = &mean, math.Abs(*x-*y)
		}
		if floor != nil {
			l.Floor = *floor
		}
		if l.Base == nil || z == nil {
			return l
		}
		switch d := *z - *l.Base; {
		case math.Abs(d) <= l.Floor+1e-12:
			l.Verdict = noDifference
		case d > 0:
			l.Verdict = "higher"
		default:
			l.Verdict = "lower"
		}
		return l
	}
	return []line{
		figure("solved jobs", number(a.Solved), number(b.Solved), number(c.Solved), number(flips)),
		figure("cost per solved job (USD)", a.CostPerSolved, b.CostPerSolved, c.CostPerSolved, nil),
		figure("steps", steps(a.Steps), steps(b.Steps), steps(c.Steps), nil),
		figure("seconds", &a.Seconds, &b.Seconds, &c.Seconds, nil),
		figure("share of cached input", a.CachedShare, b.CachedShare, c.CachedShare, nil),
	}, nil
}

func show(v *float64) string {
	if v == nil {
		return notKnown
	}
	return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.4f", *v), "0"), ".")
}

func printResult(w io.Writer, r result) {
	steps := notKnown
	if r.Steps != nil {
		steps = fmt.Sprint(*r.Steps)
	}
	verdict := "solved"
	if !r.Solved {
		why, _, _ := strings.Cut(r.Why, "\n")
		verdict = "not solved: " + why
	}
	if r.WorkCheckPassed != nil {
		if *r.WorkCheckPassed {
			verdict += " (the check of the work itself would have passed)"
		} else {
			verdict += " (the check of the work itself would not have passed)"
		}
	}
	if len(r.LeftBehind) > 0 {
		verdict += "; left behind: " + strings.Join(r.LeftBehind, ", ")
	}
	fmt.Fprintf(w, "%-28s cost %s, steps %s, %.1f s, cached %s, %s\n", r.ID, show(r.Cost), steps, r.Seconds, show(r.CachedShare), verdict)
}

func printTotal(w io.Writer, t total) {
	var steps *float64
	if t.Steps != nil {
		f := float64(*t.Steps)
		steps = &f
	}
	fmt.Fprintf(w, "solved %d of %d, cost per solved job %s USD, steps %s, %.1f s (middle %.1f s), cached %s\n",
		t.Solved, t.Jobs, show(t.CostPerSolved), show(steps), t.Seconds, t.MiddleSeconds, show(t.CachedShare))
}
