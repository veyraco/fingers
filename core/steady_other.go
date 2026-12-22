//go:build !linux

package core

import "time"

// kernelSteady reports that the engine reads no sleep-counting kernel clock on this
// system. Production is Linux only; elsewhere the fallback clock is used for local
// trials (OP4).
func kernelSteady() (time.Duration, bool) { return 0, false }
