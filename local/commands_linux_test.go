//go:build linux

package local

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// TestCommandsEndWithTheirHost: a tool host that was killed leaves no command running (GR691). A shell stands for the host; with
// set -m its command gets a group of its own, as those of the host do.
func TestCommandsEndWithTheirHost(t *testing.T) {
	host := exec.Command("bash", "-c", "set -m; sleep 300 & echo; wait")
	host.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := host.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Start(); err != nil {
		t.Skipf("no bash here: %v", err)
	}
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	groups := groupsOf(host.Process.Pid)
	if len(groups) != 1 {
		t.Fatalf("the session has the groups %v, want one command", groups)
	}
	t.Cleanup(func() { _ = syscall.Kill(-groups[0], syscall.SIGKILL) })

	_ = host.Process.Kill()
	endCommands(host.Process.Pid)
	_ = host.Wait()
	for deadline := time.Now().Add(5 * time.Second); len(groupsOf(host.Process.Pid)) > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the command of a host that was killed goes on")
		}
	}
}

func TestReadStat(t *testing.T) {
	state, group, session, ok := readStat("71 (a ) S 1 (b) R 7 70 69 0 -1")
	if !ok || state != "R" || group != 70 || session != 69 {
		t.Errorf("got %q, group %d, session %d, %v", state, group, session, ok)
	}
	for _, bad := range []string{"", "71 (sh", "71 (sh) S 1", "71 (sh) S 1 0 69", "71 (sh) S 1 x 69"} {
		if _, _, _, ok := readStat(bad); ok {
			t.Errorf("%q was read", bad)
		}
	}
}
