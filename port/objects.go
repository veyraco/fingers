package port

import (
	"context"
	"errors"
	"io"

	"github.com/veyraco/fingers/core"
)

// ErrNoObject is returned by Objects.Get for a key that the organization has no object under (FG34).
var ErrNoObject = errors.New("port: there is no such object")

// Objects stores what is too large for the journal: long tool results, saved files and
// packed run records (GR124, GR48, FG34). The implementation encrypts every object under
// the organization's key.
type Objects interface {
	// Put stores the object read from r under key.
	Put(ctx context.Context, org core.OrgID, key string, r io.Reader) error
	// Get opens the object stored under key. An error that wraps ErrNoObject means that there is none; after any other
	// error nobody knows, and whoever asks must not act as if the object were missing.
	Get(ctx context.Context, org core.OrgID, key string) (io.ReadCloser, error)
}
