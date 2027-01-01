package fake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// The caps of a catalogue (AD25, RC91).
const (
	// MaxCoreTools is the largest core set.
	MaxCoreTools = 8
	// MaxDeferredTools is the largest number of deferred definitions.
	MaxDeferredTools = 40
	// MaxDeferredBytes is the largest size of all deferred definitions together.
	MaxDeferredBytes = 120_000
)

// The names of the general pair in the fake catalogue. The engine learns them from the catalogue, like any other.
const (
	searchTool = "tools__search"
	runTool    = "tools__run"
)

// The errors of the gateway that a test may look for.
var (
	// ErrNoSuchTool means the run has no tool of that name. A tool that exists and was not granted looks the same.
	ErrNoSuchTool = errors.New("fake: the run has no such tool")
	// ErrNotApproved means a call that waits for a yes was executed without it (U18).
	ErrNotApproved = errors.New("fake: nobody approved this call")
	// ErrBadPlan means Execute got a plan that Plan would not have made.
	ErrBadPlan = errors.New("fake: this is not the plan of the call")
)

// DefaultToolLimit is the limit of a tool that names none (TL4).
func DefaultToolLimit() port.ToolLimit {
	return port.ToolLimit{MaxResultBytes: 32 << 10, Timeout: 30 * time.Second}
}

// Tools is the tool gateway with the tools behind it (FG20, FG23, FG32, RC73, RC91, U18). Changing calls go to an
// Owner; reading calls are answered here.
type Tools struct {
	owner    *Owner
	list     []*Tool
	registry [32]byte

	mu       sync.Mutex
	approved map[approval]bool
	held     map[string]bool // the tools whose calls the gateway holds
	reads    []Use
	standIns []Use
}

// Use is one call that changed nothing: a reading call, or one that a stand-in answered (FG32, RC73).
type Use struct {
	Key       core.ToolKey
	Tool      string
	Arguments string // canonical
}

type approval struct {
	org    core.OrgID
	run    core.RunID
	digest core.Digest
}

// NewTools returns a gateway over tools. It refuses a catalogue that breaks the caps.
func NewTools(owner *Owner, tools ...Tool) (*Tools, error) {
	g := &Tools{owner: owner, approved: map[approval]bool{}, held: map[string]bool{}}
	hash := sha256.New()
	cored, deferred, size := 0, 0, 0
	for _, t := range tools {
		if err := t.check(); err != nil {
			return nil, err
		}
		if g.find(t.Def.Name) != nil || t.Def.Name == searchTool || t.Def.Name == runTool {
			return nil, fmt.Errorf("fake: there are two tools named %s", t.Def.Name)
		}
		limit := DefaultToolLimit()
		if t.Limit.MaxResultBytes > 0 {
			limit.MaxResultBytes = t.Limit.MaxResultBytes
		}
		if t.Limit.Timeout > 0 {
			limit.Timeout = t.Limit.Timeout
		}
		t.Limit = limit
		t.Def.Deferred = !t.Core
		if t.Core {
			cored++
		} else {
			deferred++
			size += len(t.Def.Name) + len(t.Def.Description) + len(t.Def.Schema)
		}
		fmt.Fprintf(hash, "%q %q %q %d %d\n", t.Def.Name, t.Def.Description, t.Def.Schema, t.Effect, t.Scope)
		g.list = append(g.list, &t)
	}
	if cored > MaxCoreTools || deferred > MaxDeferredTools || size > MaxDeferredBytes {
		return nil, fmt.Errorf("fake: the catalogue is over its caps: %d core tools, %d deferred with %d bytes", cored, deferred, size)
	}
	copy(g.registry[:], hash.Sum(nil))
	return g, nil
}

// Registry returns the digest of the tool registry as a manifest names it (AD20).
func (g *Tools) Registry() string { return hex.EncodeToString(g.registry[:]) }

// Names returns the names of all tools, for a manifest that grants every one.
func (g *Tools) Names() []string {
	names := make([]string, len(g.list))
	for i, t := range g.list {
		names[i] = t.Def.Name
	}
	return names
}

// Hold makes the gateway hold the calls of a tool that it plans from now on, as a host does for a connection that is
// away or a limit that is closed (S-101); false ends it. A held call does not run without its yes (Approve).
func (g *Tools) Hold(tool string, held bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held[tool] = held
}

// Approve is the yes to one planned call of a run: a person's, or the host's for a call that it holds.
func (g *Tools) Approve(rc port.RunContext, p port.ToolPlan) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.approved[approval{rc.Org, rc.Run, p.Digest}] = true
}

// Reads returns the reading calls that ran, in order.
func (g *Tools) Reads() []Use {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.reads)
}

// StandIns returns the changing calls of runs that never write for real, which a stand-in answered (RC73). Their keys
// follow the owner rules like those of any other call, so each key is here once.
func (g *Tools) StandIns() []Use {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.standIns)
}

// Connect returns the gateway as one engine copy sees it.
func (g *Tools) Connect(rt core.Runtime) port.ToolGateway { return toolGateway{g, rt} }

func (g *Tools) find(name string) *Tool {
	for _, t := range g.list {
		if t.Def.Name == name {
			return t
		}
	}
	return nil
}

// granted returns the tool of that name if the manifest grants it.
func (g *Tools) granted(m port.ManifestRef, name string) (*Tool, error) {
	t := g.find(name)
	if t == nil || !slices.Contains(m.Doc.Tools, name) && !slices.Contains(m.Doc.AppTools, name) {
		return nil, fmt.Errorf("%w: %s", ErrNoSuchTool, name)
	}
	return t, nil
}

// manifest checks that a manifest was made for these tools.
func (g *Tools) manifest(m port.ManifestRef) error {
	if m.Doc == nil {
		return errors.New("fake: the manifest has no document")
	}
	if m.Doc.ToolRegistry != g.Registry() {
		return errors.New("fake: the manifest names another release of the tool registry")
	}
	return nil
}

type toolGateway struct {
	g  *Tools
	rt core.Runtime
}

func (c toolGateway) Catalogue(ctx context.Context, m port.ManifestRef) (port.ToolCatalogue, error) {
	return ask(ctx, c.rt, "tools/Catalogue", func() (port.ToolCatalogue, error) { return c.g.catalogue(m) })
}

func (c toolGateway) Plan(ctx context.Context, rc port.RunContext, call port.ToolCall) (port.ToolPlan, error) {
	return ask(ctx, c.rt, "tools/Plan", func() (port.ToolPlan, error) { return c.g.plan(rc, call) })
}

func (c toolGateway) CloseKey(ctx context.Context, rc port.RunContext, tool string, key core.ToolKey) (port.CloseOutcome, error) {
	return ask(ctx, c.rt, "tools/CloseKey", func() (port.CloseOutcome, error) {
		if err := checkKey(rc, key); err != nil {
			return port.CloseOutcome{}, err
		}
		t := c.g.find(tool)
		if t != nil && t.Sandbox {
			return port.CloseOutcome{}, fmt.Errorf("%w: %s is a sandbox tool and its key belongs to the SandboxBroker", ErrBadPlan, tool)
		}
		if t == nil || !t.Effect.Changes() {
			return port.CloseOutcome{}, fmt.Errorf("fake: %q is no changing tool, so no owner has a key for it", tool)
		}
		out := c.g.owner.close(key)
		if out.State == port.CloseUnknown {
			if first, hit := c.g.owner.logged(key); hit {
				out = port.CloseOutcome{State: port.CloseDone, Result: first}
			}
		}
		return out, nil
	})
}

func (c toolGateway) Execute(ctx context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	return ask(ctx, c.rt, "tools/Execute", func() (port.ToolResult, error) {
		if err := checkKey(rc, key); err != nil {
			return port.ToolResult{}, err
		}
		if err := c.g.checkPlan(rc, p); err != nil {
			return port.ToolResult{}, err
		}
		if p.Tool == searchTool {
			c.g.note(&c.g.reads, key, p)
			return cut(port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: c.g.search(rc, p.Canonical)}, p.MaxBytes), nil
		}
		t := c.g.find(p.Tool)
		if !t.Effect.Changes() {
			c.g.note(&c.g.reads, key, p)
			if t.Takes > 0 {
				if err := pause(ctx, c.rt, t.Takes); err != nil {
					return port.ToolResult{}, err
				}
			}
			return cut(t.answer(p.Canonical), p.MaxBytes), nil
		}
		call := ownerCall{key: key, digest: p.Digest, tool: t, target: p.Target, args: p.Canonical, standIn: !rc.WritesForReal()}
		result, err := c.g.owner.execute(ctx, call)
		if call.standIn && result.Status == port.ToolOK { // the first call under the key, and no other
			c.g.note(&c.g.standIns, key, p)
		}
		return cut(result, p.MaxBytes), err
	})
}

func (g *Tools) note(list *[]Use, key core.ToolKey, p port.ToolPlan) {
	g.mu.Lock()
	defer g.mu.Unlock()
	*list = append(*list, Use{Key: key, Tool: p.Tool, Arguments: string(p.Canonical)})
}

func (g *Tools) catalogue(m port.ManifestRef) (port.ToolCatalogue, error) {
	if err := g.manifest(m); err != nil {
		return port.ToolCatalogue{}, err
	}
	out := port.ToolCatalogue{Limits: map[string]port.ToolLimit{}, Registry: g.registry}
	out.Search, out.Run = generalPair()
	out.Limits[searchTool], out.Limits[runTool] = DefaultToolLimit(), DefaultToolLimit()
	var index bytes.Buffer
	for _, t := range g.list {
		if _, err := g.granted(m, t.Def.Name); err != nil {
			continue
		}
		out.Limits[t.Def.Name] = t.Limit
		if t.Core {
			out.Core = append(out.Core, t.Def)
			continue
		}
		out.Deferred = append(out.Deferred, t.Def)
		fmt.Fprintf(&index, "- %s: %s\n", t.Def.Name, t.Def.Description)
	}
	out.Index = index.Bytes()
	return out, nil
}

// generalPair returns the two tools through which a model reaches the tools of the index (RC91).
func generalPair() (search, run port.ToolDef) {
	search = port.ToolDef{
		Name:        searchTool,
		Description: "Find tools of the index by a word of their name or description",
		Schema:      []byte(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`),
	}
	run = port.ToolDef{
		Name:        runTool,
		Description: "Call a tool of the index",
		Schema:      []byte(`{"type":"object","properties":{"name":{"type":"string"},"arguments":{"type":"object"}},"required":["name","arguments"]}`),
	}
	return search, run
}

func (g *Tools) plan(rc port.RunContext, call port.ToolCall) (port.ToolPlan, error) {
	if err := g.manifest(rc.Manifest); err != nil {
		return port.ToolPlan{}, err
	}
	if call.Number == 0 || call.ProviderID == "" && call.ExternalID == "" {
		return port.ToolPlan{}, errors.New("fake: a call needs its number and an id")
	}
	fromOutside := call.Origin == port.OriginSandboxScript || call.Origin == port.OriginSDKLoop || call.Origin == port.OriginScript
	if fromOutside != (call.ExternalID != "") ||
		!fromOutside && call.Origin != port.OriginEngineLoop && call.Origin != port.OriginHost {
		return port.ToolPlan{}, errors.New("fake: a call needs its origin, and an external id exactly when it comes from outside the engine")
	}
	name, arguments := call.Tool, call.Arguments
	if name == runTool {
		var inner struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(arguments, &inner); err != nil {
			return port.ToolPlan{}, fmt.Errorf("fake: the arguments of %s: %w", runTool, err)
		}
		name, arguments = inner.Name, inner.Arguments
	}
	canonical, err := core.CanonicalJSON(arguments)
	if err != nil {
		return port.ToolPlan{}, err
	}
	if canonical[0] != '{' {
		return port.ToolPlan{}, fmt.Errorf("%w: they are no object", core.ErrBadJSON)
	}
	return g.planned(rc, name, canonical)
}

// planned returns the only plan there is for a tool and its canonical arguments.
func (g *Tools) planned(rc port.RunContext, name string, canonical []byte) (port.ToolPlan, error) {
	if name == ScriptTool {
		return port.ToolPlan{
			Tool: name, Effect: core.EffectReads, Scope: core.ScopeInside, Canonical: canonical, Script: true,
			Digest: core.DigestOf(name, canonical), Approval: port.ApprovalNone, MaxBytes: 128 << 10,
		}, nil
	}
	if name == searchTool {
		return port.ToolPlan{
			Tool: name, Effect: core.EffectReads, Scope: core.ScopeInside, Canonical: canonical,
			Digest: core.DigestOf(name, canonical), Approval: port.ApprovalNone, MaxBytes: DefaultToolLimit().MaxResultBytes,
		}, nil
	}
	t, err := g.granted(rc.Manifest, name)
	if err != nil {
		return port.ToolPlan{}, err
	}
	p := port.ToolPlan{
		Tool: name, Effect: t.Effect, Scope: t.Scope, Target: target(canonical, t.Target), Canonical: canonical,
		Digest: core.DigestOf(name, canonical), Approval: port.ApprovalNone, Sandbox: t.Sandbox, MaxBytes: t.Limit.MaxResultBytes,
		Money: t.Money, Counted: t.Counted,
	}
	g.mu.Lock()
	held := g.held[name]
	g.mu.Unlock()
	switch {
	case held && t.AskPerson:
		p.Approval = port.ApprovalHostHoldsAndAskPerson
	case held:
		p.Approval = port.ApprovalHostHolds
	case t.AskPerson:
		p.Approval = port.ApprovalAskPerson
	}
	return p, nil
}

// asksPerson reports whether a plan with this rule needs the yes of a person.
func asksPerson(n port.ApprovalNeed) bool {
	return n == port.ApprovalAskPerson || n == port.ApprovalHostHoldsAndAskPerson
}

// target reads the argument that says what a call changes.
func target(canonical []byte, name string) string {
	var arguments map[string]any
	if name == "" || json.Unmarshal(canonical, &arguments) != nil {
		return ""
	}
	text, _ := arguments[name].(string)
	return text
}

// checkPlan checks the permission again and that nobody changed the plan on its way (FG32).
func (g *Tools) checkPlan(rc port.RunContext, p port.ToolPlan) error {
	if err := g.manifest(rc.Manifest); err != nil {
		return err
	}
	want, err := g.planned(rc, p.Tool, p.Canonical)
	if err != nil {
		return err
	}
	// What a call waits for can change between its plan and its run; whether a person is asked cannot.
	if p.Digest != want.Digest || p.Effect != want.Effect || p.Scope != want.Scope || p.Target != want.Target ||
		asksPerson(p.Approval) != asksPerson(want.Approval) || p.Sandbox != want.Sandbox || p.MaxBytes != want.MaxBytes {
		return fmt.Errorf("%w: %s", ErrBadPlan, p.Tool)
	}
	if p.Sandbox {
		return fmt.Errorf("%w: %s is a sandbox tool and goes through the SandboxBroker", ErrBadPlan, p.Tool)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if p.Approval != port.ApprovalNone && !g.approved[approval{rc.Org, rc.Run, p.Digest}] {
		return fmt.Errorf("%w: %s", ErrNotApproved, p.Tool)
	}
	return nil
}

// checkKey refuses a key that cannot be one of the run.
func checkKey(rc port.RunContext, key core.ToolKey) error {
	if key.Org != rc.Org || key.Run != rc.Run || key.Org.IsZero() || key.Run.IsZero() || key.Epoch == 0 || key.Turn == 0 || key.Call == 0 {
		return fmt.Errorf("fake: %s is no key of run %s", key, rc.Run)
	}
	return nil
}

// search returns the granted definitions that hold the asked word, as JSON.
func (g *Tools) search(rc port.RunContext, canonical []byte) []byte {
	word := strings.ToLower(target(canonical, "query"))
	type found struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Arguments   json.RawMessage `json:"arguments"`
	}
	list := []found{}
	for _, t := range g.list {
		if _, err := g.granted(rc.Manifest, t.Def.Name); err != nil || t.Core {
			continue
		}
		if strings.Contains(strings.ToLower(t.Def.Name+" "+t.Def.Description), word) {
			list = append(list, found{t.Def.Name, t.Def.Description, t.Def.Schema})
		}
	}
	out, err := json.Marshal(list)
	if err != nil {
		panic(err) // every schema was checked when the tool was added
	}
	return out
}

// cut shortens a result to the limit of its tool, at the border of a character.
func cut(r port.ToolResult, limit int) port.ToolResult {
	if len(r.Body) <= limit {
		return r
	}
	for limit > 0 && !utf8.RuneStart(r.Body[limit]) {
		limit--
	}
	r.Body, r.Truncated = r.Body[:limit:limit], true
	return r
}
