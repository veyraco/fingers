//go:build race

package journal

// raceEnabled reports whether the test binary was built with the race detector, under which
// a pool drops values at random and allocation counts mean nothing.
const raceEnabled = true
