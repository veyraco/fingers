package port

import "context"

// ExternalLoop is a worker outside the engine that runs the loop of a vendor's SDK
// (FG8, RC82). The SDK's own tools are off; every tool call comes back to the engine and
// is planned, recorded and executed like a call of the engine's own loop.
type ExternalLoop interface {
	// Start begins the loop: prompt, tool list, maxTurns, session entries to resume from.
	Start(ctx context.Context, rc RunContext, in ExternalStart) error
	// Stop ends the loop of the run.
	Stop(ctx context.Context, rc RunContext) error
}

// ExternalStart is what the SDK loop is started with (FG8).
type ExternalStart struct {
	Conn     ConnectionRef // the connection and model of the loop
	System   []byte        // the stable text of the manifest, as one system prompt
	Prompt   []byte        // the order message, or the message to go on with
	Tools    []ToolDef     // the run's tools; the SDK's own tools stay off
	MaxTurns uint32        // the turns left to the run
	Resume   [][]byte      // the SDK session entries mirrored so far, in order; empty for a new session
}
