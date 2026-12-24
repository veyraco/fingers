package journal_test

import (
	"context"
	"errors"
	"maps"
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

// TestSweepAsksWhetherAJournalIsReady: a journal that somebody still needs stays, also when nobody can say whether it is
// needed, and the next pass asks again.
func TestSweepAsksWhetherAJournalIsReady(t *testing.T) {
	st := mem.New(core.NewRuntime())
	run := func(n byte) journal.Ref { return journal.Ref{Org: core.OrgID{1}, Run: core.RunID{n}} }
	now := day.Add(24 * time.Hour)
	for n := range byte(3) {
		entry := journal.Entry{Pos: journal.Pos{Epoch: 1, Number: 1}, Kind: journal.KindClose}
		if err := st.Append(t.Context(), run(n+1), entry); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(t.Context(), run(n+1), now.Add(-3*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	asked, packed := map[journal.Ref]int{}, map[journal.Ref]bool{run(1): true}
	sweeper := journal.Sweeper{Store: st, Clock: wallClock{now: now}, Ready: func(_ context.Context, ref journal.Ref) (bool, error) {
		asked[ref]++
		if ref == run(3) && asked[ref] == 1 {
			return true, errStuck // what an error comes with does not count
		}
		return packed[ref], nil
	}}
	if n, err := sweeper.Sweep(t.Context()); n != 1 || !errors.Is(err, errStuck) {
		t.Errorf("the first pass dropped %d journals and gave %v, want 1 and the error of the third", n, err)
	}
	packed[run(2)], packed[run(3)] = true, true
	if n, err := sweeper.Sweep(t.Context()); n != 2 || err != nil {
		t.Errorf("the next pass dropped %d journals and gave %v, want 2", n, err)
	}
	if want := (map[journal.Ref]int{run(1): 1, run(2): 2, run(3): 2}); !maps.Equal(asked, want) {
		t.Errorf("asked %v, want %v", asked, want)
	}
}

// TestSweepListsWhatWasNotListedFirst: a pass begins with the journals that no list names, so it already sees them. When that
// fails, the pass goes on, and its error says so.
func TestSweepListsWhatWasNotListedFirst(t *testing.T) {
	st := mem.New(core.NewRuntime())
	run := func(n byte) journal.Ref { return journal.Ref{Org: core.OrgID{1}, Run: core.RunID{n}} }
	now := day.Add(24 * time.Hour)
	for n := range byte(2) {
		entry := journal.Entry{Pos: journal.Pos{Epoch: 1, Number: 1}, Kind: journal.KindClose}
		if err := st.Append(t.Context(), run(n+1), entry); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(t.Context(), run(1), now.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	fault := errStuck
	sweeper := journal.Sweeper{Store: st, Clock: wallClock{now: now}, Relist: func(ctx context.Context) error {
		if err := st.Close(ctx, run(2), now.Add(-3*time.Hour)); err != nil {
			t.Fatal(err)
		}
		return fault
	}}
	if n, err := sweeper.Sweep(t.Context()); n != 2 || !errors.Is(err, errStuck) {
		t.Errorf("the first pass dropped %d journals and gave %v, want 2 and the error of the listing", n, err)
	}
	fault = nil
	if _, err := sweeper.Sweep(t.Context()); err != nil {
		t.Errorf("the next pass gave %v", err)
	}
}
