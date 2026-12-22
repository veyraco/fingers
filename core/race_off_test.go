//go:build !race

package core

// raceEnabled reports whether the test binary was built with the race detector,
// under which allocation counts mean nothing.
const raceEnabled = false
