package main

import (
	"os/exec"
	"syscall"
	"time"
)

// group puts a command into a process group of its own, so that the end of its time ends all that it started:
// first with a request to stop, so that a harness can end its own commands and write what it used, and ten seconds
// later by force.
func group(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
}

// endGroup ends what a command left behind in its own group. An error means that nothing is left.
func endGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
