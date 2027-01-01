// Package server puts one engine copy behind its service (FG1, FG54) and keeps it running: it looks for work that no wake
// told about, sweeps the journals of ended runs, says whether the copy is ready, and gives the shards away before the process
// ends (FG29).
//
// It builds nothing. A program makes the engine, its hooks and the keeper of the shards, and hands them over in Deps: so this
// package needs neither ee/ nor local/, and the same server stands in fingers-dev and in the program of a platform.
//
// The files:
//
//	server.go    what the package works with; the start, the loops and the end of a copy
//	rpc.go       the five operations of EngineService
//	identity.go  who may call which operation
//	health.go    /livez and /readyz
//
// Invariants:
//
//   - A copy starts only on stored state of its own version (FG3), and only with a sweeper that asks whether a journal may go
//     (FG34): without one the journals would stay for ever, and with one that does not ask, runs would lose theirs.
//     The sweeper also has to look for the journals that could not be listed when their runs ended (journal.Sweeper.Relist).
//   - No operation is open to a caller whose identity is not known, and none is open to a caller of another role.
//   - A wake saves time and nothing else. No rule about safety rests on it or on the address in its answer.
//   - Nothing that a request carries, and no text of an error, goes into an answer of a failed call or into a log: the
//     organization, the run and the kind of the failure do.
package server

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/lifecycle"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

// The times of a copy. Those that are guesses are measured with real runs (docs/architecture/limits-and-clock.md).
const (
	sweepRuns     = time.Second            // FP10
	sweepJournals = 10 * time.Minute       // guess
	packWait      = 10 * time.Second       // guess: what is not packed by then is found by the sweep of another copy
	storeCall     = 2 * time.Second        // guess: the longest one question of the server to a store may take
	packLook      = 50 * time.Millisecond  // how often the end looks whether a record is still being packed
	loopLook      = 250 * time.Millisecond // how late a loop notices that the copy has ended
)

// ErrContract means that the stored state has another version than this code (FG3).
var ErrContract = errors.New("server: the stored state has another version")

// ErrNotPacked means that a copy ended while records of ended runs were not written (FG34). Their journals stay, and the sweep
// of another copy packs them.
var ErrNotPacked = errors.New("server: records of ended runs are left to the sweep")

// Engine is what the server uses of the engine (FG1). engine.Engine implements it.
type Engine interface {
	engine.ExternalRequests
	engine.ScriptRequests
	Wake(org core.OrgID, run core.RunID, shard core.RunShard, why engine.WakeReason) engine.WakeStatus
	Leaving(s core.RunShard) bool
	Sweep(ctx context.Context) error
	Drain(ctx context.Context) error
	Load() (runs int, memoryFraction float64, draining bool)
	Stats() engine.Stats
}

// Keeper is what the server uses of the keeper of the shards (FG29). shard.Keeper implements it.
type Keeper interface {
	engine.LeaseView
	Start()
	Drain(ctx context.Context) error
}

// Alarm is something that a person has to look at (FG34, FG53). It names runs and counts, and has no text of a customer.
type Alarm struct {
	Name string // AlarmUnreadable
	New  uint64 // how many came since the last alarm of this name
	Last string // the last one of them
}

// AlarmUnreadable is the alarm for journals that could not be read whole, where confirmed entries were lost or changed in the
// store, or in which a restart noted a loss (lifecycle.Stats.Unreadable).
const AlarmUnreadable = "journal_unreadable"

// Deps is what a server works with (FG1). All fields are needed, except those whose comment says otherwise.
type Deps struct {
	RT      core.Runtime
	Copy    core.CopyID // new for every start of a process: a copy never goes on with the lease of an earlier one
	Zone    string      // for Describe; may be empty
	Version string      // of the program, for Describe; may be empty
	Shards  uint16      // the number of run shards of the cell

	Engine Engine
	Keeper Keeper
	State  runstate.Store
	// Contract returns the version of the stored state. The copy starts only when it is runstate.ContractVersion.
	Contract func(ctx context.Context) (int, error)
	// Journal asks the store of the journals for a sign of life, for /readyz.
	Journal func(ctx context.Context) error
	// Sweeper drops the journals of ended runs. Its Ready and its Relist must be set, both of the life cycle
	// (lifecycle.Lifecycle).
	Sweeper journal.Sweeper
	// Packing returns the numbers of the life cycle (lifecycle.Lifecycle.Stats).
	Packing func() lifecycle.Stats

	// Alarm is told what a person has to look at. It must not wait.
	Alarm func(Alarm)
	// Log takes one line about something that failed and is tried again; what names the thing and never holds a text of a
	// customer. It must not wait. It may be nil.
	Log func(what string, err error)
}

// check names the first part that is missing.
func (d Deps) check() error {
	for _, part := range [...]struct {
		name string
		ok   bool
	}{
		{"RT", d.RT != nil}, {"Copy", !d.Copy.IsZero()}, {"Shards", d.Shards > 0}, {"Engine", d.Engine != nil},
		{"Keeper", d.Keeper != nil}, {"State", d.State != nil}, {"Contract", d.Contract != nil}, {"Journal", d.Journal != nil},
		{"Sweeper.Store", d.Sweeper.Store != nil}, {"Sweeper.Clock", d.Sweeper.Clock != nil},
		{"Sweeper.Ready", d.Sweeper.Ready != nil}, {"Sweeper.Relist", d.Sweeper.Relist != nil},
		{"Packing", d.Packing != nil}, {"Alarm", d.Alarm != nil},
	} {
		if !part.ok {
			return fmt.Errorf("server: %s is missing", part.name)
		}
	}
	return nil
}

// Server is the service of one engine copy (FG1, FG54). It is safe for any number of callers.
type Server struct {
	d Deps

	mu       sync.Mutex // never held while something waits
	started  bool
	draining bool
	ended    bool
	alarmed  uint64 // lifecycle.Stats.Unreadable at the last alarm
	endLoops []context.CancelFunc

	ready readiness
}

// New returns the server of a copy that has not started yet.
func New(d Deps) (*Server, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	if d.Log == nil {
		d.Log = func(string, error) {}
	}
	return &Server{d: d}, nil
}

// Start compares the version of the stored state and then lets the copy claim shards and work. It is called once.
func (s *Server) Start(ctx context.Context) error {
	ctx, cancel := s.bounded(ctx, storeCall)
	defer cancel()
	version, err := s.d.Contract(ctx)
	if err != nil {
		return fmt.Errorf("server: version of the stored state: %w", err)
	}
	if version != runstate.ContractVersion {
		return fmt.Errorf("%w: it has %d, and this program works on %d", ErrContract, version, runstate.ContractVersion)
	}
	s.mu.Lock()
	again := s.started
	s.started = true
	s.mu.Unlock()
	if again {
		return errors.New("server: started twice")
	}
	s.d.Keeper.Start()
	s.every("server/runs", sweepRuns, func(ctx context.Context) {
		if err := s.d.Engine.Sweep(ctx); err != nil {
			s.d.Log("sweep of the runs", err)
		}
		s.lookForAlarms()
	})
	s.every("server/journals", sweepJournals, func(ctx context.Context) {
		if _, err := s.d.Sweeper.Sweep(ctx); err != nil {
			s.d.Log("sweep of the journals", err)
		}
	})
	return nil
}

// every calls fn again and again, one call at a time, with pause between two calls, until the copy has ended. The context of
// a call ends with the copy, so a store that does not answer cannot hold a loop behind the end.
func (s *Server) every(name string, pause time.Duration, fn func(ctx context.Context)) {
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.endLoops = append(s.endLoops, cancel)
	over := s.ended
	s.mu.Unlock()
	if over { // the end came first and did not see this loop
		cancel()
	}
	s.d.RT.Go(name, func() {
		defer cancel()
		for {
			for until := s.d.RT.Steady() + pause; ; {
				if s.isOver() {
					return
				}
				left := until - s.d.RT.Steady()
				if left <= 0 {
					break
				}
				s.d.RT.Sleep(min(left, loopLook))
			}
			fn(ctx)
		}
	})
}

func (s *Server) isOver() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended
}

func (s *Server) isDraining() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.draining
}

// lookForAlarms raises an alarm when more journals could not be read than at the last look.
func (s *Server) lookForAlarms() {
	stats := s.d.Packing()
	s.mu.Lock()
	var more uint64
	if stats.Unreadable > s.alarmed { // the loop and the end of the copy look side by side, and one may have older numbers
		more, s.alarmed = stats.Unreadable-s.alarmed, stats.Unreadable
	}
	s.mu.Unlock()
	if more > 0 {
		s.d.Alarm(Alarm{Name: AlarmUnreadable, New: more, Last: stats.LastUnreadable})
	}
}

// Drain is the planned end of a copy (FG29): it takes no new run, gives every shard away at the end of a turn, and waits a short
// time for the records that are being packed. The sweeps go on until the shards are gone, because a run that is still here must
// hear of a stop. It returns within shard.HandOverLimit and packWait, and earlier when ctx ends.
//
// The errors are those of the hand-over (shard.ErrNotHandedOver) and ErrNotPacked. After either of them nothing is lost: the
// shards go to other copies when the lease runs out, and the sweep of another copy packs.
func (s *Server) Drain(ctx context.Context) error {
	s.mu.Lock()
	s.draining = true
	s.mu.Unlock()

	// The engine must refuse new work while the keeper gives the shards away, so both run at the same time. Once the keeper
	// has stopped, nothing takes a shard from the engine any more, and its own wait ends too.
	engineCtx, stop := context.WithCancel(ctx)
	defer stop()
	engineDone := s.d.RT.NewQueue(1)
	s.d.RT.Go("server/drain", func() { engineDone.Put(s.d.Engine.Drain(engineCtx) == nil) })
	err := s.d.Keeper.Drain(ctx)
	stop()
	engineDone.Take(-1)

	for until := s.d.RT.Steady() + packWait; s.d.Packing().Packing > 0; s.d.RT.Sleep(packLook) {
		if ctx.Err() != nil || s.d.RT.Steady() >= until {
			err = errors.Join(err, fmt.Errorf("%w: %d", ErrNotPacked, s.d.Packing().Packing))
			break
		}
	}
	s.lookForAlarms() // the last packings may have found a broken journal, and no loop looks any more
	s.mu.Lock()
	s.ended = true
	endLoops := s.endLoops
	s.mu.Unlock()
	for _, end := range endLoops {
		end()
	}
	return err
}

// bounded returns a context that ends after d on the clock of the copy.
func (s *Server) bounded(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := s.d.RT.After(d, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}
