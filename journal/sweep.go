package journal

import (
	"context"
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
// Close a journal only after its packed record is stored: from then on the record is the
// only copy that stays. Every copy of an engine may sweep; dropping a journal twice does
// nothing.
//
// The time of a close is a wall clock time, because it is compared by another process than
// the one that wrote it. A clock that is wrong makes a journal go earlier or later; it
// loses nothing.
type Sweeper struct {
	Store SweptStore
	Clock core.Clock
	// Keep is how long a closed journal stays; zero means KeepClosed.
	Keep time.Duration
}

// Sweep makes one pass over the work list and returns how many journals it dropped. A
// journal that cannot be dropped stays on the list for the next pass and does not hold up
// the others; the error then counts them and wraps the first cause.
func (s Sweeper) Sweep(ctx context.Context) (dropped int, err error) {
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
		if err := s.Store.Drop(ctx, ref); err != nil {
			if failed++; cause == nil {
				cause = err
			}
			return nil
		}
		dropped++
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
