package journal

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/veyraco/fingers/core"
)

// KeepClosed is how long a closed journal stays in the store when nothing else is
// configured (FG34).
const KeepClosed = 2 * time.Hour

// ClosedJournals is the work list of a store: the journals that Store.Close noted and
// Store.Drop has not removed.
type ClosedJournals interface {
	// Closed yields every journal that was closed before the given time. It stops with the
	// error yield returns. yield may call Drop.
	Closed(ctx context.Context, before time.Time, yield func(Ref) error) error
}

// SweptStore is a store whose closed journals can be listed.
type SweptStore interface {
	Store
	ClosedJournals
}

// Sweeper drops the journals of closed runs some time after they were closed (FG34).
//
// Without Ready, close a journal only after its packed record is stored: from then on the
// record is the only copy that stays. With Ready a journal may be closed before that, and
// also before the row of its run says that the run is over. Every copy of an engine may
// sweep; dropping a journal twice does nothing.
//
// The time of a close is a wall clock time, because it is compared by another process than
// the one that wrote it. A clock that is wrong makes a journal go earlier or later; it
// loses nothing.
type Sweeper struct {
	Store SweptStore
	Clock core.Clock
	// Keep is how long a closed journal stays; zero means KeepClosed.
	Keep time.Duration
	// Ready reports whether nobody needs the journal any more: its run is over and the
	// packed record is stored. It may do what is missing, such as the packing, and answer
	// false until a later pass. A journal that is not ready, or whose answer is an error,
	// stays on the list. Nil means that every journal on the list is ready.
	Ready func(ctx context.Context, ref Ref) (bool, error)
	// Relist runs at the beginning of each pass. It puts the journals of ended runs on the list
	// that the store refused to list when their runs ended; otherwise nobody would ever drop
	// them. Its error is part of that of the pass and does not hold up the pass. Whoever sets
	// Ready of a life cycle sets this too (lifecycle.Lifecycle.Relist). Nil means that every
	// journal is listed when its run ends.
	Relist func(ctx context.Context) error
}

// Sweep makes one pass over the work list and returns how many journals it dropped. A
// journal that is not ready or cannot be dropped stays on the list for the next pass and
// does not hold up the others; the error then counts those with a fault and wraps the first
// cause.
func (s Sweeper) Sweep(ctx context.Context) (dropped int, err error) {
	var relist error
	if s.Relist != nil {
		if relist = s.Relist(ctx); relist != nil {
			relist = fmt.Errorf("journal: journals that no list names: %w", relist)
		}
	}
	if relist != nil {
		return 0, errors.Join(relist)
	}
	return s.sweep(ctx)
}

// sweep goes over the work list once.
func (s Sweeper) sweep(ctx context.Context) (dropped int, err error) {
	keep := s.Keep
	if keep <= 0 {
		keep = KeepClosed
	}
	var failed int
	var cause error
	err = s.Store.Closed(ctx, s.Clock.Now().Add(-keep), func(ref Ref) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		gone, err := s.drop(ctx, ref)
		if err != nil {
			if failed++; cause == nil {
				cause = err
			}
			return nil
		}
		if gone {
			dropped++
		}
		return nil
	})
	if err != nil {
		return dropped, fmt.Errorf("journal: list of closed journals: %w", err)
	}
	if failed > 0 {
		return dropped, fmt.Errorf("journal: %d closed journals were not dropped: %w", failed, cause)
	}
	return dropped, nil
}

// drop removes one journal when nobody needs it any more, and reports whether it did.
func (s Sweeper) drop(ctx context.Context, ref Ref) (bool, error) {
	if s.Ready != nil {
		if ready, err := s.Ready(ctx, ref); err != nil || !ready {
			return false, err
		}
	}
	if err := s.Store.Drop(ctx, ref); err != nil {
		return false, err
	}
	return true, nil
}
