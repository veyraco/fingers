package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/lifecycle"
	"github.com/veyraco/fingers/gen/veyra/fingers/engine/v1/enginev1connect"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
)

const testShards = 8

var (
	ownCopy   = core.CopyID{1}
	otherCopy = core.CopyID{2}
	testOrg   = core.OrgID{7}
	testRun   = core.RunID{9, 9}
)

// rig is a server between hand-made parts, whose answers a test sets. Its fields may be read while tasks run.
type rig struct {
	mu sync.Mutex

	// the engine
	status   engine.WakeStatus
	leaving  bool
	err      error // of the external operations
	result   engine.ExternalResult
	wakes    []engine.WakeReason
	woken    []core.RunShard // the shard of each wake
	external int
	called   engine.ExternalCall     // the last tool call of a loop that reached the engine
	scripted []engine.ScriptToolCall // the tool calls of scripts that reached the engine
	sweeps   []time.Duration
	refuses  bool   // Engine.Drain was called
	accepts  uint64 // the last stored batch; a later one is not stored

	// the keeper
	valid   bool
	started bool
	fences  map[core.RunShard]core.Epoch
	drains  func() error

	// the stores and the life cycle
	version       int
	holder        runstate.Lease
	holderErr     error
	asked         int // how often readiness asked the run store
	stateErr      error
	journalErr    error
	journalSweeps []time.Duration
	journalHangs  bool // a sweep of the journals waits until its context ends
	journalFreed  bool // such a sweep has ended
	stats         lifecycle.Stats

	alarms []Alarm
	logs   []string
	rt     core.Runtime
}

func newRig() *rig {
	return &rig{status: engine.WakeAccepted, valid: true, version: runstate.ContractVersion, fences: map[core.RunShard]core.Epoch{}}
}

func (r *rig) deps(rt core.Runtime) Deps {
	r.rt = rt
	return Deps{
		RT: rt, Copy: ownCopy, Zone: "zone-1", Version: "v0", Shards: testShards, Engine: rigEngine{r}, Keeper: rigKeeper{r},
		State:    rigState{r: r},
		Contract: func(context.Context) (int, error) { return r.version, nil },
		Journal:  func(context.Context) error { return r.journalErr },
		Sweeper: journal.Sweeper{
			Store: rigJournals{r: r}, Clock: rt, Relist: func(context.Context) error { return nil },
			Ready: func(context.Context, journal.Ref) (bool, error) { return true, nil },
		},
		Packing: func() lifecycle.Stats {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.stats
		},
		Alarm: func(a Alarm) { r.alarms = append(r.alarms, a) },
		Log:   func(what string, err error) { r.logs = append(r.logs, what+": "+err.Error()) },
	}
}

func (r *rig) server(t *testing.T, rt core.Runtime) *Server {
	t.Helper()
	s, err := New(r.deps(rt))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// client returns a client whose requests go straight into the handler. Every request comes from a caller of the role.
func (r *rig) client(t *testing.T, role Role) enginev1connect.EngineServiceClient {
	t.Helper()
	return r.clientOf(t, func(*http.Request) (Role, error) { return role, nil })
}

// clientOf is client with a check of the caller of its own.
func (r *rig) clientOf(t *testing.T, identify Identify) enginev1connect.EngineServiceClient {
	t.Helper()
	handler := r.server(t, core.NewRuntime()).Handler(identify)
	return enginev1connect.NewEngineServiceClient(&http.Client{Transport: inProcess{handler}}, "http://engine.example")
}

type inProcess struct{ http.Handler }

func (h inProcess) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Result(), nil
}

type rigEngine struct{ r *rig }

func (e rigEngine) Wake(_ core.OrgID, _ core.RunID, shard core.RunShard, why engine.WakeReason) engine.WakeStatus {
	e.r.wakes, e.r.woken = append(e.r.wakes, why), append(e.r.woken, shard)
	return e.r.status
}
func (e rigEngine) Leaving(core.RunShard) bool { return e.r.leaving }
func (e rigEngine) Sweep(context.Context) error {
	e.r.sweeps = append(e.r.sweeps, e.r.rt.Steady())
	return nil
}

func (e rigEngine) Drain(ctx context.Context) error {
	e.r.refuses = true
	for ctx.Err() == nil {
		e.r.rt.Sleep(10 * time.Millisecond)
	}
	return ctx.Err()
}
func (e rigEngine) Load() (int, float64, bool) { return 3, 0.5, e.r.refuses }
func (e rigEngine) Stats() engine.Stats {
	return engine.Stats{Phases: map[string]int{"model": 2, "tools": 1}}
}

func (e rigEngine) ExternalToolCall(
	_ context.Context, _ core.OrgID, _ core.RunID, in engine.ExternalCall,
) (engine.ExternalResult, error) {
	e.r.external++
	e.r.called = in
	return e.r.result, e.r.err
}

func (e rigEngine) ScriptToolCall(
	_ context.Context, _ core.OrgID, _ core.RunID, in engine.ScriptToolCall,
) (engine.ScriptToolResult, error) {
	e.r.scripted = append(e.r.scripted, in)
	return engine.ScriptToolResult{Result: e.r.result.Result, Stop: e.r.result.Stop}, e.r.err
}

func (e rigEngine) MirrorSession(_ context.Context, _ core.OrgID, _ core.RunID, in engine.ExternalBatch) (uint64, error) {
	e.r.external++
	return min(in.Sequence, e.r.accepts), e.r.err
}

func (e rigEngine) EndExternalLoop(context.Context, core.OrgID, core.RunID, engine.ExternalOutcome) error {
	e.r.external++
	return e.r.err
}

type rigKeeper struct{ r *rig }

func (k rigKeeper) Valid() bool { return k.r.valid }
func (k rigKeeper) Fence(s core.RunShard) (core.Fence, bool) {
	epoch, ok := k.r.fences[s]
	return core.Fence{Shard: s, Copy: ownCopy, Epoch: epoch}, ok
}
func (k rigKeeper) Start() { k.r.started = true }
func (k rigKeeper) Drain(context.Context) error {
	if k.r.drains == nil {
		return nil
	}
	return k.r.drains()
}

type rigState struct {
	runstate.Store // the server calls no other method
	r              *rig
}

func (s rigState) HolderOf(context.Context, core.RunShard) (runstate.Lease, core.Epoch, error) {
	return s.r.holder, 5, s.r.holderErr
}

func (s rigState) ShardsOf(context.Context, core.CopyID) ([]runstate.ShardGrant, uint16, error) {
	s.r.asked++
	return nil, testShards, s.r.stateErr
}

type rigJournals struct {
	journal.SweptStore
	r *rig
}

func (j rigJournals) Closed(ctx context.Context, _ time.Time, _ func(journal.Ref) error) error {
	j.r.journalSweeps = append(j.r.journalSweeps, j.r.rt.Steady())
	if j.r.journalHangs {
		for ctx.Err() == nil {
			j.r.rt.Sleep(10 * time.Millisecond)
		}
		j.r.journalFreed = true
	}
	return nil
}

var errPrivate = errors.New("the letter to Mr. Example says no")
