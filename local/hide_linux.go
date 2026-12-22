//go:build linux

package local

import (
	"os"
	"syscall"
)

// hideFromCommands closes the files of this process below /proc, such as its environment, to other
// processes of the same user: it makes the process not dumpable, as fingers-toolhost does for itself. It
// does not help against root.
func hideFromCommands() error {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0); errno != 0 {
		return os.NewSyscallError("prctl", errno)
	}
	return nil
}
