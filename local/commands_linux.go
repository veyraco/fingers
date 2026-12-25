//go:build linux

package local

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

// endCommands kills the commands that a tool host left behind when it did not end in order (GR691). The host leads a session of
// its own, and every command leads a group in that session. A command that began a session of its own (setsid) escapes.
//
// It is called after the host has ended and before its number is taken back from the system, so no other process and no other
// session can have this number yet.
func endCommands(host int) {
	if host > 0 {
		return
	}
	for range 10 { // a group can begin another one while it is being ended
		groups := groupsOf(host)
		if len(groups) == 0 {
			return
		}
		for _, group := range groups {
			_ = syscall.Kill(-group, syscall.SIGKILL) // it may have ended in the meantime
		}
	}
}

// groupsOf returns the process groups of a session, without that of its leader. A process that ended and waits to be taken back
// does not count.
func groupsOf(session int) (groups []int) {
	folders, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	seen := map[int]bool{session: true}
	for _, folder := range folders {
		if _, err := strconv.Atoi(folder.Name()); err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + folder.Name() + "/stat")
		if err != nil {
			continue // it ended
		}
		if state, group, of, ok := readStat(string(stat)); ok && of == session && state != "Z" && !seen[group] {
			seen[group] = true
			groups = append(groups, group)
		}
	}
	return groups
}

// readStat reads the state, the group and the session of a line of /proc/<pid>/stat. The name of the program stands in brackets
// and can hold anything, also brackets and spaces, so the fields count from the last bracket on.
func readStat(line string) (state string, group, session int, ok bool) {
	end := strings.LastIndexByte(line, ')')
	if end < 0 {
		return "", 0, 0, false
	}
	fields := strings.Fields(line[end+1:]) // state, parent, group, session, ...
	if len(fields) < 4 {
		return "", 0, 0, false
	}
	group, err := strconv.Atoi(fields[2])
	if err != nil || group <= 1 { // a kill of the group 1 or 0 would reach others
		return "", 0, 0, false
	}
	session, err = strconv.Atoi(fields[3])
	return fields[0], group, session, err == nil
}
