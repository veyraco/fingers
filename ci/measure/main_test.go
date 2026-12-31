package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// helperEnv turns this test binary into the test binary that measure runs: its value is the status to
// end with, or "kill" to end by a signal.
const helperEnv = "MEASURE_TEST_HELPER"

func TestMain(m *testing.M) {
	switch how := os.Getenv(helperEnv); how {
	case "":
		os.Exit(m.Run())
	case "kill":
		if self, err := os.FindProcess(os.Getpid()); err == nil && self.Kill() == nil {
			time.Sleep(time.Minute) // the signal ends the process before this does
		}
		os.Exit(0)
	default:
		status, err := strconv.Atoi(how)
		if err != nil {
			status = 2
		}
		os.Exit(status)
	}
}

// A test failure and a data race reach CI only through the status that measure ends with.
func TestRunEndsWithTheStatusOfTheTestBinaryAndAddsOneLine(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		how  string
		want func(status int) bool
	}{
		{"0", func(status int) bool { return status == 0 }},
		{"66", func(status int) bool { return status == 66 }}, // the race detector ends with 66
		{"kill", func(status int) bool { return status != 0 }},
	}
	for _, c := range cases {
		t.Run(c.how, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "measured")
			if err := os.WriteFile(file, []byte("earlier\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv(helperEnv, c.how)
			if status := run([]string{file, root, os.Args[0]}); !c.want(status) {
				t.Errorf("run of a binary that ends by %q = %d", c.how, status)
			}
			got, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.SplitAfter(string(got), "\n")
			if len(lines) != 3 || lines[0] != "earlier\n" || !strings.HasSuffix(lines[1], " ci/measure\n") || lines[2] != "" {
				t.Errorf("the file holds %q, want the earlier line and one line for ci/measure", got)
			}
		})
	}
}
