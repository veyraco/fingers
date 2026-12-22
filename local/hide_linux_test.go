//go:build linux

package local

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestStartHidesThisProgram: StartToolHost closes the environment of this program, which holds the key of the
// provider, to other processes of the same user. The program of the host does not exist here, so none runs.
func TestStartHidesThisProgram(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("StartToolHost refuses root")
	}
	prctl := func(option, value uintptr) uintptr {
		got, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, option, value, 0)
		if errno != 0 {
			t.Fatalf("prctl: %v", errno)
		}
		return got
	}
	before := prctl(syscall.PR_GET_DUMPABLE, 0)
	t.Cleanup(func() { prctl(syscall.PR_SET_DUMPABLE, before) })
	prctl(syscall.PR_SET_DUMPABLE, 1)

	dir := t.TempDir()
	if _, err := StartToolHost(t.Context(), filepath.Join(dir, "no-such-host"), dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("got %v, want an error for the missing program", err)
	}
	if prctl(syscall.PR_GET_DUMPABLE, 0) != 0 {
		t.Error("other processes of this user can still read the environment of this program")
	}
}
