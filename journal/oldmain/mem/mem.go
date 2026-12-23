// Package mem keeps journals and signals in memory. Tests, the simulator, benchmarks and
// trials use it in place of a durable store.
//
// It behaves like a store with copies that answers only after a majority has written: what
// Append confirmed is what every later Read yields. In one thing it is stricter. A durable
// store may overwrite a position without noticing; this one refuses, because no correct
// writer ever does it.
package mem

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal/oldmain"
)

// The places where the simulator can stop, freeze or delay a task (core.Runtime.Point). A
// task that ends at a Before point has written nothing; one that ends at an After point has
// written, and does not know it.
const (
	PointAppendBefore = "journal.append.before"
	PointAppendAfter  = "journal.append.after"
	PointCloseBefore  = "journal.close.before"
	PointCloseAfter   = "journal.close.after"
	PointDropBefore   = "journal.drop.before"
	PointDropAfter    = "journal.drop.after"
	PointSignalBefore = "journal.signal.before"
	PointSignalAfter  = "journal.signal.after"
)

// Store is a journal.Store, a journal.Signals and the work list of the sweeper. It is safe
// for any number of tasks. Every key holds the organization.
type Store struct {
	rt core.Runtime

	mu      sync.Mutex // never held at a Point or while a caller's function runs
	entries map[journal.Ref][]journal.Entry
	signals map[journal.Ref][]journal.Signal
	closed  map[journal.Ref]time.Time
}

var (
	_ journal.SweptStore = (*Store)(nil)
	_ journal.Signals    = (*Store)(nil)
)

// New returns an empty store whose points belong to rt.
func New(rt core.Runtime) *Store {
	return &Store{
		rt:      rt,
		entries: map[journal.Ref][]journal.Entry{},
		signals: map[journal.Ref][]journal.Signal{},
		closed:  map[journal.Ref]time.Time{},
	}
}

// write runs one change between its two points.
func (s *Store) write(ctx context.Context, before, after string, change func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.rt.Point(before)
	if err := s.locked(change); err != nil {
		return err
	}
	s.rt.Point(after)
	return nil
}

func (s *Store) locked(f func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return f()
}

// Append writes one entry. The same position with the same kind and body again changes
// nothing; with another kind or body it is a journal.ErrTaken. An entry over
// journal.MaxEntryBytes is a journal.ErrTooLarge.
func (s *Store) Append(ctx context.Context, ref journal.Ref, e journal.Entry) error {
	if e.Pos.Number == 0 || e.Kind == 0 {
		return fmt.Errorf("journal: entry without a number or a kind (%s at %s)", e.Kind, e.Pos)
	}
	if len(e.Body) > journal.MaxEntryBytes {
		return fmt.Errorf("%w: %s, %d bytes", journal.ErrTooLarge, e.Kind, len(e.Body))
	}
	return s.write(ctx, PointAppendBefore, PointAppendAfter, func() error {
		list := s.entries[ref]
		at, found := search(list, e.Pos)
		if found {
			if have := list[at]; have.Kind != e.Kind || !bytes.Equal(have.Body, e.Body) {
				return fmt.Errorf("%w: entry %s", journal.ErrTaken, e.Pos)
			}
			return nil
		}
		e.Body = bytes.Clone(e.Body)
		s.entries[ref] = slices.Insert(list, at, e)
		return nil
	})
}

// search returns where the entry at pos is or belongs.
func search(list []journal.Entry, pos journal.Pos) (at int, found bool) {
	return slices.BinarySearchFunc(list, pos, func(e journal.Entry, pos journal.Pos) int {
		return cmp.Or(cmp.Compare(e.Pos.Epoch, pos.Epoch), cmp.Compare(e.Pos.Number, pos.Number))
	})
}

// Read yields the entries from position from on, as they were stored when it began.
func (s *Store) Read(ctx context.Context, ref journal.Ref, from journal.Pos, yield func(journal.Entry) error) error {
	s.mu.Lock()
	list := s.entries[ref]
	at, _ := search(list, from)
	list = slices.Clone(list[at:]) // the bodies are never changed, only the list is
	s.mu.Unlock()
	for _, e := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		e.Body = bytes.Clone(e.Body)
		if err := yield(e); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Close puts the journal on the work list. Closing it again keeps the later time.
func (s *Store) Close(ctx context.Context, ref journal.Ref, closedAt time.Time) error {
	return s.write(ctx, PointCloseBefore, PointCloseAfter, func() error {
		if have, ok := s.closed[ref]; !ok || have.Before(closedAt) {
			s.closed[ref] = closedAt
		}
		return nil
	})
}

// Closed yields the journals that were closed before the given time, the oldest first.
func (s *Store) Closed(ctx context.Context, before time.Time, yield func(journal.Ref) error) error {
	type item struct {
		ref journal.Ref
		at  time.Time
	}
	var due []item
	s.mu.Lock()
	for ref, at := range s.closed {
		if at.Before(before) {
			due = append(due, item{ref, at})
		}
	}
	s.mu.Unlock()
	// The order of a map differs from run to run; a schedule must not.
	slices.SortFunc(due, func(a, b item) int {
		return cmp.Or(a.at.Compare(b.at), bytes.Compare(a.ref.Org[:], b.ref.Org[:]), bytes.Compare(a.ref.Run[:], b.ref.Run[:]))
	})
	for _, d := range due {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := yield(d.ref); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Drop removes the journal, its signals and its place on the work list. Dropping what is not
// there is no error.
func (s *Store) Drop(ctx context.Context, ref journal.Ref) error {
	return s.write(ctx, PointDropBefore, PointDropAfter, func() error {
		delete(s.entries, ref)
		delete(s.signals, ref)
		delete(s.closed, ref)
		return nil
	})
}

// Put stores one signal. The same signal again changes nothing; another one under the same id
// is a journal.ErrTaken.
func (s *Store) Put(ctx context.Context, ref journal.Ref, sig journal.Signal) error {
	if sig.Kind != journal.SignalStop && sig.Kind != journal.SignalSteer {
		return fmt.Errorf("journal: signal of kind %d", sig.Kind)
	}
	return s.write(ctx, PointSignalBefore, PointSignalAfter, func() error {
		list := s.signals[ref]
		at, found := slices.BinarySearchFunc(list, sig.ID, func(have journal.Signal, id [16]byte) int {
			return bytes.Compare(have.ID[:], id[:])
		})
		if found {
			if have := list[at]; have.Kind != sig.Kind || !bytes.Equal(have.Body, sig.Body) {
				return fmt.Errorf("%w: signal %s", journal.ErrTaken, core.FormatID(sig.ID))
			}
			return nil
		}
		sig.Body = bytes.Clone(sig.Body)
		s.signals[ref] = slices.Insert(list, at, sig)
		return nil
	})
}

// List returns the signals of a run in the order of their ids. A signal stays until the
// journal is dropped: the reader skips what a steer entry names (journal.Unapplied).
func (s *Store) List(ctx context.Context, ref journal.Ref) ([]journal.Signal, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := slices.Clone(s.signals[ref])
	for i := range list {
		list[i].Body = bytes.Clone(list[i].Body)
	}
	return list, nil
}
