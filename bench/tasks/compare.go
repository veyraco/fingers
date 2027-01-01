package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
)

// Several passes of two programs are compared job by job. A job is the unit: its passes are averaged first, and the
// interval comes from drawing whole jobs again, because three passes of one job are not three jobs. A figure that is
// not known for one job of one pass is not known for that program, and so is its difference.

const (
	resamples = 10000 // how often the jobs are drawn again
	seed      = 1     // fixed and printed, so that the same files give the same answer
)

const noDifferenceSeen = "no difference seen"

// namedPass is one result file of a program.
type namedPass struct {
	file string
	results
}

func readResults(file string) (results, error) {
	var r results
	data, err := os.ReadFile(file)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("%s: %w", file, err)
	}
	return r, nil
}

// readPasses reads the passes of one program. A file that is named twice would count a pass twice.
func readPasses(list string) ([]namedPass, error) {
	var out []namedPass
	for _, file := range strings.Split(list, ",") {
		if slices.ContainsFunc(out, func(p namedPass) bool { return p.file == file }) {
			return nil, fmt.Errorf("%s is named twice", file)
		}
		r, err := readResults(file)
		if err != nil {
			return nil, err
		}
		out = append(out, namedPass{file, r})
	}
	return out, nil
}

// byJob checks that every pass of both programs is of one set and holds every job once, and returns the ids of the
// jobs and, for each program, the results of every job over its passes.
func byJob(base, other []namedPass) (ids []string, sides [2]map[string][]result, err error) {
	if len(base) == 0 || len(other) == 0 {
		return nil, sides, errors.New("both programs need a pass")
	}
	first := base[0]
	for _, p := range append(slices.Clone(base), other...) {
		if p.Form != first.Form {
			return nil, sides, fmt.Errorf("%s and %s are result files of different forms", first.file, p.file)
		}
		if p.Set != first.Set {
			return nil, sides, fmt.Errorf("%s and %s are passes of different sets", first.file, p.file)
		}
		for _, j := range p.Jobs {
			if !slices.Contains(ids, j.ID) {
				ids = append(ids, j.ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil, sides, errors.New("the passes hold no job")
	}
	slices.Sort(ids)
	for s, passes := range [2][]namedPass{base, other} {
		sides[s] = map[string][]result{}
		for _, p := range passes {
			if !slices.Equal(p.Command, passes[0].Command) {
				return nil, sides, fmt.Errorf("%s and %s are not of one command: they are not passes of one program", passes[0].file, p.file)
			}
			seen := map[string]bool{}
			for _, j := range p.Jobs {
				if seen[j.ID] {
					return nil, sides, fmt.Errorf("%s holds the job %s twice", p.file, j.ID)
				}
				seen[j.ID] = true
				sides[s][j.ID] = append(sides[s][j.ID], j)
			}
			for _, id := range ids {
				if !seen[id] {
					return nil, sides, fmt.Errorf("%s lacks the job %s", p.file, id)
				}
			}
		}
	}
	return ids, sides, nil
}

// measureOf is one figure of a job; nil: not known.
type measureOf struct {
	name  string
	value func(result) *float64
}

var measures = []measureOf{
	{"solved jobs", func(r result) *float64 {
		v := 0.0
		if r.Solved {
			v = 1
		}
		return &v
	}},
	{"cost of a pass (USD)", func(r result) *float64 { return r.Cost }},
	{"steps of a pass", func(r result) *float64 {
		if r.Steps == nil {
			return nil
		}
		v := float64(*r.Steps)
		return &v
	}},
	{"seconds of a pass", func(r result) *float64 { return &r.Seconds }},
}

// mean is the mean of a figure over the passes of one job, or nil when one pass does not know it.
func mean(passes []result, value func(result) *float64) *float64 {
	total := 0.0
	for _, r := range passes {
		v := value(r)
		if v == nil {
			return nil
		}
		total += *v
	}
	total /= float64(len(passes))
	return &total
}

// difference is one figure of both programs over a whole pass, and other minus base with its 95 % interval.
type difference struct {
	Name              string
	Base, Other, Diff *float64
	Low, High         float64 // of Diff, when it is known
	Verdict           string  // noDifferenceSeen, "higher", "lower" or notKnown
}

func paired(ids []string, sides [2]map[string][]result, m measureOf) difference {
	d := difference{Name: m.name, Verdict: notKnown}
	var totals [2]*float64
	perJob := make([]float64, len(ids))
	for s, side := range sides {
		total, known := 0.0, true
		for i, id := range ids {
			v := mean(side[id], m.value)
			if v == nil {
				known = false
				break
			}
			total += *v
			perJob[i] += float64(2*s-1) * *v // minus base, plus other
		}
		if known {
			totals[s] = &total
		}
	}
	d.Base, d.Other = totals[0], totals[1]
	if d.Base == nil || d.Other == nil {
		return d
	}
	diff := *d.Other - *d.Base
	d.Diff = &diff
	d.Low, d.High = interval(perJob)
	switch {
	case d.Low > 1e-12:
		d.Verdict = "higher"
	case d.High < -1e-12:
		d.Verdict = "lower"
	default:
		d.Verdict = noDifferenceSeen
	}
	return d
}

// interval is the 95 % percentile interval of the sum of the differences of the jobs, from drawing as many jobs as
// there are, again and again. Every figure draws the same jobs.
func interval(perJob []float64) (low, high float64) {
	random := rand.New(rand.NewPCG(seed, seed)) //nolint:gosec // a fixed seed is wanted: the same files give the same answer
	sums := make([]float64, resamples)
	for i := range sums {
		for range perJob {
			sums[i] += perJob[random.IntN(len(perJob))]
		}
	}
	slices.Sort(sums)
	last := float64(resamples - 1)
	return sums[int(math.Floor(0.025*last))], sums[int(math.Ceil(0.975*last))]
}

// comparePasses writes each job of both programs side by side and then the differences with their intervals.
func comparePasses(base, other []namedPass, out io.Writer) error {
	ids, sides, err := byJob(base, other)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%d jobs, base %d passes, other %d passes, paired job by job; 95 %% interval of other minus base from %d resamples of whole jobs, seed %d\n",
		len(ids), len(base), len(other), resamples, seed)
	fmt.Fprintln(out, "for each job, the mean of its passes, base then other:")
	for _, id := range ids {
		fmt.Fprintf(out, "%-28s", id)
		for _, m := range measures {
			short, _, _ := strings.Cut(m.name, " ")
			fmt.Fprintf(out, " %s %s / %s", short, show(mean(sides[0][id], m.value)), show(mean(sides[1][id], m.value)))
		}
		fmt.Fprintln(out)
	}
	for _, m := range measures {
		d := paired(ids, sides, m)
		span := notKnown
		if d.Diff != nil {
			span = show(&d.Low) + " to " + show(&d.High)
		}
		fmt.Fprintf(out, "%-22s base %s, other %s, difference %s, 95 %% interval %s: %s\n",
			d.Name, show(d.Base), show(d.Other), show(d.Diff), span, d.Verdict)
	}
	return nil
}
