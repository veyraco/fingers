package engine

import (
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

func TestMaxCallTime(t *testing.T) {
	for name, c := range map[string]struct {
		limit, longest int32
		spent, want    time.Duration
	}{
		"100 s are left of a large limit": {limit: 7200, spent: 7100 * time.Second, want: 40 * time.Second},
		"a small limit keeps a tenth":     {limit: 100, want: 90 * time.Second},
		"never less than 10 s":            {limit: 7200, spent: 7195 * time.Second, want: 10 * time.Second},
		"nothing is left":                 {limit: 100, spent: 200 * time.Second, want: 10 * time.Second},
		"the limit that ends first":       {limit: 7200, longest: 300, want: 270 * time.Second},
		"no limit":                        {spent: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			rt := core.NewRuntime()
			a := &actor{
				e: &Engine{d: Deps{RT: rt}}, spent: c.spent, began: rt.Steady(),
				order: runstate.OrderRow{CapActiveSeconds: c.limit, LongestRunSeconds: c.longest},
			}
			if got := a.MaxCallTime().Round(time.Second); got != c.want {
				t.Errorf("a command may take %v, want %v", got, c.want)
			}
		})
	}
}
