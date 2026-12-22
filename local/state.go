package local

import (
	"fmt"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/runstate/mem"
)

// State is the run state of one local run (FG28): the store in memory with one shard, one order and one
// run. It ends with the process. What stays of a local run is the session file of its Journal.
type State struct {
	// Store is what the engine works with.
	runstate.Store
	// Platform is the other side of the same store. The program does with it what a platform does
	// around the engine, for example counting a message to the run after it was stored
	// (Platform.NoteSignal).
	Platform *mem.Database
}

// NewState returns the state with the order queued and its first run placed. The fields a caller may set are those of
// mem.Database.AddOrder and PlaceRun; the state of the order is set here, and the run names the order.
func NewState(rt core.Runtime, order runstate.OrderRow, run runstate.RunRow) (*State, error) {
	db := mem.New(rt, 1)
	order.State = core.OrderQueued
	if err := db.AddOrder(order); err != nil {
		return nil, fmt.Errorf("local: the order: %w", err)
	}
	run.Org, run.Order = order.Org, order.ID
	if err := db.PlaceRun(run); err != nil {
		return nil, fmt.Errorf("local: the run: %w", err)
	}
	return &State{Store: db.Connect(rt), Platform: db}, nil
}
