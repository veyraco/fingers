package dialect

import (
	"math"
	"testing"
)

func TestLimitOutput(t *testing.T) {
	record := func(window, largest uint32) ModelRecord { return ModelRecord{Window: window, MaxOutput: largest} }
	for _, c := range []struct {
		name   string
		m      ModelRecord
		input  uint64
		want   uint32
		result uint32
	}{
		{"much room", record(200_000, 64_000), 1000, 32_000, 32_000},
		{"nothing asked", record(200_000, 64_000), 1000, 0, 64_000},
		{"more than the model has", record(200_000, 64_000), 1000, 100_000, 64_000},
		{"the fixed margin", record(100_000, 100_000), 10_000, 0, 85_904},
		{"the share of the input", record(200_000, 200_000), 100_000, 0, 85_000},
		{"the share is rounded up", record(200_000, 200_000), 100_001, 0, 84_998},
		{"the share gives way to this much output", record(200_000, 64_000), 150_000, 0, 32_768},
		{"the fixed margin stays", record(200_000, 64_000), 180_000, 0, 15_904},
		{"no room", record(200_000, 64_000), 197_000, 0, 1},
		{"one token of room", record(200_000, 64_000), 199_999, 0, 1},
		{"more input than window", record(200_000, 64_000), math.MaxUint64, 0, 1},
		{"no window known", record(0, 64_000), 1_000_000, 0, 64_000},
		{"no window known and too much asked", record(0, 64_000), 150_000, 70_000, 64_000},
		{"nothing known", record(0, 0), 5, 0, 0},
		{"no largest output known", record(200_000, 0), 1000, 0, 0},
		{"no largest output known, but a wish", record(200_000, 0), 180_000, 30_000, 15_904},
		{"nothing known but the wish", record(0, 0), 5, 7, 7},
	} {
		if got := LimitOutput(c.m, c.input, c.want); got != c.result {
			t.Errorf("%s: the limit is %d, want %d", c.name, got, c.result)
		}
	}
}
