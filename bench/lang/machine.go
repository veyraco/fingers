package main

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// machine describes this machine in printable ASCII without quotes, so that the twin can
// print it as it gets it.
func machine() string {
	name := "unknown processor"
	if text, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for line := range strings.Lines(string(text)) {
			if key, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(key) == "model name" {
				name = strings.TrimSpace(value)
				break
			}
		}
	}
	text := fmt.Sprintf("%s/%s, %d threads, %s", runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), name)
	return strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' || r == '"' || r == '\\' {
			return -1
		}
		return r
	}, text)
}

// processorTime returns the processor time this process has used, in all threads: the
// garbage collector and the kernel are in it.
func processorTime() (time.Duration, error) {
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		return 0, fmt.Errorf("read the processor time: %w", err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano()), nil
}

// memory is the resident memory of this process in KiB: now, and at its highest.
type memory struct{ now, highest int }

// readMemory works on Linux only, where the measurements count.
func readMemory() (memory, error) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return memory{}, fmt.Errorf("read the resident memory: %w", err)
	}
	var m memory
	for name, into := range map[string]*int{"VmRSS:": &m.now, "VmHWM:": &m.highest} {
		_, rest, _ := bytes.Cut(status, []byte("\n"+name))
		fields := bytes.Fields(rest)
		if len(fields) == 0 {
			return memory{}, fmt.Errorf("read the resident memory: there is no %s", name)
		}
		if *into, err = strconv.Atoi(string(fields[0])); err != nil {
			return memory{}, fmt.Errorf("read the resident memory: %w", err)
		}
	}
	return m, nil
}
