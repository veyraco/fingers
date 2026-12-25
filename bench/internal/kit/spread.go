package kit

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// Spread runs a program several times on one machine and says how far its numbers lie apart. One run of a benchmark says
// nothing about that, and two runs on two machines compare the machines.
type Spread struct {
	rounds   int
	variants string
}

// SpreadFlags adds the flags -rounds and -variants to a program.
func SpreadFlags() *Spread {
	s := new(Spread)
	flag.IntVar(&s.rounds, "rounds", 1, "how often the program runs, each time in a process of its own; a number then has the median and the bounds")
	flag.StringVar(&s.variants, "variants", "", `settings that are measured in turn in every round, as "name:-flag=value+NAME=value;other:"; a blank does what the plus sign does`)
	return s
}

// Wanted reports whether the program has to start itself again.
func (s *Spread) Wanted() bool { return s.rounds > 1 || s.variants != "" }

// variant is one setting of a program: flags behind those of the command line, and words for the environment.
type variant struct {
	name       string
	flags, env []string
}

var variantName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// variantsOf reads the text of -variants. Words are separated by a plus sign or a blank: the workflow bench splits its arguments
// at blanks, so there only the plus sign can stand between them.
func variantsOf(text string) ([]variant, error) {
	if text == "" {
		return []variant{{name: "all"}}, nil
	}
	var out []variant
	for part := range strings.SplitSeq(text, ";") {
		name, words, ok := strings.Cut(part, ":")
		v := variant{name: strings.TrimSpace(name)}
		if !ok || !variantName.MatchString(v.name) || slices.ContainsFunc(out, func(o variant) bool { return o.name == v.name }) {
			return nil, fmt.Errorf("%q does not begin with a name of its own and a colon", part)
		}
		for _, word := range strings.FieldsFunc(words, func(r rune) bool { return r == '+' || r == ' ' }) {
			switch {
			case strings.HasPrefix(word, "-"):
				v.flags = append(v.flags, word)
			case strings.Contains(word, "="):
				v.env = append(v.env, word)
			default:
				return nil, fmt.Errorf("%q is neither a flag nor NAME=value", word)
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// Run runs every variant once in each round, one after the other, so that a machine that gets slower meets all of them alike.
// It writes one report: params and metrics have a member for each variant.
func (s *Spread) Run(bench, out string) error {
	variants, err := variantsOf(s.variants)
	if err != nil {
		return err
	}
	if s.rounds < 1 {
		return errors.New("a program runs at least once")
	}
	own, err := os.Executable()
	if err != nil {
		return err
	}
	var common []string
	flag.Visit(func(f *flag.Flag) {
		if f.Name != "rounds" && f.Name != "variants" && f.Name != "out" {
			common = append(common, "-"+f.Name+"="+f.Value.String())
		}
	})
	params, found := map[string]any{"rounds": s.rounds}, map[string][]any{}
	for round := range s.rounds {
		for _, v := range variants {
			var text bytes.Buffer
			child := exec.Command(own, slices.Concat(common, v.flags)...)
			child.Env, child.Stdout, child.Stderr = append(os.Environ(), v.env...), &text, os.Stderr
			if err := child.Run(); err != nil {
				return fmt.Errorf("round %d of %s: %w", round+1, v.name, err)
			}
			var r Report
			if err := json.Unmarshal(text.Bytes(), &r); err != nil {
				return err
			}
			found[v.name] = append(found[v.name], r.Metrics)
			params[v.name] = map[string]any{"settings": r.Params, "environment": v.env}
			Logf("round %d of %s: done", round+1, v.name)
		}
	}
	report := NewReport(bench, params)
	for name, rounds := range found {
		report.Metrics[name] = merge(rounds)
	}
	return report.Write(out)
}

// merge makes one value of those that the rounds gave at one place, as JSON was read. Numbers become their median (the
// nearest rank) with the least and the most of them, unless all are equal. Maps and lists are merged member by member; a
// member that some rounds do not have is merged from the others. What cannot be merged is kept as a list.
func merge(values []any) any {
	switch first := values[0].(type) {
	case float64:
		numbers := make([]float64, 0, len(values))
		for _, v := range values {
			n, ok := v.(float64)
			if !ok {
				return values
			}
			numbers = append(numbers, n)
		}
		slices.Sort(numbers)
		if numbers[0] == numbers[len(numbers)-1] {
			return first
		}
		return map[string]any{"median": Quantile(numbers, 0.5), "least": numbers[0], "most": numbers[len(numbers)-1]}
	case map[string]any:
		members := map[string][]any{}
		for _, v := range values {
			m, ok := v.(map[string]any)
			if !ok {
				return values
			}
			for name, member := range m {
				members[name] = append(members[name], member)
			}
		}
		out := map[string]any{}
		for name, list := range members {
			out[name] = merge(list)
		}
		return out
	case []any:
		out := make([]any, len(first))
		for i := range out {
			var list []any
			for _, v := range values {
				other, ok := v.([]any)
				if !ok || len(other) != len(first) {
					return values
				}
				list = append(list, other[i])
			}
			out[i] = merge(list)
		}
		return out
	}
	for _, v := range values {
		if !reflect.DeepEqual(v, values[0]) {
			return values
		}
	}
	return values[0]
}
