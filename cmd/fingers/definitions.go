package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openairesponses"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
)

// definitions is a definition source with one agent and one model. What a platform would read from its releases is the
// system text of the session here.
type definitions struct {
	ref    port.ConnectionRef
	record port.ModelRecord
	parts  port.StableParts
}

// alias is the name under which the engine and the model path know a model of the catalogue.
func (m model) alias() string { return m.Provider + "/" + m.ID }

// record is what the catalogue of a platform would say about the model.
func (m model) record() dialect.ModelRecord {
	record := dialect.ModelRecord{
		Family: m.Family, Model: m.ID, Window: m.Window, CompactAt: m.CompactAt, MaxOutput: m.MaxOutput, Images: m.Images,
	}
	switch m.Family {
	case dialect.OpenAIChat:
		record.Switches = dialect.Switches{
			UsageInStream: dialect.UsageOnRequest, MaxTokensField: cmp.Or(m.MaxTokensField, "max_completion_tokens"),
		}
	case dialect.AnthropicMessages:
		record.CacheMarks, record.CacheDefault = true, 5*time.Minute
		record.Switches.AdaptiveThinking = m.AdaptiveThinking
	case openairesponses.Name:
		if m.SignIn != "" { // what the provider asks of a program that uses a plan
			record.Switches = dialect.Switches{NoMaxOutput: true, NoCacheRetention: true, ToolsAsNamespaces: true}
		}
	}
	record.Switches.NoEffort = takesNoEffort(m.Family, m.ID)
	return record
}

// newDefinitions returns the source for a job with this model and these system texts, in their order. An empty text is left
// out. The texts and the hashes over them never change afterwards, so the prefix of the job stays the same for every request.
func newDefinitions(m model, texts ...string) definitions {
	d := definitions{ref: port.ConnectionRef{Connection: port.ConnectionID{15: 1}, Model: m.alias()}, record: m.record()}
	all := sha256.New()
	for _, text := range texts {
		if text == "" {
			continue
		}
		hash := sha256.Sum256([]byte(text))
		all.Write(hash[:])
		d.parts.Parts = append(d.parts.Parts, dialect.StablePart{Kind: dialect.StableRules, Text: []byte(text), Hash: hash})
	}
	d.parts.Shared = len(d.parts.Parts)
	copy(d.parts.Hash[:], all.Sum(nil))
	return d
}

// manifest returns the manifest of a job with the tools of the catalogue.
func (d definitions) manifest(c port.ToolCatalogue) *port.Manifest {
	one := func(kind, id string) port.DefinitionVersion {
		return port.DefinitionVersion{Kind: kind, ID: id, Version: 1}
	}
	doc := &port.Manifest{
		Format: 1, Release: 1, Agent: one(fake.KindAgent, "local"), JobDefinition: one(fake.KindJob, "order"),
		Layers:       []port.DefinitionVersion{one(fake.KindRules, hex.EncodeToString(d.parts.Hash[:]))},
		ToolRegistry: hex.EncodeToString(c.Registry[:]), Tools: []string{}, AppTools: []string{},
		Models: []port.ConnectionRef{d.ref}, Catalogue: 1,
	}
	for _, tool := range c.Core {
		doc.Tools = append(doc.Tools, tool.Name)
	}
	return doc
}

// Parts implements port.Definitions.
func (d definitions) Parts(context.Context, port.ManifestRef) (port.StableParts, error) {
	return d.parts, nil
}

// Model implements port.Definitions.
func (d definitions) Model(_ context.Context, _ port.ManifestRef, c port.ConnectionRef) (port.ModelRecord, error) {
	if c != d.ref {
		return port.ModelRecord{}, port.ErrConnectionRemoved{}
	}
	return d.record, nil
}

// Stopped implements port.Definitions.
func (d definitions) Stopped(port.ManifestRef) (bool, string) { return false, "" }
