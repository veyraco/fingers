package port

import (
	"context"

	"github.com/veyraco/fingers/core"
)

// KeyRing gives the data keys of an organization, under which journal entries are
// sealed (FG52, S-084). Keys live in a bounded cache and are dropped when the
// organization is erased.
type KeyRing interface {
	// DataKey returns the current key for sealing, with its version.
	DataKey(ctx context.Context, org core.OrgID) (version uint32, key []byte, err error)
	// DataKeyVersion returns the key of an earlier version, for opening.
	DataKeyVersion(ctx context.Context, org core.OrgID, version uint32) ([]byte, error)
}
