package port

import (
	"context"
	"io"

	"github.com/veyraco/fingers/core"
)

// Objects stores what is too large for the journal: long tool results, saved files and
// packed run records (GR124, GR48, FG34). The implementation encrypts every object under
// the organization's key.
type Objects interface {
	// Put stores the object read from r under key.
	Put(ctx context.Context, org core.OrgID, key string, r io.Reader) error
	// Get opens the object stored under key.
	Get(ctx context.Context, org core.OrgID, key string) (io.ReadCloser, error)
}
