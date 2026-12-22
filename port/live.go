package port

import "github.com/veyraco/fingers/core"

// LiveFrames carries text and step states to people who watch a run (FG24). Text is joined into frames of a fixed length and sent only while
// somebody watches; the stream is not stored.
type LiveFrames interface {
	// Watched reports whether anybody watches the run. It is asked on the hot path
	// and must answer from memory.
	Watched(run core.RunID) bool
	// Publish sends one frame. It never blocks: the frame is dropped when nobody
	// watches or the buffer is full.
	Publish(run core.RunID, frame []byte)
}
