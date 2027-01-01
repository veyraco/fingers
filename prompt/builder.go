// Package prompt builds what a model reads: the fixed start of a request, once for each manifest, and the pieces of a
// run behind it, each once (FG17 to FG20).
//
// The order of a request is always the same (FG17, RC81):
//
//	tools · rules · persona · job · skill index · [mark 1] · the organization's skills and apps ·
//	instructions of the organization, the workspace and the agent · memory core · [mark 2] · order and messages · [moving mark]
//
// The texts before mark 1 (rules, persona, job, skill index) are the same for every organization. The tool list in front of
// them is the same only for organizations with equal tools: in the Deferred form it holds the granted definitions.
// Everything before the memory core is a Prefix: a Builder makes it once and all runs of the manifest share it. The memory
// core and what follows are the Pieces of one run.
//
// Invariants:
//
//   - A byte that was sent is never edited while a run goes on. A change is a new block at the end (FG18). Only
//     Pieces.Reset, after a compaction, starts the messages anew.
//   - Nothing in the fixed part depends on time, on an id or on the order in which a gateway lists its tools.
//   - Bytes of one organization are never handed to another one.
//   - The package keeps no state of its own and takes no time: it runs under the simulator.
//
// Sections builds the system text of the command line and of a server from the recorded texts.
package prompt

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// Builder makes the fixed prefixes and keeps those that are in use (FG18). It is safe for many tasks.
type Builder struct {
	defs     port.Definitions
	tools    port.ToolGateway
	families map[string]dialect.Family
	profiles []modelProfile // never changed once a run may have a prefix
	cache    cache
}

// New returns a builder over the request families, by their names. maxBytes bounds the prefixes it keeps for later runs;
// a prefix that a run uses is found again whatever the bound (see cache).
func New(defs port.Definitions, tools port.ToolGateway, families map[string]dialect.Family, maxBytes int64) *Builder {
	profiles, err := readProfiles(builtinProfiles)
	if err != nil {
		panic(err) // the table is part of the program
	}
	return &Builder{
		defs: defs, tools: tools, families: families, profiles: profiles,
		cache: cache{max: max(maxBytes, 0), slots: map[prefixKey]*slot{}},
	}
}

// Prefix is the fixed start of every request of the runs that share a manifest and a model (FG17, FG18). It is never
// changed after it was built, and many runs hold the same one.
type Prefix struct {
	Family    dialect.Family
	Encoded   dialect.Prefix // fixed bytes and the offset of the first cache mark
	Form      ToolForm       // Deferred | GeneralPair (FG20, RC91)
	ToolNames []string       // the tools in the order they are sent, fixed for the run
	Hash      [32]byte       // the hash of Encoded; with a profile that is not plain, of Encoded.Hash and what the profile says

	model dialect.ModelRecord
	life  time.Duration // the lifetime that the marks in Encoded ask for; 0 is the provider's default
	// long returns the same prefix with the long lifetime on its marks. It is encoded when the first run needs it. Nil
	// when the provider has no long lifetime or the definitions already ask for one.
	long func() (dialect.Prefix, error)
}

// Prefix returns the bytes up to and including the organization, workspace and agent instructions. They are encoded once
// per manifest and model record and never changed afterwards; the record names the family.
//
// The three sources are asked on every call. They answer from memory, and so a run makes the same calls whether the
// prefix is there or not: under the simulator, what the cache holds never changes a schedule.
func (b *Builder) Prefix(ctx context.Context, m port.ManifestRef, c port.ConnectionRef) (*Prefix, error) {
	model, err := b.defs.Model(ctx, m, c)
	if err != nil {
		return nil, fmt.Errorf("prompt: the model record: %w", err)
	}
	return b.PrefixFor(ctx, m, model)
}

// PrefixFor is Prefix for a record that the caller already has: the engine's, when a route moved to another pool and
// the record of the catalogue no longer says which family and switches the request is built with.
func (b *Builder) PrefixFor(ctx context.Context, m port.ManifestRef, model dialect.ModelRecord) (*Prefix, error) {
	family := b.families[model.Family]
	if family == nil {
		return nil, fmt.Errorf("prompt: there is no request family %q", model.Family)
	}
	parts, err := b.defs.Parts(ctx, m)
	if err != nil {
		return nil, fmt.Errorf("prompt: the stable parts: %w", err)
	}
	catalogue, err := b.tools.Catalogue(ctx, m)
	if err != nil {
		return nil, fmt.Errorf("prompt: the tool catalogue: %w", err)
	}
	// Every way to the first request of a run comes through here, so settings that no request could carry out end here.
	settings := m.Doc.RunSettings()
	if err := settings.Check(); err != nil {
		return nil, port.ErrUnreadable{Cause: err}
	}
	if catalogue, err = catalogue.WithCore(settings.CoreTools); err != nil {
		return nil, port.ErrUnreadable{Cause: err}
	}
	// A tool that the settings took out of the core set may have no way left to the model. That is a fault of the settings,
	// not one that another try would mend.
	if len(settings.CoreTools) > 0 {
		if _, _, err := chooseTools(catalogue, model); err != nil {
			return nil, port.ErrUnreadable{Cause: err}
		}
	}
	return b.cache.get(prefixKey{m.Org, m.Hash, model}, func() (*Prefix, error) {
		return encode(family, model, profileFor(b.profiles, model), parts, catalogue)
	})
}

// encode builds one prefix. It is pure: the same input gives the same bytes on every engine copy.
func encode(family dialect.Family, model dialect.ModelRecord, profile modelProfile, parts dialect.StableParts, catalogue port.ToolCatalogue) (*Prefix, error) {
	if err := checkOrder(parts); err != nil {
		return nil, err
	}
	form, tools, err := chooseTools(catalogue, model)
	if err != nil {
		return nil, err
	}
	parts = profile.apply(withIndex(parts, catalogue.Index))
	encoded, err := family.EncodePrefix(parts, tools, model)
	if err != nil {
		return nil, fmt.Errorf("prompt: encode the prefix: %w", err)
	}
	p := &Prefix{
		Family: family, Encoded: encoded, Form: form, ToolNames: make([]string, len(tools)), Hash: profile.mark(encoded.Hash),
		model: model, life: parts.MarkLife,
	}
	for i, t := range tools {
		p.ToolNames[i] = t.Name
	}
	if model.CacheMarks && model.CacheLong > 0 && parts.MarkLife == 0 && !profile.NoLongCache {
		parts.MarkLife = model.CacheLong
		p.long = sync.OnceValues(func() (dialect.Prefix, error) { return family.EncodePrefix(parts, tools, model) })
	}
	return p, nil
}

// size is what the cache counts for a prefix: its bytes, twice where a second encoding with the long lifetime may follow.
func (p *Prefix) size() int64 {
	n := int64(len(p.Encoded.Bytes))
	if p.long != nil {
		n *= 2
	}
	return n
}

// checkOrder refuses stable parts that are not in the order of FG17, and text of an organization before the first mark.
func checkOrder(parts dialect.StableParts) error {
	if parts.Shared < 0 || parts.Shared > len(parts.Parts) {
		return fmt.Errorf("prompt: %d of %d stable parts are shared", parts.Shared, len(parts.Parts))
	}
	last := dialect.StableRules
	for i, p := range parts.Parts {
		if p.Kind < last || p.Kind > dialect.StableAgent {
			return fmt.Errorf("prompt: stable part %d has kind %d behind kind %d", i, p.Kind, last)
		}
		if i < parts.Shared && p.Kind > dialect.StableSkillIndex {
			return fmt.Errorf("prompt: stable part %d belongs to an organization and is marked as shared", i)
		}
		last = p.Kind
	}
	return nil
}

// withIndex puts the tool index behind the parts about skills and apps (AD25). It names the tools an organization was
// granted, so it never stands before the first mark. The input is not changed.
func withIndex(parts dialect.StableParts, index []byte) dialect.StableParts {
	if len(index) == 0 {
		return parts
	}
	at := slices.IndexFunc(parts.Parts, func(p dialect.StablePart) bool { return p.Kind > dialect.StableApps })
	if at < 0 {
		at = len(parts.Parts)
	}
	part := dialect.StablePart{Kind: dialect.StableApps, Text: index, Hash: sha256.Sum256(index)}
	parts.Parts = slices.Insert(slices.Clone(parts.Parts), at, part)
	parts.Hash = hashOf(parts.Parts)
	return parts
}

// hashOf returns the hash of stable parts: SHA-256 over the hashes of all parts in order.
func hashOf(parts []dialect.StablePart) (sum [32]byte) {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p.Hash[:])
	}
	h.Sum(sum[:0])
	return sum
}

// ToolForm says how a model reaches the tools that are not in the core set (FG20, RC91).
type ToolForm uint8

// The two forms.
const (
	// Deferred sends every granted definition; the provider keeps all but the core set out of the context until the
	// model finds them.
	Deferred ToolForm = 1
	// GeneralPair sends the core set and two general tools: one finds a definition, the other calls the tool it found.
	GeneralPair ToolForm = 2
)

// The caps on deferred definitions where the model record names none (RC91).
const (
	defaultDeferredTools = 40
	defaultDeferredBytes = 120_000
)

// chooseTools returns the form for a model and the definitions to send, in a fixed order: the core set, the general pair
// or the deferred definitions, each sorted by name (WI32, WI40). So the order in which a gateway lists them has no effect.
func chooseTools(catalogue port.ToolCatalogue, model dialect.ModelRecord) (ToolForm, []dialect.ToolDef, error) {
	form, rest := GeneralPair, []dialect.ToolDef(nil)
	if model.DeferredTools && fitsDeferred(catalogue.Deferred, model) {
		form, rest = Deferred, catalogue.Deferred
	} else {
		// A host whose core set is everything has no pair.
		for _, t := range []dialect.ToolDef{catalogue.Search, catalogue.Run} {
			if t.Name != "" {
				rest = append(rest, t)
			}
		}
		if len(catalogue.Deferred) > 0 && len(rest) < 2 {
			return 0, nil, errors.New("prompt: the model cannot reach the deferred tools: the catalogue has no general pair")
		}
	}

	tools := slices.Concat(catalogue.Core, rest)
	for i := range tools {
		tools[i].Deferred = form == Deferred && i >= len(catalogue.Core)
	}
	byName := func(a, b dialect.ToolDef) int { return strings.Compare(a.Name, b.Name) }
	slices.SortStableFunc(tools[:len(catalogue.Core)], byName)
	slices.SortStableFunc(tools[len(catalogue.Core):], byName)

	seen := make(map[string]bool, len(tools))
	inContext := 0
	for _, t := range tools {
		if t.Name == "" || seen[t.Name] {
			return 0, nil, fmt.Errorf("prompt: the catalogue has no name for a tool, or two tools named %q", t.Name)
		}
		seen[t.Name] = true
		if !t.Deferred {
			inContext++
		}
	}
	if limit := int(model.ToolsPerRequest); limit > 0 && inContext > limit {
		return 0, nil, fmt.Errorf("prompt: %d tool definitions, and the model takes %d in a request", inContext, limit)
	}
	return form, tools, nil
}

// fitsDeferred reports whether all deferred definitions together stay within the caps of the model record.
func fitsDeferred(tools []dialect.ToolDef, model dialect.ModelRecord) bool {
	maxTools, maxBytes := int(model.DeferredMaxTools), int(model.DeferredMaxBytes)
	if maxTools == 0 {
		maxTools = defaultDeferredTools
	}
	if maxBytes == 0 {
		maxBytes = defaultDeferredBytes
	}
	size := 0
	for _, t := range tools {
		size += len(t.Name) + len(t.Description) + len(t.Schema)
	}
	return len(tools) <= maxTools && size <= maxBytes
}
