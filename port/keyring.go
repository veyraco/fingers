package port

import (
	"context"
	"errors"

	"github.com/veyraco/fingers/core"
)

// ErrNoKeyVersion is wrapped by KeyRing.DataKeyVersion when a version of a data key was never made or was destroyed, so that
// nobody will ever have it again. What was sealed under it counts as unreadable for good: the journal of an ended run is
// divided, and leaves the store (journal.Salvage). So a key ring answers it only when it knows this from the place that makes
// and destroys the keys, never from a cache or a copy that may be behind. Every other error means "try again".
var ErrNoKeyVersion = errors.New("port: this version of the data key does not exist")

// KeyRing gives the data keys of an organization, under which journal entries are
// sealed (FG52, S-084). Keys live in a bounded cache and are dropped when the
// organization is erased.
type KeyRing interface {
	// DataKey returns the current key for sealing, with its version.
	DataKey(ctx context.Context, org core.OrgID) (version uint32, key []byte, err error)
	// DataKeyVersion returns the key of an earlier version, for opening. The error wraps ErrNoKeyVersion only when
	// it is certain that this version does not exist and never will.
	DataKeyVersion(ctx context.Context, org core.OrgID, version uint32) ([]byte, error)
}
