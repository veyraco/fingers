package core

import (
	"hash/fnv"
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// stepClock is a clock the test moves by hand.
type stepClock struct {
	at     time.Time
	steady time.Duration
}

func (c *stepClock) Now() time.Time        { return c.at }
func (c *stepClock) Steady() time.Duration { return c.steady }

func TestShardOfIsFNV1a(t *testing.T) {
	rng := rand.New(rand.NewPCG(29, 1024))
	for i := 0; i < 20000; i++ {
		var run RunID
		for j := range run {
			run[j] = byte(rng.Uint32())
		}
		count := uint16(1 + rng.UintN(math.MaxUint16))
		h := fnv.New64a()
		h.Write(run[:])
		want := RunShard(h.Sum64() % uint64(count))
		if got := ShardOf(run, count); got != want {
			t.Fatalf("ShardOf(%s, %d) = %d, want %d", run, count, got, want)
		}
	}
	if got := ShardOf(RunID{}, 1); got != 0 {
		t.Fatalf("with one shard every run is in shard 0, got %d", got)
	}
}

// One million run ids spread evenly over the 1,024 run shards of a cell (FG29).
//
// The contract asks for "within 10%" per shard. With 1,000,000 ids a shard gets 977
// on average, with a standard deviation of 31 even for a perfect hash, so the fullest
// of 1,024 shards is normally 10% to 15% off the mean and a 10% line would fail on
// chance alone. The test therefore checks what the sentence means, for two ways ids
// arrive (docs/notes/f-01-review.md):
//
//   - one id in a millisecond: the ids are independent draws, so the chi-square
//     statistic of the spread must stay within five standard deviations of a
//     uniform one, and no shard may be more than 20% off;
//   - a hundred ids in a millisecond: such ids count upward from one random start
//     (IDSource), so they are not independent draws and the chi-square statistic has
//     no fixed distribution. No shard may be more than 20% off.
func TestShardOfSpread(t *testing.T) {
	const (
		ids    = 1_000_000
		shards = 1024
	)
	cases := []struct {
		name        string
		perMilli    int
		independent bool
	}{
		{"one id in a millisecond", 1, true},
		{"a hundred ids in a millisecond", 100, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clock := &stepClock{at: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
			source := NewIDSource(clock, rand.NewChaCha8([32]byte{29}))
			var count [shards]int
			for i := 0; i < ids; i++ {
				if i%c.perMilli == 0 {
					clock.at = clock.at.Add(time.Millisecond)
				}
				id, err := source.New()
				if err != nil {
					t.Fatalf("id %d: %v", i, err)
				}
				count[ShardOf(RunID(id), shards)]++
			}

			mean := float64(ids) / shards
			var chiSquare, worst float64
			for _, n := range count {
				d := float64(n) - mean
				chiSquare += d * d / mean
				worst = max(worst, math.Abs(d)/mean)
			}
			// A uniform spread of independent ids has a chi-square of shards-1 on
			// average, with a standard deviation of sqrt(2*(shards-1)).
			limit := float64(shards-1) + 5*math.Sqrt(2*float64(shards-1))
			t.Logf("chi-square %.1f (limit %.1f for independent ids), fullest or emptiest shard %.1f%% off the mean",
				chiSquare, limit, 100*worst)
			if c.independent && chiSquare > limit {
				t.Errorf("chi-square %.1f is above %.1f: the spread is not uniform", chiSquare, limit)
			}
			if worst > 0.20 {
				t.Errorf("a shard is %.1f%% off the mean, more than 20%%", 100*worst)
			}
		})
	}
}

func TestShardOfNeedsAShard(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("ShardOf with zero shards did not panic")
		}
	}()
	_ = ShardOf(RunID{1}, 0)
}
