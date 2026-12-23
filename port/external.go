package port

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/veyraco/fingers/core"
)

// ErrOldStart is what ExternalLoop.Start returns for a start that is over (FG8): a later one of the same run has come to the
// worker, or its own loop has ended or was stopped. Nothing was started.
var ErrOldStart = errors.New("port: this start of the external loop is over")

// ExternalLoop is a worker outside the engine that runs the loop of a vendor's SDK
// (FG8, RC82). The SDK's own tools are off; every tool call comes back to the engine and
// is planned, recorded and executed like a call of the engine's own loop.
//
// Every start of a loop has an id, and of two starts of one run the later one has the greater id (LaterStart). The worker sends
// the id with each request of that loop. At most one loop of a run runs at any moment.
type ExternalLoop interface {
	// Start begins the loop: prompt, tool list, maxTurns, session entries to resume from. When the loop with this id runs
	// already, it changes nothing and gives no error, so a start without an answer is sent again. When an older loop of the run
	// runs, the worker ends that one first. An older start, or one whose loop is over, gets ErrOldStart.
	Start(ctx context.Context, rc RunContext, in ExternalStart) error
	// Stop ends the loop with this id and no other one. A start with this id that comes later is over.
	Stop(ctx context.Context, rc RunContext, id string) error
	// Running returns the id of the loop of the run that runs, and starts nothing. A loop runs until the report of its end was
	// answered. An empty id says that no loop of the run runs anywhere; a worker that cannot know this returns an error.
	Running(ctx context.Context, rc RunContext) (id string, err error)
}

// ExternalStart is what the SDK loop is started with (FG8).
type ExternalStart struct {
	ID       string        // the id of this start (StartID)
	Conn     ConnectionRef // the connection and model of the loop
	System   []byte        // the stable text of the manifest, as one system prompt
	Prompt   []byte        // the order message, or the message to go on with
	Tools    []ToolDef     // the run's tools; the SDK's own tools stay off
	MaxTurns uint32        // the turns left to the run
	Resume   [][]byte      // the SDK session entries mirrored so far, in order; empty for a new session
	Sequence uint64        // the number of the last mirrored batch; the next one has the number behind it
}

// StartID returns the id of a start: the place of its entry in the journal, "<epoch>-<number>" (FG8).
func StartID(epoch core.Epoch, number core.Number) string {
	return fmt.Sprintf("%d-%d", epoch, number)
}

// LaterStart reports whether the start a came after the start b of the same run. The two numbers of an id are compared as
// numbers, the epoch first. A text that is no id of a start comes before all of them.
func LaterStart(a, b string) bool {
	epochA, numberA := startNumbers(a)
	epochB, numberB := startNumbers(b)
	return epochA > epochB || epochA == epochB && numberA > numberB
}

func startNumbers(id string) (epoch, number uint64) {
	first, second, _ := strings.Cut(id, "-")
	epoch, errEpoch := strconv.ParseUint(first, 10, 64)
	number, errNumber := strconv.ParseUint(second, 10, 64)
	if errEpoch != nil || errNumber != nil {
		return 0, 0
	}
	return epoch, number
}
