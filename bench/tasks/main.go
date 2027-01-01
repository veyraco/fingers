// Command tasks measures a harness on a set of jobs: how many it solves, what a solved job costs, how many steps
// and how much time it takes, and how much of its input came from the cache.
//
//	tasks check                                           read the set and prove every check on both its folders
//	tasks run -prices <file> -out <file> [flags] -- <command> [arguments]
//	tasks compare <base 1> <base 2> <other>               two passes of one harness give the noise floor
//
// It runs nothing by itself and knows no harness: the command is given to it. docs/built/FX-146.md explains the
// jobs, the command and the limits of what the program can see. The commands of a job run on this machine, and so
// does the code that a harness writes: use a machine that can be thrown away.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tasks:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, errs io.Writer) error {
	if len(args) == 0 {
		return errors.New("name a command: check, run or compare")
	}
	switch args[0] {
	case "check":
		s, err := read(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%d jobs, every check fails on its start folder and passes on its solution; set %s\n", len(s.jobs), s.hash)
		return nil
	case "run":
		return measure(ctx, args[1:], out, errs)
	case "compare":
		return comparison(args[1:], out)
	}
	return fmt.Errorf("there is no command %q", args[0])
}

// read reads the set of this program and refuses it as a whole when one job is wrong.
func read(ctx context.Context) (set, error) {
	s, err := load(builtin, "jobs")
	if err != nil {
		return s, err
	}
	return s, vetAll(ctx, s)
}

func vetAll(ctx context.Context, s set) error {
	var errs []error
	for _, j := range s.jobs {
		errs = append(errs, j.vet(ctx))
	}
	return errors.Join(errs...)
}

func measure(ctx context.Context, args []string, out, errs io.Writer) error {
	f := flag.NewFlagSet("tasks run", flag.ContinueOnError)
	f.SetOutput(errs)
	table := f.String("prices", "", "the price table")
	file := f.String("out", "", "the file for the results")
	usage := f.String("usage", fromReport, `where the command tells steps and tokens: "report" or "session"`)
	only := f.String("only", "", "ids of jobs, separated by commas; empty: all")
	if err := f.Parse(args); err != nil {
		return err
	}
	argv := f.Args()
	switch {
	case *table == "" || *file == "":
		return errors.New("run needs -prices and -out")
	case *usage != fromReport && *usage != fromSession:
		return fmt.Errorf("there is no -usage %q", *usage)
	case len(argv) == 0:
		return errors.New("run needs the command after --")
	}
	p, err := readPrices(*table)
	if err != nil {
		return err
	}
	program, err := exec.LookPath(argv[0])
	if err == nil {
		program, err = filepath.Abs(program) // the command runs in the folder of a job
	}
	if err != nil {
		return err
	}
	s, err := read(ctx)
	if err != nil {
		return err
	}
	jobs := s.jobs
	if *only != "" {
		ids := strings.Split(*only, ",")
		jobs = slices.DeleteFunc(slices.Clone(jobs), func(j *job) bool { return !slices.Contains(ids, j.ID) })
		if len(jobs) != len(ids) {
			return errors.New("-only names a job that the set does not have, or one twice")
		}
	}
	h := harness{argv: append([]string{program}, argv[1:]...), usage: *usage, table: p, log: errs}
	all := results{Set: s.hash, Command: argv}
	for _, j := range jobs {
		res, err := h.inNewFolder(ctx, j)
		if err != nil {
			return fmt.Errorf("%s: %w", j.ID, err)
		}
		printResult(out, res)
		all.Jobs = append(all.Jobs, res)
		all.Total = sum(all.Jobs)
		// Written after every job, so that a pass that is stopped loses nothing that was paid for.
		data, err := json.MarshalIndent(all, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(*file, append(data, '\n'), 0o600); err != nil {
			return err
		}
	}
	printTotal(out, all.Total)
	return nil
}

func (h harness) inNewFolder(ctx context.Context, j *job) (res result, err error) {
	base, err := os.MkdirTemp("", "task-")
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, removeAll(base)) }()
	return h.one(ctx, j, base)
}

func comparison(files []string, out io.Writer) error {
	if len(files) != 3 {
		return errors.New("compare takes three result files: two passes of the base harness and one of the other")
	}
	var all [3]results
	for i, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &all[i]); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
	}
	lines, err := compare(all[0], all[1], all[2])
	if err != nil {
		return err
	}
	for _, l := range lines {
		floor := l.Floor
		fmt.Fprintf(out, "%-28s base %s, other %s, noise floor %s: %s\n", l.Name, show(l.Base), show(l.Other), show(&floor), l.Verdict)
	}
	return nil
}
