package mem

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal"
)

var ref = journal.Ref{Org: core.OrgID{1}, Run: core.RunID{1}}

func entry(epoch core.Epoch, number core.Number, body string) journal.Entry {
	return journal.Entry{Pos: journal.Pos{Epoch: epoch, Number: number}, Kind: journal.KindFlags, Body: []byte(body)}
}

func read(t *testing.T, s *Store, ref journal.Ref, from journal.Pos) (out []string) {
	t.Helper()
	err := s.Read(t.Context(), ref, from, func(e journal.Entry) error {
		out = append(out, fmt.Sprintf("%s=%s", e.Pos, e.Body))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAppendAndRead(t *testing.T) {
	s := New(core.NewRuntime())
	// They arrive out of order, and one of them twice.
	for _, e := range []journal.Entry{entry(2, 3, "d"), entry(1, 1, "a"), entry(1, 3, "c"), entry(1, 2, "b"), entry(1, 2, "b")} {
		if err := s.Append(t.Context(), ref, e); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := read(t, s, ref, journal.Pos{}), []string{"1/1=a", "1/2=b", "1/3=c", "2/3=d"}; !slices.Equal(got, want) {
		t.Errorf("read %v, want %v", got, want)
	}
	if got, want := read(t, s, ref, journal.Pos{Epoch: 1, Number: 3}), []string{"1/3=c", "2/3=d"}; !slices.Equal(got, want) {
		t.Errorf("from 1/3: read %v, want %v", got, want)
	}
	if got := read(t, s, ref, journal.Pos{Epoch: 2, Number: 4}); got != nil {
		t.Errorf("from behind the end: read %v", got)
	}
	// The same run id in another organization is another journal.
	if got := read(t, s, journal.Ref{Org: core.OrgID{2}, Run: ref.Run}, journal.Pos{}); got != nil {
		t.Errorf("another organization reads %v", got)
	}

	stop := errors.New("enough")
	seen := 0
	err := s.Read(t.Context(), ref, journal.Pos{}, func(journal.Entry) error { seen++; return stop })
	if !errors.Is(err, stop) || seen != 1 {
		t.Errorf("a reader that stops saw %d entries and got %v", seen, err)
	}
}

func TestAppendRefuses(t *testing.T) {
	s := New(core.NewRuntime())
	if err := s.Append(t.Context(), ref, entry(1, 1, "a")); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(t.Context(), ref, entry(1, 1, "other")); !errors.Is(err, journal.ErrTaken) {
		t.Errorf("another body at the same position gave %v", err)
	}
	if err := s.Append(t.Context(), ref, entry(1, 0, "a")); err == nil {
		t.Error("an entry without a number was stored")
	}
	large := journal.Entry{Pos: journal.Pos{Epoch: 1, Number: 2}, Kind: journal.KindFlags, Body: make([]byte, journal.MaxEntryBytes+1)}
	if err := s.Append(t.Context(), ref, large); !errors.Is(err, journal.ErrTooLarge) {
		t.Errorf("an entry that is too large gave %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Append(ctx, ref, entry(1, 2, "b")); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled append gave %v", err)
	}
	if got := read(t, s, ref, journal.Pos{}); !slices.Equal(got, []string{"1/1=a"}) {
		t.Errorf("after the refused writes: %v", got)
	}
}

// The store and its callers never share a buffer.
func TestBodiesAreCopies(t *testing.T) {
	s := New(core.NewRuntime())
	e := entry(1, 1, "a")
	if err := s.Append(t.Context(), ref, e); err != nil {
		t.Fatal(err)
	}
	e.Body[0] = 'x'
	err := s.Read(t.Context(), ref, journal.Pos{}, func(e journal.Entry) error { e.Body[0] = 'y'; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, s, ref, journal.Pos{}); !slices.Equal(got, []string{"1/1=a"}) {
		t.Errorf("a caller changed the store: %v", got)
	}
}

func TestSignals(t *testing.T) {
	s := New(core.NewRuntime())
	steer := func(id byte, text string) journal.Signal {
		return journal.Signal{ID: [16]byte{id}, Kind: journal.SignalSteer, Body: []byte(text)}
	}
	for _, sig := range []journal.Signal{steer(2, "b"), steer(1, "a"), steer(2, "b")} {
		if err := s.Put(t.Context(), ref, sig); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Put(t.Context(), ref, steer(1, "other")); !errors.Is(err, journal.ErrTaken) {
		t.Errorf("another signal under the same id gave %v", err)
	}
	if err := s.Put(t.Context(), ref, journal.Signal{ID: [16]byte{3}}); err == nil {
		t.Error("a signal without a kind was stored")
	}
	list := func() (text string) {
		signals, err := s.List(t.Context(), ref)
		if err != nil {
			t.Fatal(err)
		}
		for _, sig := range signals {
			text += string(sig.Body)
		}
		return text
	}
	if got := list(); got != "ab" {
		t.Errorf("listed %q, want the two in the order of their ids", got)
	}
	if err := s.Drop(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	if got := list(); got != "" {
		t.Errorf("after the drop: %q", got)
	}
}

func TestClosedListsTheOldestFirstUntilTheDrop(t *testing.T) {
	s := New(core.NewRuntime())
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	run := func(n byte) journal.Ref { return journal.Ref{Org: core.OrgID{1}, Run: core.RunID{n}} }
	for n, after := range map[byte]time.Duration{1: 2, 2: 1, 3: 1, 4: 9} {
		if err := s.Close(t.Context(), run(n), at.Add(after)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(t.Context(), run(1), at); err != nil { // the later time stays
		t.Fatal(err)
	}
	var got []byte
	err := s.Closed(t.Context(), at.Add(9), func(r journal.Ref) error {
		got = append(got, r.Run[0])
		return s.Drop(t.Context(), r)
	})
	if err != nil || !slices.Equal(got, []byte{2, 3, 1}) {
		t.Errorf("listed %v, %v", got, err)
	}
	got = nil
	err = s.Closed(t.Context(), at.Add(time.Hour), func(r journal.Ref) error { got = append(got, r.Run[0]); return nil })
	if err != nil || !slices.Equal(got, []byte{4}) {
		t.Errorf("after the drops: %v, %v", got, err)
	}
}

// points calls at for every point of the store.
type points struct {
	core.Runtime
	at func(name string)
}

func (p points) Point(name string) { p.at(name) }

// A copy that dies before a write has written nothing; one that dies after it has written.
// The names are what the simulator aims at.
func TestFaultsAroundEveryWrite(t *testing.T) {
	type died struct{}
	for name, write := range map[string]struct {
		before, after string
		run           func(*Store) error
		stored        func(*Store) bool
	}{
		"append": {
			PointAppendBefore, PointAppendAfter,
			func(s *Store) error { return s.Append(context.Background(), ref, entry(1, 2, "b")) },
			func(s *Store) bool { return len(s.entries[ref]) == 2 },
		},
		"close": {
			PointCloseBefore, PointCloseAfter,
			func(s *Store) error { return s.Close(context.Background(), ref, time.Time{}) },
			func(s *Store) bool { _, ok := s.closed[ref]; return ok },
		},
		"signal": {
			PointSignalBefore, PointSignalAfter,
			func(s *Store) error {
				return s.Put(context.Background(), ref, journal.Signal{Kind: journal.SignalStop})
			},
			func(s *Store) bool { return len(s.signals[ref]) == 1 },
		},
		"drop": {
			PointDropBefore, PointDropAfter,
			func(s *Store) error { return s.Drop(context.Background(), ref) },
			func(s *Store) bool { return len(s.entries[ref]) == 0 },
		},
	} {
		for _, point := range []string{write.before, write.after} {
			s := New(core.NewRuntime())
			if err := s.Append(t.Context(), ref, entry(1, 1, "a")); err != nil {
				t.Fatal(err)
			}
			s.rt = points{core.NewRuntime(), func(at string) {
				if at == point {
					panic(died{})
				}
			}}
			func() {
				defer func() {
					if _, ok := recover().(died); !ok {
						t.Errorf("%s never came to %s", name, point)
					}
				}()
				_ = write.run(s)
			}()
			if got := write.stored(s); got != (point == write.after) {
				t.Errorf("%s, stopped at %s: stored is %t", name, point, got)
			}
			// The lock is free again, so the other copies go on.
			if _, err := s.List(t.Context(), ref); err != nil {
				t.Error(err)
			}
		}
	}
}
