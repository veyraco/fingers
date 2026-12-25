package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/rpc"
	"github.com/veyraco/fingers/toolcall"
)

// The two tools that ask the memory of the caller.
const (
	toolRecall   = "memory_recall"
	toolRemember = "memory_remember"

	memoryText   = 8000             // characters of a question or of an item
	memoryItems  = 8                // of an answer, when the model names no number
	memoryAnswer = 20_000           // characters of an answer; a longer one ends in "…"
	memoryResult = 4 * memoryAnswer // the same in bytes: a character has at most four
)

// memoryLink is the way to the memory of the caller. *rpc.Link has it.
type memoryLink interface {
	MemoryKey() string
	Recall(ctx context.Context, query string, limit int) ([]rpc.MemoryItem, error)
	Remember(ctx context.Context, kind, text string) (id, mergedInto string, err error)
}

// gateway stands in front of the owner of the tools of one job.
//
// The rules:
//
//   - A call whose arguments a person changed runs with the changed ones and never with those of the model. It is repaired,
//     checked against the schema and planned like a call of the model, and what fails there does not run.
//   - Every result of a memory tool names whose memory it was, errors too. Without that nobody could take it out of the
//     conversation when another run carries it on.
type gateway struct {
	port.ToolGateway
	memory memoryLink // nil: the model has no memory tools
	// only names the tools that the caller allows; nil: all. The engine shows and calls what the catalogue has, so what is not
	// allowed is not in it. The memory tools have a switch of their own.
	only []string

	mu     sync.Mutex
	edited map[core.ToolKey]json.RawMessage
}

// edit says that the call of the key runs with these arguments. It is called before the call starts.
func (g *gateway) edit(key core.ToolKey, arguments json.RawMessage) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.edited == nil {
		g.edited = map[core.ToolKey]json.RawMessage{}
	}
	g.edited[key] = arguments
}

// Catalogue implements port.ToolGateway.
func (g *gateway) Catalogue(ctx context.Context, m port.ManifestRef) (port.ToolCatalogue, error) {
	c, err := g.ToolGateway.Catalogue(ctx, m)
	if err != nil || g.memory == nil && g.only == nil {
		return c, err
	}
	banned := func(name string) bool { return g.only != nil && !slices.Contains(g.only, name) }
	c.Core = slices.DeleteFunc(slices.Clone(c.Core), func(d port.ToolDef) bool { return banned(d.Name) })
	c.Deferred = slices.DeleteFunc(slices.Clone(c.Deferred), func(d port.ToolDef) bool { return banned(d.Name) })
	limits := map[string]port.ToolLimit{} // a tool with a limit can be called, also when the model does not see it
	for name, limit := range c.Limits {
		if !banned(name) {
			limits[name] = limit
		}
	}
	c.Limits = limits
	if g.memory == nil {
		return c, nil
	}
	digest := sha256.New()
	digest.Write(c.Registry[:])
	for _, name := range []string{toolRecall, toolRemember} {
		file := "tools/memory/" + strings.TrimPrefix(name, "memory_")
		def := port.ToolDef{Name: name, Description: texts.Get(file + "_description.txt"), Schema: []byte(texts.Get(file + "_schema.json"))}
		c.Core = append(c.Core, def)
		limits[name] = port.ToolLimit{MaxResultBytes: memoryResult}
		digest.Write([]byte(def.Name + "\x00" + def.Description + "\x00"))
		digest.Write(def.Schema)
	}
	copy(c.Registry[:], digest.Sum(nil))
	return c, nil
}

func (g *gateway) owns(tool string) bool {
	return g.memory != nil && (tool == toolRecall || tool == toolRemember)
}

// Plan implements port.ToolGateway.
func (g *gateway) Plan(ctx context.Context, rc port.RunContext, call port.ToolCall) (port.ToolPlan, error) {
	if !g.owns(call.Tool) {
		return g.ToolGateway.Plan(ctx, rc, call)
	}
	canonical, err := core.CanonicalJSON(call.Arguments)
	if err != nil {
		return port.ToolPlan{}, err
	}
	p := port.ToolPlan{
		Tool: call.Tool, Effect: core.EffectReads, Scope: core.ScopeInside, Canonical: canonical,
		Digest: core.DigestOf(call.Tool, canonical), Approval: port.ApprovalNone, MaxBytes: memoryResult, Money: core.MoneyNo,
	}
	if call.Tool == toolRemember {
		p.Effect, p.Scope, p.Target = core.EffectNotRepeatable, core.ScopeOutside, "memory"
	}
	return p, nil
}

// Execute implements port.ToolGateway.
func (g *gateway) Execute(ctx context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	g.mu.Lock()
	arguments, changed := g.edited[key]
	g.mu.Unlock()
	if changed {
		catalogue, err := g.Catalogue(ctx, rc.Manifest)
		if err != nil {
			return port.ToolResult{}, err
		}
		again, failed := toolcall.PlanCall(ctx, g, rc, toolcall.Limits{}, &catalogue, port.ToolCall{
			Number: key.Call, Tool: p.Tool, Arguments: arguments, Origin: port.OriginEngineLoop,
		})
		if failed != nil {
			return *failed, nil
		}
		p = again
	}
	if g.owns(p.Tool) {
		return g.remembering(ctx, p), ctx.Err()
	}
	return g.ToolGateway.Execute(ctx, rc, p, key)
}

// CloseKey implements port.ToolGateway. The memory keeps no keys, so nobody knows what became of a call that was cut off.
func (g *gateway) CloseKey(ctx context.Context, rc port.RunContext, tool string, key core.ToolKey) (port.CloseOutcome, error) {
	if g.owns(tool) {
		return port.CloseOutcome{State: port.CloseUnknown}, nil
	}
	return g.ToolGateway.CloseKey(ctx, rc, tool, key)
}

// remembering runs a tool of the memory. What the memory holds is outside content.
func (g *gateway) remembering(ctx context.Context, p port.ToolPlan) port.ToolResult {
	details, err := encode(object{"owner": g.memory.MemoryKey()})
	if err != nil {
		details = nil // a text always has a JSON form
	}
	var text string
	var failed bool
	if p.Tool == toolRecall {
		text, failed = g.recall(ctx, p.Canonical)
	} else {
		text, failed = g.remember(ctx, p.Canonical)
	}
	r := port.ToolResult{Status: port.ToolOK, Label: port.LabelOutsideContent, Private: !failed, Body: []byte(text), Details: details}
	if failed {
		r.Status = port.ToolError
	}
	if len(r.Body) > p.MaxBytes {
		r.Body, r.Truncated = []byte(strings.ToValidUTF8(text[:p.MaxBytes], "")), true
	}
	return r
}

func (g *gateway) recall(ctx context.Context, raw []byte) (text string, failed bool) {
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return err.Error(), true
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return texts.Get("tools/memory/recall_empty_query.txt"), true
	}
	if utf8.RuneCountInString(query) > memoryText {
		query = string([]rune(query)[:memoryText])
	}
	items, err := g.memory.Recall(ctx, query, cmp.Or(args.Limit, memoryItems))
	switch {
	case err != nil:
		return texts.Get("tools/memory/recall_unavailable.txt"), true
	case len(items) == 0:
		return texts.Get("tools/memory/recall_none.txt"), false
	}
	lines := make([]string, len(items))
	for i, item := range items {
		// An item is one line, so that none can look like further items. One pass, so that a text with a mark of the template
		// in it stays as it is.
		line := strings.Join(strings.Fields(item.Text), " ")
		lines[i] = strings.NewReplacer("{{kind}}", item.Kind, "{{text}}", line, "{{ref}}", item.Ref).
			Replace(texts.Get("tools/memory/recall_item.txt"))
	}
	plural := "s"
	if len(items) == 1 {
		plural = ""
	}
	text = strings.NewReplacer("{{count}}", strconv.Itoa(len(items)), "{{plural}}", plural, "{{items}}", strings.Join(lines, "\n")).
		Replace(texts.Get("tools/memory/recall_header.txt"))
	if utf8.RuneCountInString(text) > memoryAnswer {
		text = string([]rune(text)[:memoryAnswer-1]) + "…"
	}
	return text, false
}

func (g *gateway) remember(ctx context.Context, raw []byte) (text string, failed bool) {
	var args struct {
		Text string `json:"text"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return err.Error(), true
	}
	item := strings.TrimSpace(args.Text)
	switch {
	case item == "":
		return texts.Get("tools/memory/remember_empty_text.txt"), true
	case utf8.RuneCountInString(item) > memoryText:
		return texts.Get("tools/memory/remember_too_long.txt"), true
	}
	id, into, err := g.memory.Remember(ctx, cmp.Or(args.Type, "fact"), item)
	if err != nil {
		return texts.Get("tools/memory/remember_unavailable.txt"), true
	}
	merged := ""
	if into != "" {
		merged = strings.ReplaceAll(texts.Get("tools/memory/remember_merged.txt"), "{{id}}", into)
	}
	return strings.NewReplacer("{{id}}", id, "{{merged}}", merged).Replace(texts.Get("tools/memory/remember_saved.txt")), false
}
