package journal_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/journal/mem"
)

// wallClock is a clock whose wall time stands still.
type wallClock struct {
	core.Clock
	now time.Time
}

func (c wallClock) Now() time.Time { return c.now }

// stuckStore cannot drop one run.
type stuckStore struct {
	*mem.Store
	stuck journal.Ref
}

var errStuck = errors.New("stuck")

func (s stuckStore) Drop(ctx context.Context, ref journal.Ref) error {
	if ref == s.stuck {
		return errStuck
	}
	return s.Store.Drop(ctx, ref)
}

func TestSweepDropsClosedJournalsAfterTheirTime(t *testing.T) {
	st := mem.New(core.NewRuntime())
	run := func(n byte) journal.Ref { return journal.Ref{Org: core.OrgID{1}, Run: core.RunID{n}} }
	now := day.Add(24 * time.Hour)
	closed := map[journal.Ref]time.Time{
		run(1): now.Add(-3 * time.Hour), // cannot be dropped, and is the oldest
		run(2): now.Add(-journal.KeepClosed - time.Second),
		run(3): now.Add(-journal.KeepClosed),
		run(4): now,
	}
	for ref, at := range closed {
		entry := journal.Entry{Pos: journal.Pos{Epoch: 1, Number: 1}, Kind: journal.KindClose}
		if err := st.Append(t.Context(), ref, entry); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(t.Context(), ref, at); err != nil {
			t.Fatal(err)
		}
	}
	open := run(5) // never closed
	if err := st.Append(t.Context(), open, journal.Entry{Pos: journal.Pos{Epoch: 1, Number: 1}, Kind: journal.KindOpen}); err != nil {
		t.Fatal(err)
	}
	left := func() (n int) {
		for i := range byte(5) {
			err := st.Read(t.Context(), run(i+1), journal.Pos{}, func(journal.Entry) error { n++; return nil })
			if err != nil {
				t.Fatal(err)
			}
		}
		return n
	}

	sweeper := journal.Sweeper{Store: stuckStore{st, run(1)}, Clock: wallClock{now: now}}
	if n, err := sweeper.Sweep(t.Context()); n != 1 || !errors.Is(err, errStuck) {
		t.Errorf("the first pass dropped %d journals and gave %v", n, err)
	}
	if n := left(); n != 4 {
		t.Errorf("%d journals are left, want 4", n)
	}
	sweeper.Store = st
	if n, err := sweeper.Sweep(t.Context()); n != 1 || err != nil {
		t.Errorf("the next pass dropped %d journals and gave %v", n, err)
	}
	sweeper.Keep = time.Minute
	if n, err := sweeper.Sweep(t.Context()); n != 1 || err != nil {
		t.Errorf("a shorter time dropped %d journals and gave %v", n, err)
	}
	if n := left(); n != 2 {
		t.Errorf("%d journals are left, want 2", n)
	}
}
