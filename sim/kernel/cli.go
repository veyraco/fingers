package kernel

import (
	"flag"
	"fmt"
	"io"
)

// Exit codes of Main.
const (
	ExitOK      = 0 // every seed kept every invariant
	ExitFailure = 1 // at least one seed failed
	ExitUsage   = 2 // the arguments were wrong
)

// Main is the whole command fingers-sim as a function: it explores one of the given
// scenarios over a range of seeds, or replays one seed, writes the result to out and
// returns the exit code. A main package calls it with os.Args[1:], os.Stdout and the
// scenarios it knows.
//
//	fingers-sim -list
//	fingers-sim -scenario <name> [-seeds 2000] [-first 1] [-workers 0]
//	fingers-sim -scenario <name> -seed <n> [-trace 200]
func Main(args []string, out io.Writer, scenarios ...Scenario) int {
	fs := flag.NewFlagSet("fingers-sim", flag.ContinueOnError)
	fs.SetOutput(out)
	list := fs.Bool("list", false, "print the names of the scenarios")
	name := fs.String("scenario", "", "the scenario to run")
	seed := fs.Uint64("seed", 0, "replay this one seed and print its trace")
	seeds := fs.Int("seeds", 2000, "the number of seeds to explore")
	first := fs.Uint64("first", 1, "the first seed to explore")
	workers := fs.Int("workers", 0, "goroutines to explore on; 0 means one per processor")
	trace := fs.Int("trace", 200, "trace lines to print for a replayed seed; -1 means all")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(out, "fingers-sim: unexpected argument %q\n", fs.Arg(0))
		return ExitUsage
	}
	if *list {
		for _, s := range scenarios {
			fmt.Fprintln(out, s.Name)
		}
		return ExitOK
	}
	var chosen *Scenario
	for i := range scenarios {
		if scenarios[i].Name == *name {
			chosen = &scenarios[i]
		}
	}
	if chosen == nil {
		fmt.Fprintf(out, "fingers-sim: no scenario %q; -list prints the names\n", *name)
		return ExitUsage
	}

	replay := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "seed" {
			replay = true
		}
	})
	if replay {
		steps, f := runSeed(*chosen, *seed, *trace)
		if f != nil {
			fmt.Fprintln(out, f.Error())
			if f.Stack != "" {
				fmt.Fprintln(out, f.Stack)
			}
			return ExitFailure
		}
		fmt.Fprintf(out, "scenario %s seed %d: ok, %d steps\n", chosen.Name, *seed, steps)
		return ExitOK
	}

	if *seeds < 1 {
		fmt.Fprintln(out, "fingers-sim: -seeds must be at least 1")
		return ExitUsage
	}
	r := Explore(*chosen, Seeds(*first, *seeds), *workers)
	fmt.Fprintln(out, r.String())
	for _, f := range r.Failures {
		fmt.Fprintln(out, f.Error())
	}
	if !r.OK() {
		return ExitFailure
	}
	return ExitOK
}
