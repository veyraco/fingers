package fake

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// ErrNotInCatalogue means a manifest names a definition, a version or a model that the catalogue does not hold.
var ErrNotInCatalogue = errors.New("fake: this is not in the catalogue")

// The kinds of definitions in a manifest of the fake catalogue.
const (
	KindAgent        = "agent"
	KindJob          = "job_definition"
	KindRules        = "rules"
	KindPersona      = "persona"
	KindSkillIndex   = "skill_index"
	KindOrganization = "organization"
	KindWorkspace    = "workspace"
)

// The names in the fake catalogue (F-06): two agents and three job definitions.
const (
	AgentGardener  = "gardener"
	AgentLibrarian = "librarian"

	JobAnswer = "answer-question"
	JobReport = "write-report"
	JobTidy   = "tidy-records"
)

// ModelOpenAI and ModelAnthropic name the two models of the fake catalogue (GR76): one that takes 12 tools per
// request and no deferred definitions, and one that takes deferred definitions.
func ModelOpenAI() port.ConnectionRef {
	return port.ConnectionRef{Connection: port.ConnectionID{15: 1}, Model: "small-1"}
}

// ModelAnthropic is the model with deferred definitions; see ModelOpenAI.
func ModelAnthropic() port.ConnectionRef {
	return port.ConnectionRef{Connection: port.ConnectionID{15: 2}, Model: "large-1"}
}

// Definitions is a definition source with a small catalogue (AD15 to AD21, RC116, GR76). All texts are invented.
type Definitions struct {
	away       bool
	unreadable map[[32]byte]bool
	registry   string
	tools      []string
	texts      map[port.DefinitionVersion]string
	models     map[port.ConnectionRef]port.ModelRecord

	mu      sync.Mutex
	parts   map[[32]byte]port.StableParts // by the hash of the manifest
	stopped map[string]string             // the name of an agent, a job definition or a connection, and the reason
	built   int
}

// The text layers of the catalogue, all of version 1.
func catalogueTexts() map[port.DefinitionVersion]string {
	return map[port.DefinitionVersion]string{
		{Kind: KindRules, ID: "rules", Version: 1}:               "Do the work you were given. Say what you did. Ask when something is missing.",
		{Kind: KindPersona, ID: AgentGardener, Version: 1}:       "You look after the garden shop. You are brief and friendly.",
		{Kind: KindPersona, ID: AgentLibrarian, Version: 1}:      "You look after the reading room. You are exact and quiet.",
		{Kind: KindJob, ID: JobAnswer, Version: 1}:               "Answer the question from the records. Name the record you used.",
		{Kind: KindJob, ID: JobReport, Version: 1}:               "Write a report of one page and store it as a file.",
		{Kind: KindJob, ID: JobTidy, Version: 1}:                 "Go through the records and correct those that contradict each other.",
		{Kind: KindSkillIndex, ID: "skills", Version: 1}:         "- letters: how to write a letter\n- tables: how to lay out a table",
		{Kind: KindOrganization, ID: "organization", Version: 1}: "Write dates as day, month, year.",
		{Kind: KindWorkspace, ID: "workspace", Version: 1}:       "This workspace plans the spring season.",
		{Kind: KindAgent, ID: AgentGardener, Version: 1}:         "Offer seeds that suit the season.",
		{Kind: KindAgent, ID: AgentLibrarian, Version: 1}:        "Give the shelf of every book you name.",
	}
}

// NewDefinitions returns the catalogue. Its manifests grant every tool of tools.
func NewDefinitions(tools *Tools) *Definitions {
	return &Definitions{
		registry: tools.Registry(), tools: tools.Names(), texts: catalogueTexts(),
		models: map[port.ConnectionRef]port.ModelRecord{
			ModelOpenAI(): {
				Family: dialect.OpenAIChat, Model: ModelOpenAI().Model, Window: 128_000, MaxOutput: 16_384,
				ToolsPerRequest: 12,
				Switches: dialect.Switches{
					UsageInStream: dialect.UsageOnRequest, ReasoningField: "reasoning", MaxTokensField: "max_completion_tokens",
				},
			},
			ModelAnthropic(): {
				Family: dialect.AnthropicMessages, Model: ModelAnthropic().Model, Window: 200_000, CompactAt: 160_000,
				MaxOutput: 32_000, Images: true,
				DeferredTools: true, DeferredMaxTools: MaxDeferredTools, DeferredMaxBytes: MaxDeferredBytes,
				CacheMarks: true, CacheDefault: 5 * time.Minute, CacheLong: time.Hour,
			},
		},
		parts: map[[32]byte]port.StableParts{}, stopped: map[string]string{},
	}
}

// Manifest returns the manifest of a job for an organization. models is the ordered model list; without one it is
// ModelAnthropic with ModelOpenAI as the backup.
func (d *Definitions) Manifest(org core.OrgID, agent, job string, models ...port.ConnectionRef) (port.ManifestRef, error) {
	if len(models) == 0 {
		models = []port.ConnectionRef{ModelAnthropic(), ModelOpenAI()}
	}
	one := func(kind, id string) port.DefinitionVersion {
		return port.DefinitionVersion{Kind: kind, ID: id, Version: 1}
	}
	doc := &port.Manifest{
		Format: 1, Release: 1, Agent: one(KindAgent, agent), JobDefinition: one(KindJob, job),
		Layers: []port.DefinitionVersion{
			one(KindRules, "rules"), one(KindPersona, agent), one(KindSkillIndex, "skills"),
			one(KindOrganization, "organization"), one(KindWorkspace, "workspace"),
		},
		ToolRegistry: d.registry, Tools: slices.Clone(d.tools), AppTools: []string{}, Models: models, Catalogue: 1,
	}
	m, err := Seal(org, doc)
	if err != nil {
		return m, err
	}
	_, err = d.build(m)
	return m, err
}

// Seal returns the reference of a manifest document: its hash is that of the document in canonical form.
func Seal(org core.OrgID, doc *port.Manifest) (port.ManifestRef, error) {
	stored, err := json.Marshal(doc)
	if err != nil {
		return port.ManifestRef{}, err
	}
	if stored, err = core.CanonicalJSON(stored); err != nil {
		return port.ManifestRef{}, err
	}
	return port.ManifestRef{Org: org, Hash: sha256.Sum256(stored), Doc: doc}, nil
}

// Stop is an emergency stop of an agent, a job definition or a connection, by its name (AD21, RC122). An empty
// reason lifts it.
func (d *Definitions) Stop(name, reason string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if reason == "" {
		delete(d.stopped, name)
	} else {
		d.stopped[name] = reason
	}
}

// Built returns how many stable prefixes were built. One manifest is built once, however many runs share it.
func (d *Definitions) Built() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.built
}

// SetAway makes the source stop answering, or answer again: while it is away, Parts and Model return port.ErrAway.
func (d *Definitions) SetAway(away bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.away = away
}

// SetUnreadable takes the definitions of a manifest away, or brings them back: while they are gone, Parts and Model
// return port.ErrUnreadable for that manifest, also when its parts were built before.
func (d *Definitions) SetUnreadable(m port.ManifestRef, unreadable bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.unreadable == nil {
		d.unreadable = map[[32]byte]bool{}
	}
	d.unreadable[m.Hash] = unreadable
}

// fault returns what stands in the way of an answer about the manifest. The caller holds the lock.
func (d *Definitions) fault(m port.ManifestRef) error {
	switch {
	case d.away:
		return port.ErrAway{}
	case d.unreadable[m.Hash]:
		return port.ErrUnreadable{}
	}
	return nil
}

// Connect returns the definition reader of one engine copy.
func (d *Definitions) Connect(rt core.Runtime) port.Definitions { return definitionReader{d, rt} }

type definitionReader struct {
	d  *Definitions
	rt core.Runtime
}

func (c definitionReader) Parts(ctx context.Context, m port.ManifestRef) (port.StableParts, error) {
	return ask(ctx, c.rt, "definitions/Parts", func() (port.StableParts, error) {
		c.d.mu.Lock()
		defer c.d.mu.Unlock()
		if err := c.d.fault(m); err != nil {
			return port.StableParts{}, err
		}
		if parts, ok := c.d.parts[m.Hash]; ok {
			return parts, nil
		}
		parts, err := c.d.build(m)
		if err == nil {
			c.d.parts[m.Hash] = parts
			c.d.built++
		}
		return parts, err
	})
}

func (c definitionReader) Model(ctx context.Context, m port.ManifestRef, conn port.ConnectionRef) (port.ModelRecord, error) {
	return ask(ctx, c.rt, "definitions/Model", func() (port.ModelRecord, error) {
		c.d.mu.Lock()
		defer c.d.mu.Unlock()
		if err := c.d.fault(m); err != nil {
			return port.ModelRecord{}, err
		}
		record, ok := c.d.models[conn]
		if !ok {
			return record, fmt.Errorf("%w: model %s of connection %s", ErrNotInCatalogue, conn.Model, conn.Connection)
		}
		return record, nil
	})
}

func (c definitionReader) Stopped(m port.ManifestRef) (bool, string) {
	c.rt.Point("definitions/Stopped")
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	names := []string{m.Doc.Agent.ID, m.Doc.JobDefinition.ID}
	for _, model := range m.Doc.Models {
		names = append(names, model.Connection.String())
	}
	for _, name := range names {
		if reason := c.d.stopped[name]; reason != "" {
			return true, name + ": " + reason
		}
	}
	return false, ""
}

// build puts the stable parts of a manifest into the order of FG17.
func (d *Definitions) build(m port.ManifestRef) (port.StableParts, error) {
	if m.Doc == nil {
		return port.StableParts{}, errors.New("fake: the manifest has no document")
	}
	if sealed, err := Seal(m.Org, m.Doc); err != nil || sealed.Hash != m.Hash {
		return port.StableParts{}, errors.New("fake: the hash of the manifest is not that of its document")
	}
	layers := append([]port.DefinitionVersion{m.Doc.Agent, m.Doc.JobDefinition}, m.Doc.Layers...)
	order := []struct {
		kind   dialect.StableKind
		layer  string
		shared bool // the same text for every organization
	}{
		{dialect.StableRules, KindRules, true},
		{dialect.StablePersona, KindPersona, true},
		{dialect.StableJob, KindJob, true},
		{dialect.StableSkillIndex, KindSkillIndex, true},
		{dialect.StableOrganization, KindOrganization, false},
		{dialect.StableWorkspace, KindWorkspace, false},
		{dialect.StableAgent, KindAgent, false},
	}
	var out port.StableParts
	total := sha256.New()
	for _, part := range order {
		i := slices.IndexFunc(layers, func(v port.DefinitionVersion) bool { return v.Kind == part.layer })
		if i < 0 {
			continue
		}
		text, ok := d.texts[layers[i]]
		if !ok {
			return port.StableParts{}, fmt.Errorf("%w: %s %s, version %d", ErrNotInCatalogue, layers[i].Kind, layers[i].ID, layers[i].Version)
		}
		hash := sha256.Sum256([]byte(text))
		out.Parts = append(out.Parts, dialect.StablePart{Kind: part.kind, Text: []byte(text), Hash: hash})
		total.Write(hash[:])
		if part.shared {
			out.Shared = len(out.Parts)
		}
	}
	copy(out.Hash[:], total.Sum(nil))
	return out, nil
}

// SampleTools returns the tools of the fake catalogue: a core set of six, four of them in the sandbox, and ten
// deferred ones, so that a model with 12 tools per request cannot take them all.
func SampleTools() []Tool {
	object := func(properties string) []byte {
		return []byte(`{"type":"object","properties":{` + properties + `}}`)
	}
	const text = `{"type":"string"}`
	inside, outside := core.ScopeInside, core.ScopeOutside
	return []Tool{
		{Def: port.ToolDef{Name: "read", Description: "Read a file", Schema: object(`"path":` + text)}, Effect: core.EffectReads, Scope: inside, Core: true, Sandbox: true},
		{Def: port.ToolDef{Name: "write", Description: "Write a file", Schema: object(`"path":` + text + `,"content":` + text)}, Effect: core.EffectRepeatable, Scope: inside, Core: true, Sandbox: true, Target: "path"},
		{Def: port.ToolDef{Name: "bash", Description: "Run a command", Schema: object(`"command":` + text)}, Effect: core.EffectRepeatableWithKey, Scope: inside, Core: true, Sandbox: true},
		{Def: port.ToolDef{Name: "edit", Description: "Change a file", Schema: object(`"path":` + text)}, Effect: core.EffectRepeatableWithKey, Scope: inside, Core: true, Sandbox: true, Target: "path"},
		{Def: port.ToolDef{Name: "records__get", Description: "Read a record", Schema: object(`"id":` + text)}, Effect: core.EffectReads, Scope: inside, Core: true},
		{Def: port.ToolDef{Name: "records__update", Description: "Change a record", Schema: object(`"id":` + text + `,"value":` + text)}, Effect: core.EffectRepeatableWithKey, Scope: inside, Core: true, Target: "id"},
		{Def: port.ToolDef{Name: "records__list", Description: "List the records", Schema: object("")}, Effect: core.EffectReads, Scope: inside},
		{Def: port.ToolDef{Name: "records__delete", Description: "Delete a record", Schema: object(`"id":` + text)}, Effect: core.EffectRepeatableWithKey, Scope: inside, AskPerson: true, Target: "id"},
		{Def: port.ToolDef{Name: "notes__add", Description: "Add a note to a record", Schema: object(`"id":` + text + `,"text":` + text)}, Effect: core.EffectRepeatableWithKey, Scope: inside, Target: "id"},
		{Def: port.ToolDef{Name: "calendar__free", Description: "Find free days", Schema: object("")}, Effect: core.EffectReads, Scope: inside},
		{Def: port.ToolDef{Name: "mcp__post__send", Description: "Send a letter", Schema: object(`"to":` + text + `,"text":` + text)}, Effect: core.EffectNotRepeatable, Scope: outside, Target: "to"},
		{Def: port.ToolDef{Name: "mcp__post__status", Description: "See where a letter is", Schema: object(`"id":` + text)}, Effect: core.EffectReads, Scope: outside},
		{Def: port.ToolDef{Name: "mcp__shop__order", Description: "Order seeds", Schema: object(`"item":` + text)}, Effect: core.EffectRepeatableWithKey, Scope: outside, AskPerson: true, Target: "item"},
		{Def: port.ToolDef{Name: "mcp__shop__stock", Description: "See what the shop has", Schema: object("")}, Effect: core.EffectReads, Scope: outside},
		{Def: port.ToolDef{Name: "mcp__weather__today", Description: "Read the weather of today", Schema: object("")}, Effect: core.EffectReads, Scope: outside},
		{Def: port.ToolDef{Name: "mcp__weather__week", Description: "Read the weather of the week", Schema: object("")}, Effect: core.EffectReads, Scope: outside},
	}
}
