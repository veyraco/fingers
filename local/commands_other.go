//go:build !linux

package local

// endCommands does nothing: this system does not tell the sessions of its processes in a way that this program can read. A
// command of a tool host that was killed goes on here. Production is Linux only; elsewhere local is for trials.
func endCommands(int) {}
