package port

import (
	"context"

	"github.com/veyraco/fingers/dialect"
)

// StableParts is the stable part of a request for one manifest: ordered byte parts
// with hashes, in the order of FG17 (FG18, AD15, AD16).
type StableParts = dialect.StableParts

// ModelRecord is the catalogue record of one (connection, model) pair: family,
// window, compaction threshold, deferred tools, tool cap, cache marks (GR76, S-099).
type ModelRecord = dialect.ModelRecord

// Definitions is the definition reader: agent definitions, text layers and the model
// catalogue, all held in the engine's own memory (AD15 to AD21, RC116, GR76). No
// method leaves the process.
type Definitions interface {
	// Parts returns the ordered byte parts with hashes, in the order of FG17.
	Parts(ctx context.Context, m ManifestRef) (StableParts, error)
	// Model returns the catalogue record: family, window, compaction threshold,
	// deferred tools, tool cap, cache marks.
	Model(ctx context.Context, c ConnectionRef) (ModelRecord, error)
	// Stopped reports an emergency stop that names the manifest's agent, job
	// definition or provider, and says which (AD21, RC122).
	Stopped(m ManifestRef) (bool, string)
}
