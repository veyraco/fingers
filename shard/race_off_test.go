//go:build !race

package shard

// raceEnabled reports whether the test binary was built with the race detector, under
// which the simulator runs several times slower.
const raceEnabled = false
