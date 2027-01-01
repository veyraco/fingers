package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	journalmem "github.com/veyraco/fingers/journal/mem"
	"github.com/veyraco/fingers/local"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/runstate/mem"
)

// ports is everything behind one copy: the ports of the engine, its stores in memory, and the run that was placed.
type ports struct {
	fake.Ports
	platform *mem.Database
	state    runstate.Store
	journal  journals
	sealer   journal.Sealer
	shards   uint16
	ref      journal.Ref
	order    string
	close    func() error
}

// connect makes the ports that cfg asks for and places the run. With local ports the model, the tools, the sandbox and the
// definitions are those of this machine; the ports of a platform, such as its keys and its proofs, are fakes in both cases.
func connect(ctx context.Context, cfg config, rt core.Runtime, ids *core.IDSource) (*ports, error) {
	if cfg.Ports == portsLocal {
		return connectLocal(ctx, cfg, rt, ids)
	}
	script, err := trialScript()
	if err != nil {
		return nil, err
	}
	host, err := newHost(rt, script)
	if err != nil {
		return nil, err
	}
	org, err := ids.New()
	if err != nil {
		return nil, err
	}
	manifest, err := host.Definitions.Manifest(org, fake.AgentGardener, fake.JobTidy)
	if err != nil {
		return nil, err
	}
	p := &ports{
		Ports: host.Connect(rt), shards: uint16(cmp.Or(cfg.Shards, defaultShards)), journal: journalmem.New(rt),
		order: cmp.Or(cfg.Order, "Tidy the records of the spring season."), close: func() error { return nil },
	}
	p.sealer = journal.NewSealer(rt, p.KeyRing)
	rc, err := host.Run(ids, org, manifest)
	if err != nil {
		return nil, err
	}
	orderRow, runRow, err := rowsOf(rc)
	if err != nil {
		return nil, err
	}
	p.ref = journal.Ref{Org: rc.Org, Run: rc.Run}
	p.platform = mem.New(rt, p.shards)
	if err := p.platform.AddOrder(orderRow); err != nil {
		return nil, err
	}
	if err := p.platform.PlaceRun(runRow); err != nil {
		return nil, err
	}
	p.state = p.platform.Connect(rt)
	return p, nil
}

// newHost returns fakes whose proof of the order is always yes.
func newHost(rt core.Runtime, model fake.Model) (*fake.Host, error) {
	host, err := fake.NewHost(rt, model)
	if err != nil {
		return nil, err
	}
	return host, host.Proofs.Set(doneCheck, port.ProofResult{
		State: port.ProofProved, Evidence: port.Evidence{Kind: core.ProofOutsideEvent, ID: "fingers-dev"},
	})
}

// trialScript is the model of the fake ports: it reads a record, writes a file in the sandbox, changes the record, and says
// that it is done. So a run goes through a read, a sandbox and a change with a row.
func trialScript() (*fake.Scripted, error) {
	usage := port.Usage{Input: 1200, Output: 40}
	return fake.NewScripted(nil,
		fake.Answer{Parts: []fake.Part{fake.Text("I look at the record first."), fake.Call("call_1", "records__get", `{"id":"7"}`)}, Usage: usage},
		fake.Answer{Parts: []fake.Part{fake.Call("call_2", "write", `{"path":"notes.txt","content":"record 7 is out of date"}`)}, Usage: usage},
		fake.Answer{Parts: []fake.Part{fake.Call("call_3", "records__update", `{"id":"7","value":"spring"}`)}, Usage: usage},
		fake.Answer{Parts: []fake.Part{fake.Text("The records agree now.")}, Usage: usage},
	)
}

// connectLocal makes the ports of package local (GR614). Its run state has one shard, one order and one run.
func connectLocal(ctx context.Context, cfg config, rt core.Runtime, ids *core.IDSource) (_ *ports, err error) {
	m := cfg.Connection
	record := modelRecord(m)
	model := local.NewModelStepper(map[string]local.Connection{
		m.Model: {Family: m.Family, BaseURL: m.BaseURL, KeyEnv: m.KeyEnv, Model: m.Model, Record: record},
	})
	host, err := newHost(rt, direct{model})
	if err != nil {
		return nil, err
	}
	// The host outlives ctx: during the hand-over the last turn still needs its tools. close ends it.
	tools, err := local.StartToolHost(context.WithoutCancel(ctx), cfg.ToolHost, cfg.WorkDir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = tools.Close()
		}
	}()
	p := &ports{Ports: host.Connect(rt), shards: 1, order: cfg.Order, close: tools.Close}
	p.Tools, p.Sandbox = local.NewToolGateway(tools), local.NewSandboxBroker(tools)
	p.sealer = journal.NewSealer(rt, p.KeyRing)

	defs := oneModel{ref: port.ConnectionRef{Connection: port.ConnectionID{15: 1}, Model: m.Model}, record: record}
	defs.parts = stableParts()
	p.Definitions = defs
	catalogue, err := p.Tools.Catalogue(ctx, port.ManifestRef{})
	if err != nil {
		return nil, err
	}
	org, err := ids.New()
	if err != nil {
		return nil, err
	}
	rc, err := host.Run(ids, org, port.ManifestRef{})
	if err != nil {
		return nil, err
	}
	if rc.Manifest, err = fake.Seal(org, defs.manifest(catalogue)); err != nil {
		return nil, err
	}
	p.ref = journal.Ref{Org: rc.Org, Run: rc.Run}
	p.journal = journalmem.New(rt)
	if cfg.Session != "" {
		objects := p.Objects
		p.journal = local.NewJournal(rt, p.sealer, p.ref, cfg.Session, func(ctx context.Context, key string) ([]byte, error) {
			r, err := objects.Get(ctx, org, key)
			if err != nil {
				return nil, err
			}
			defer r.Close()
			return io.ReadAll(r)
		})
	}
	orderRow, runRow, err := rowsOf(rc)
	if err != nil {
		return nil, err
	}
	state, err := local.NewState(rt, orderRow, runRow)
	if err != nil {
		return nil, err
	}
	p.platform, p.state = state.Platform, state.Store
	return p, nil
}

// modelRecord is what the catalogue of a platform would say about the model of a connection.
func modelRecord(m connection) dialect.ModelRecord {
	record := dialect.ModelRecord{
		Family: m.Family, Model: m.Model, Window: m.Window, CompactAt: m.CompactAt, MaxOutput: m.MaxOutput,
	}
	switch m.Family {
	case dialect.OpenAIChat:
		record.Switches = dialect.Switches{
			UsageInStream: dialect.UsageOnRequest, MaxTokensField: cmp.Or(m.MaxTokensField, "max_completion_tokens"),
		}
	case dialect.AnthropicMessages:
		record.CacheMarks, record.CacheDefault = true, 5*time.Minute
	}
	return record
}

// direct puts a model path in the place of a fake model.
type direct struct{ port.ModelStepper }

// Connect implements fake.Model.
func (d direct) Connect(core.Runtime) port.ModelStepper { return d.ModelStepper }

// oneModel is a definition source with one agent, whose only text is the preamble of the command line, and one model.
type oneModel struct {
	ref    port.ConnectionRef
	record port.ModelRecord
	parts  port.StableParts
}

// preamble is the name of the text layer of oneModel.
const preamble = "prompt/preamble.txt"

func stableParts() port.StableParts {
	text := []byte(texts.Get(preamble))
	hash := sha256.Sum256(text)
	return port.StableParts{
		Parts: []dialect.StablePart{{Kind: dialect.StableRules, Text: text, Hash: hash}}, Shared: 1, Hash: sha256.Sum256(hash[:]),
	}
}

// manifest returns the manifest of the run with every tool of the catalogue.
func (d oneModel) manifest(c port.ToolCatalogue) *port.Manifest {
	one := func(kind, id string) port.DefinitionVersion {
		return port.DefinitionVersion{Kind: kind, ID: id, Version: 1}
	}
	doc := &port.Manifest{
		Format: 1, Release: 1, Agent: one(fake.KindAgent, "local"), JobDefinition: one(fake.KindJob, "order"),
		Layers: []port.DefinitionVersion{one(fake.KindRules, preamble)}, ToolRegistry: hex.EncodeToString(c.Registry[:]),
		AppTools: []string{}, Models: []port.ConnectionRef{d.ref}, Catalogue: 1,
	}
	for _, tool := range c.Core {
		doc.Tools = append(doc.Tools, tool.Name)
	}
	return doc
}

// Parts implements port.Definitions.
func (d oneModel) Parts(context.Context, port.ManifestRef) (port.StableParts, error) {
	return d.parts, nil
}

// Model implements port.Definitions.
func (d oneModel) Model(_ context.Context, _ port.ManifestRef, c port.ConnectionRef) (port.ModelRecord, error) {
	if c != d.ref {
		return port.ModelRecord{}, port.ErrConnectionRemoved{}
	}
	return d.record, nil
}

// Stopped implements port.Definitions.
func (d oneModel) Stopped(port.ManifestRef) (bool, string) { return false, "" }
