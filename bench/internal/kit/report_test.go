package kit

import (
	"testing"
	"time"
)

// A gate names a percentile, so the one that is reported must be a measured value that enough others do not pass.
func TestQuantileIsTheNearestRank(t *testing.T) {
	hundred := make([]time.Duration, 100)
	for i := range hundred {
		hundred[i] = time.Duration(i + 1)
	}
	for _, c := range []struct {
		list []time.Duration
		q    float64
		want time.Duration
	}{
		{hundred, 0.50, 50}, {hundred, 0.95, 95}, {hundred, 0.99, 99}, {hundred, 0.999, 100}, {hundred, 1, 100}, {hundred, 0, 1},
		{[]time.Duration{10, 20, 30}, 0.5, 20}, {[]time.Duration{10, 20, 30}, 0.99, 30}, {[]time.Duration{7}, 0.5, 7}, {nil, 0.99, 0},
	} {
		if got := Quantile(c.list, c.q); got != c.want {
			t.Errorf("the quantile %v of %d values is %d, want %d", c.q, len(c.list), got, c.want)
		}
	}
}
