//go:build !race

package recovery

// raceEnabled reports whether the test binary was built with the race detector, under
// which the simulator runs several times slower.
const raceEnabled = false
