// Command tasks measures a harness on a set of jobs: how many it solves, what a solved job costs, how many steps
// and how much time it takes, and how much of its input came from the cache.
//
//	tasks check [-jobs <folder>] [-settings <file>]       read the set and prove every check on both its folders
//	tasks run -prices <file> -out <file> [flags] -- <command> [arguments]
//	tasks compare <base 1> <base 2> <other>               two passes of one harness give the noise floor
//	tasks compare -base <a>,<b>,... -other <c>,<d>,...    several passes of two harnesses, paired job by job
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
	"io/fs"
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
		return proof(ctx, args[1:], out, errs)
	case "run":
		return measure(ctx, args[1:], out, errs)
	case "compare":
		return comparison(args[1:], out, errs)
	}
	return fmt.Errorf("there is no command %q", args[0])
}

// read reads the set of this program, or the job files of folder when one is named, and refuses it as a whole when
// one job is wrong. env is the environment of the checks; nil: that of this process.
func read(ctx context.Context, folder string, env []string) (set, error) {
	files, dir := fs.FS(builtin), "jobs"
	if folder != "" {
		info, err := os.Stat(folder)
		if err != nil {
			return set{}, fmt.Errorf("the folder of jobs: %w", err)
		}
		if !info.IsDir() {
			return set{}, fmt.Errorf("the folder of jobs: %s is no folder", folder)
		}
		files, dir = os.DirFS(folder), "."
	}
	s, err := load(files, dir)
	if err != nil {
		return s, err
	}
	for _, j := range s.jobs {
		j.env = env
	}
	return s, vetAll(ctx, s)
}

// checkEnvironment is the environment of the checks, without the keys that the settings name, and says what was
// taken out.
func checkEnvironment(settings string, argv []string, out io.Writer) ([]string, error) {
	names, err := withheld(settings, argv)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		fmt.Fprintln(out, "no settings name a key: the checks get the whole environment")
		return nil, nil
	}
	fmt.Fprintf(out, "withheld from the checks: %s\n", strings.Join(names, ", "))
	return without(os.Environ(), names), nil
}

func proof(ctx context.Context, args []string, out, errs io.Writer) error {
	f := flag.NewFlagSet("tasks check", flag.ContinueOnError)
	f.SetOutput(errs)
	folder := f.String("jobs", "", "a folder of job files; empty: the set of this program")
	settings := f.String("settings", "", "a settings file whose key_env variables the checks do not get")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() > 0 {
		return errors.New("check takes flags only")
	}
	env, err := checkEnvironment(*settings, nil, out)
	if err != nil {
		return err
	}
	s, err := read(ctx, *folder, env)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%d jobs, every check fails on its start folder and passes on its solution; set %s\n", len(s.jobs), s.hash)
	return nil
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
	folder := f.String("jobs", "", "a folder of job files; empty: the set of this program")
	settings := f.String("settings", "", "a settings file whose key_env variables the checks do not get, beside those of -config")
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
	env, err := checkEnvironment(*settings, argv, out)
	if err != nil {
		return err
	}
	s, err := read(ctx, *folder, env)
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
	h := harness{argv: append([]string{program}, argv[1:]...), usage: *usage, table: p, log: errs,
		shared: temporaryFolders()}
	all := results{Form: resultForm, Set: s.hash, Command: argv}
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

func comparison(args []string, out, errs io.Writer) error {
	f := flag.NewFlagSet("tasks compare", flag.ContinueOnError)
	f.SetOutput(errs)
	base := f.String("base", "", "result files of the base harness, separated by commas")
	other := f.String("other", "", "result files of the other harness, separated by commas")
	if err := f.Parse(args); err != nil {
		return err
	}
	files := f.Args()
	if *base != "" || *other != "" {
		if *base == "" || *other == "" || len(files) > 0 {
			return errors.New("compare takes -base and -other together, and no further file")
		}
		first, err := readPasses(*base)
		if err != nil {
			return err
		}
		second, err := readPasses(*other)
		if err != nil {
			return err
		}
		return comparePasses(first, second, out)
	}
	if len(files) != 3 {
		return errors.New("compare takes three result files, two passes of the base harness and one of the other, or -base and -other")
	}
	var all [3]results
	for i, file := range files {
		r, err := readResults(file)
		if err != nil {
			return err
		}
		all[i] = r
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
