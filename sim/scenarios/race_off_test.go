//go:build !race

package scenarios

// raceEnabled reports whether the test binary was built with the race detector, under
// which a part of the seeds is enough.
const raceEnabled = false
