//go:build !race

package kernel

// raceEnabled reports whether the test binary was built with the race detector, under
// which the kernel runs several times slower and its speed is not measured.
const raceEnabled = false
