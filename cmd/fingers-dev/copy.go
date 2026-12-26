package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/ee/saving"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/engine/compact/control"
	"github.com/veyraco/fingers/engine/external"
	"github.com/veyraco/fingers/engine/lifecycle"
	"github.com/veyraco/fingers/engine/recovery"
	"github.com/veyraco/fingers/engine/sandbox"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/server"
	"github.com/veyraco/fingers/shard"
)

const (
	defaultShards = 64       // with fake ports
	promptMemory  = 64 << 20 // bytes of prompt parts that the runs share
	activeSeconds = 2 * 3600 // the held time that the order may use
	doneCheck     = "done"   // the check of the order; its answer is always yes, because nobody here knows better
)

// journals is what the copy needs of a journal store: the engine writes and reads it, and the sweeper empties it.
type journals interface {
	journal.SweptStore
	journal.Signals
}

// devCopy is the one engine copy of the program with its one run.
type devCopy struct {
	id       core.CopyID
	ref      journal.Ref
	engine   *engine.Engine
	server   *server.Server
	sweeper  journal.Sweeper
	objects  *datedObjects
	saver    func(control.Setup) compact.Saver
	platform *mem.Database // the side of the run store that a platform has
	close    func() error  // ends what the ports started
}

// lease lets the engine ask a keeper that can only be made after it.
type lease struct{ *shard.Keeper }

// newCopy wires a copy whose run is placed and not started. ctx bounds the start only; close ends what was started.
func newCopy(ctx context.Context, cfg config, log *slog.Logger) (*devCopy, error) {
	rt := core.NewRuntime()
	ids := core.NewIDs(rt)
	id, err := ids.New() // for each start a new one (GR691): the lease of an earlier process is not ours
	if err != nil {
		return nil, err
	}
	p, err := connect(ctx, cfg, rt, ids)
	if err != nil {
		return nil, err
	}
	c := &devCopy{
		id: id, ref: p.ref, platform: p.platform, close: p.close, objects: newDatedObjects(p.Objects), saver: saverOf(cfg),
	}
	families := map[string]dialect.Family{dialect.OpenAIChat: openaichat.Family{}, dialect.AnthropicMessages: anthropic.Family{}}
	held := &lease{}
	boxes := sandbox.New(sandbox.Deps{RT: rt, Broker: p.Sandbox, State: p.state, Lease: held})
	life := lifecycle.New(lifecycle.Deps{
		RT: rt, Lease: held, State: p.state, Journal: p.journal, Sealer: p.sealer, Objects: c.objects, Proof: p.Proof,
		Shards: p.shards, Sandbox: boxes,
		HistoryDays: func(context.Context, core.OrgID) (int, error) { return runHistory, nil },
	})
	e := engine.New(engine.Deps{
		RT: rt, Copy: id, Config: engine.Config{Shards: p.shards, Turns: cfg.Turns}, Lease: held,
		Journal: p.journal, Signals: p.journal, Sealer: p.sealer, State: p.state,
		Prompt: prompt.New(p.Definitions, p.Tools, families, promptMemory), Families: families,
		Model: p.Model, Tools: p.Tools, Defs: p.Definitions, Memory: p.Memory, Objects: c.objects, Tokens: p.Tokens,
		Access: p.Access, Live: p.Live, Steps: p.Records, Updates: p.Updates, Orders: order(p.order),
		Hooks: engine.Hooks{
			Lifecycle: life,
			Recovery: recovery.New(recovery.Deps{
				RT: rt, Copy: id, Lease: held, Journal: p.journal, Signals: p.journal, Sealer: p.sealer, State: p.state,
				Tools: p.Tools, Lifecycle: life,
			}),
			Context: control.New(control.Deps{ // without Levers every lever is on
				RT: rt, Model: p.Model, Defs: p.Definitions, Families: families, Saver: c.saver,
			}),
			Sandbox:  boxes,
			External: external.New(rt, p.External, external.Config{}),
		},
	})
	held.Keeper = shard.New(rt, p.state, id, shard.Config{Zone: cfg.Zone, Address: "http://" + cfg.Listen}, e)
	c.engine = e
	c.sweeper = journal.Sweeper{Store: p.journal, Clock: rt, Ready: life.Ready, Relist: life.Relist}
	c.server, err = server.New(server.Deps{
		RT: rt, Copy: id, Zone: cfg.Zone, Version: version, Shards: p.shards, Engine: e, Keeper: held.Keeper, State: p.state,
		// The store in memory was made by this program, a moment ago.
		Contract: func(context.Context) (int, error) { return runstate.ContractVersion, nil },
		Journal: func(ctx context.Context) error {
			return p.journal.Closed(ctx, time.Time{}, func(journal.Ref) error { return nil })
		},
		Sweeper: c.sweeper, Packing: life.Stats,
		Alarm: func(a server.Alarm) { log.Error("ALARM", "name", a.Name, "new", a.New, "last", a.Last) },
		Log:   func(what string, err error) { log.Warn(what, "err", err) },
	})
	if err != nil {
		_ = p.close()
		return nil, err
	}
	return c, nil
}

// saverOf returns what makes the token saver of a run. The product has the saver of ee/saving; the flag -saver=false puts one
// that saves nothing in its place, and compaction goes on.
func saverOf(cfg config) func(control.Setup) compact.Saver {
	if !cfg.Saver {
		return func(control.Setup) compact.Saver { return compact.SaveNothing{} }
	}
	return func(s control.Setup) compact.Saver {
		return saving.New(saving.Config{
			Counter: s.Counter, Model: s.CounterModel, CompactAt: int(s.Model.CompactAt), KeepRecentTokens: s.KeepTokens,
			WorkDir: cfg.WorkDir,
		})
	}
}

// order is the text of the one order.
type order string

// Message implements engine.OrderMessages.
func (o order) Message(context.Context, port.RunContext) ([]dialect.ContentPart, error) {
	return []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte(o)}}, nil
}

// rowsOf returns the rows of the order and of its first run, as a platform would write them.
func rowsOf(rc port.RunContext) (runstate.OrderRow, runstate.RunRow, error) {
	doc, err := json.Marshal(rc.Manifest.Doc)
	return runstate.OrderRow{
			Org: rc.Org, ID: rc.Order, Kind: rc.OrderKind, RunKind: rc.Kind, Priority: rc.Priority, AgentInstallation: rc.Installation,
			TaskID: rc.Task, StartedBy: rc.StartedBy, PrincipalRef: rc.Principal, ProofKind: core.ProofOutsideEvent,
			CapActiveSeconds: activeSeconds, LongestRunSeconds: activeSeconds, AttemptsAllowed: 1, State: core.OrderQueued,
			DoneCheck: doneCheck,
		}, runstate.RunRow{
			Org: rc.Org, ID: rc.Run, Order: rc.Order, Loop: rc.Loop, Manifest: doc, ManifestHash: rc.Manifest.Hash, JobHandle: rc.Handle,
		}, err
}
