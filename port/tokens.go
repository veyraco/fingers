package port

import (
	"context"
	"time"
)

// Tokens mints the internal token a run's tool calls carry (A1, W62). The host
// makes it from RunContext.Principal; the engine can ask for one and cannot make one.
type Tokens interface {
	// ForRun returns the token of the run: the rights that both the agent and the person
	// or grant behind it have, with the run kind as a claim (W62).
	ForRun(ctx context.Context, rc RunContext) (token []byte, expires time.Time, err error)
}
