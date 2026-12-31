// Command measure runs one test binary for "go test -exec" and records the largest memory and the
// time it took, so that the parts of the race pass are cut by numbers and not by guesses (ci/test.sh).
//
//	go test -race -exec "measure <file> <root>" ./...
//
// It appends one line "<peak MiB> <seconds> <package directory>" to the file, prints the same numbers
// to standard error, and ends with the status of the test binary. The memory is the largest resident
// set of the binary or of any one process that it started and waited for, not the sum of them.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: measure <file> <root> <test binary> [arguments]")
		return 2
	}
	file, root, binary := args[0], args[1], args[2]

	cmd := exec.Command(binary, args[3:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	start := time.Now()
	runErr := cmd.Run()
	seconds := time.Since(start).Seconds()

	if cmd.ProcessState == nil {
		fmt.Fprintln(os.Stderr, "measure:", runErr)
		return 2
	}
	peak := int64(0)
	if usage, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok {
		peak = int64(usage.Maxrss) / 1024 // KiB to MiB on Linux
		if runtime.GOOS == "darwin" {
			peak /= 1024 // macOS counts bytes
		}
	}
	record(file, root, peak, seconds)

	var exit *exec.ExitError
	if errors.As(runErr, &exit) && exit.ExitCode() >= 0 {
		return exit.ExitCode()
	}
	if runErr != nil {
		fmt.Fprintln(os.Stderr, "measure:", runErr)
		return 1
	}
	return 0
}

// record writes the numbers of one package. A number that cannot be written never changes the result
// of the test.
func record(file, root string, peak int64, seconds float64) {
	dir, err := os.Getwd() // go test runs a binary in the directory of its package
	if err == nil {
		if rel, err := filepath.Rel(root, dir); err == nil {
			dir = rel
		}
	}
	line := fmt.Sprintf("%d %.1f %s\n", peak, seconds, filepath.ToSlash(dir))
	fmt.Fprint(os.Stderr, "measure: ", line)
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.WriteString(line)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "measure:", err)
	}
}
