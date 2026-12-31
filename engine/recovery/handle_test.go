package recovery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
)

// given is what recovery gave the life cycle: how the run ends here, and the job handle of its context.
type given struct {
	parks  bool
	handle []byte
}

type handles struct {
	engine.Lifecycle
	seen *[]given
}

func (h handles) Park(ctx context.Context, r engine.Run, why core.ParkReason, due time.Time, note string) error {
	*h.seen = append(*h.seen, given{true, bytes.Clone(r.Context().Handle)})
	return h.Lifecycle.Park(ctx, r, why, due, note)
}

func (h handles) Fail(ctx context.Context, r engine.Run, c engine.Cause) (engine.Verdict, error) {
	*h.seen = append(*h.seen, given{false, bytes.Clone(r.Context().Handle)})
	return h.Lifecycle.Fail(ctx, r, c)
}

// carried reports whether every run that recovery gave the life cycle had the job handle, and whether it parked or failed one.
func carried(seen []given, parks bool, handle []byte) error {
	found := false
	for _, g := range seen {
		if !bytes.Equal(g.handle, handle) {
			return fmt.Errorf("the life cycle got the job handle %q, want %q", g.handle, handle)
		}
		found = found || g.parks == parks
	}
	if !found {
		return errors.New("recovery did not give the life cycle the run")
	}
	return nil
}

// Recovery finds the runs of a shard in a list, and a list carries no job handle. Whatever it gives the life cycle has the
// handle all the same, because it reads the one run.
func TestRecoveryReadsTheJobHandle(t *testing.T) {
	t.Run("a run that is parked without its journal being read", func(t *testing.T) {
		play(t, 1, 20*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
			var seen []given
			r.life = func(m *member) engine.Lifecycle { return handles{m.life, &seen} }
			var guilty *job
			r.kills(&guilty, "read")
			r.add("a", 1)
			guilty = r.place(core.PriorityBackground, slow(r.answer("look>1"), time.Hour))
			r.at(3*time.Second, func() {
				r.w.Kill("a")
				r.relieves()
			})
			return func() error { return errors.Join(carried(seen, true, guilty.rc.Handle), r.sound()) }
		})
	})
	t.Run("a run whose journal is lost", func(t *testing.T) {
		play(t, 1, 8*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() error {
			var seen []given
			r.life = func(m *member) engine.Lifecycle { return handles{m.life, &seen} }
			r.add("a", 1)
			j := r.place(core.PriorityOrdered, r.answer("set>item:blue"), slow(r.answer(allDone), 10*time.Second))
			j.again = []fake.Answer{r.answer(allDone)}
			j.repeats()
			r.when(func() bool { return len(r.asked) == 2 }, 2*time.Second, func() {
				r.w.Kill("a")
				j.lose(func(int) bool { return true })
				r.add("b", 2)
			})
			return func() error { return errors.Join(carried(seen, false, j.rc.Handle), r.sound()) }
		})
	})
}
