//go:build !linux

package local

// hideFromCommands does nothing: this system offers no such protection, and a command of a model can read
// the environment of this process. Production is Linux only; elsewhere local is for trials.
func hideFromCommands() error { return nil }
