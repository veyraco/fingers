//go:build linux

package core

import (
	"syscall"
	"time"
	"unsafe"
)

// clockBoottime is CLOCK_BOOTTIME of <linux/time.h>: a monotonic clock that also
// counts the time the machine is suspended. CLOCK_MONOTONIC, which the Go runtime
// uses for its own timers, stops during a suspend and would let a copy that slept
// believe its lease is still young (FG29).
const clockBoottime = 7

// kernelSteady reads CLOCK_BOOTTIME. The standard library offers no call for it, so
// this is the raw system call; it takes no lock and allocates nothing.
func kernelSteady() (time.Duration, bool) {
	var ts syscall.Timespec
	_, _, errno := syscall.RawSyscall(syscall.SYS_CLOCK_GETTIME, clockBoottime, uintptr(unsafe.Pointer(&ts)), 0)
	if errno != 0 {
		return 0, false
	}
	return time.Duration(ts.Sec)*time.Second + time.Duration(ts.Nsec), true
}
