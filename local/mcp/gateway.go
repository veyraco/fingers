package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/tools/hostresult"
)

// The bounds of a result, as those of the tools of this machine.
const (
	maxResult   = 50 << 10
	maxLines    = 2000
	maxPictures = 20
	notesRoom   = 4 << 10
)

// gateway offers the tools of the servers beside those of next, to one run. It is the owner of their keys: a call runs
// once per key, as long as the gateway lives.
type gateway struct {
	port.ToolGateway
	s *Servers

	mu   sync.Mutex
	rows map[core.ToolKey]*row
}

// row is one key. A row without done is a key that was closed before a call came.
type row struct {
	digest core.Digest
	done   chan struct{}
	result port.ToolResult
	err    error
}

// Gateway returns next with the tools of the servers. A run has one and keeps it.
func (s *Servers) Gateway(next port.ToolGateway) port.ToolGateway {
	return &gateway{ToolGateway: next, s: s, rows: map[core.ToolKey]*row{}}
}

// Catalogue implements port.ToolGateway.
func (g *gateway) Catalogue(ctx context.Context, m port.ManifestRef) (port.ToolCatalogue, error) {
	c, err := g.ToolGateway.Catalogue(ctx, m)
	if err != nil || len(g.s.defs) == 0 {
		return c, err
	}
	c.Core = append(slices.Clone(c.Core), g.s.defs...)
	limits := maps.Clone(c.Limits)
	if limits == nil {
		limits = map[string]port.ToolLimit{}
	}
	for _, d := range g.s.defs {
		// The gateway ends a call itself, before the engine would.
		limits[d.Name] = port.ToolLimit{MaxResultBytes: maxResult + notesRoom, Timeout: g.s.options.callTime + 5*time.Second}
	}
	c.Limits, c.Registry = limits, g.s.digest(c.Registry)
	return c, nil
}

// Plan implements port.ToolGateway. Every call of a server is a change outside that nobody repeats, whatever the server
// says about its tool, so whoever drives the run is asked as for any change.
func (g *gateway) Plan(ctx context.Context, rc port.RunContext, call port.ToolCall) (port.ToolPlan, error) {
	owner, ok := g.s.owners[call.Tool]
	if !ok {
		return g.ToolGateway.Plan(ctx, rc, call)
	}
	canonical, err := core.CanonicalJSON(call.Arguments)
	if err != nil {
		return port.ToolPlan{}, err
	}
	return port.ToolPlan{
		Tool: call.Tool, Effect: core.EffectNotRepeatable, Scope: core.ScopeOutside, Target: owner.server.name,
		Canonical: canonical, Digest: core.DigestOf(call.Tool, canonical), Approval: port.ApprovalNone,
		MaxBytes: maxResult + notesRoom,
	}, nil
}

// Execute implements port.ToolGateway.
func (g *gateway) Execute(ctx context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	owner, ok := g.s.owners[p.Tool]
	if !ok {
		return g.ToolGateway.Execute(ctx, rc, p, key)
	}
	if key.Org != rc.Org || key.Run != rc.Run || p.Digest != core.DigestOf(p.Tool, p.Canonical) {
		return port.ToolResult{}, errors.New("mcp: this is not a planned call of the run")
	}
	g.mu.Lock()
	first, known := g.rows[key]
	if !known {
		first = &row{digest: p.Digest, done: make(chan struct{})}
		g.rows[key] = first
	}
	g.mu.Unlock()
	switch {
	case !known:
		first.result, first.err = g.s.run(ctx, owner, p.Canonical)
		close(first.done)
		return first.result, first.err
	case first.done == nil:
		return port.ToolResult{Status: port.ToolKeyClosed, Label: port.LabelInside}, nil
	case first.digest != p.Digest:
		return port.ToolResult{Status: port.ToolDigestMismatch, Label: port.LabelInside}, nil
	}
	select {
	case <-first.done:
	case <-ctx.Done():
		return port.ToolResult{}, ctx.Err()
	}
	again := first.result
	if again.Status == port.ToolOK {
		again.Status = port.ToolReplayed
	}
	return again, first.err
}

// CloseKey implements port.ToolGateway.
func (g *gateway) CloseKey(ctx context.Context, rc port.RunContext, tool string, key core.ToolKey) (port.CloseOutcome, error) {
	if _, ok := g.s.owners[tool]; !ok {
		return g.ToolGateway.CloseKey(ctx, rc, tool, key)
	}
	g.mu.Lock()
	first, known := g.rows[key]
	if !known {
		g.rows[key] = &row{}
	}
	g.mu.Unlock()
	if !known || first.done == nil {
		return port.CloseOutcome{State: port.CloseRefused}, nil
	}
	select {
	case <-first.done:
	case <-ctx.Done():
		return port.CloseOutcome{}, ctx.Err()
	}
	if first.err != nil || !first.result.Status.Answered() {
		return port.CloseOutcome{State: port.CloseUnknown}, nil
	}
	return port.CloseOutcome{State: port.CloseDone, Result: first.result}, nil
}

// run runs one call. An error means that the run ended while the call waited.
func (s *Servers) run(ctx context.Context, tool remote, arguments []byte) (port.ToolResult, error) {
	bounded, cancel := context.WithTimeout(ctx, s.options.callTime)
	defer cancel()
	raw, err := tool.server.call(bounded, "tools/call", map[string]any{"name": tool.name, "arguments": json.RawMessage(arguments)})
	// A failed call is a result that the model gets, and the run goes on. A result of an unknown outcome would stop the
	// whole run, for a change that nobody repeats.
	failed := func(why string) (port.ToolResult, error) {
		text := "The tool server " + tool.server.name + ": " + s.clean(why, maxDescription)
		return port.ToolResult{Status: port.ToolError, Label: port.LabelOutsideContent, Body: []byte(text)}, nil
	}
	unknown := func(err error) (port.ToolResult, error) {
		return failed(err.Error() + ". It is not known whether the call was done. Do not simply repeat it: " +
			"first find out what it did.")
	}
	var refused refusal
	switch {
	case ctx.Err() != nil:
		return port.ToolResult{}, ctx.Err()
	case errors.As(err, &refused):
		return failed(refused.message)
	case errors.Is(err, errNotSent):
		return failed(err.Error() + "; the call was not sent")
	case err != nil:
		return unknown(err)
	}
	answer, err := s.read(raw)
	if err != nil {
		return unknown(err)
	}
	return answer.ToolResult(maxResult + notesRoom)
}

// read makes of the result of tools/call an answer in the form of the tool host, so that the rest goes one way for both.
func (s *Servers) read(raw json.RawMessage) (hostresult.Answer, error) {
	var said struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			URI      string `json:"uri"`
			Resource struct {
				Text string `json:"text"`
			} `json:"resource"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		Failed     bool            `json:"isError"`
	}
	out := hostresult.Answer{Status: "ok"}
	if err := json.Unmarshal(raw, &said); err != nil {
		return out, errors.New("its answer cannot be read")
	}
	if said.Failed {
		out.Status = "error"
	}
	var texts, notes []string
	for _, part := range said.Content {
		switch part.Type {
		case "text":
			texts = append(texts, part.Text)
		case "resource_link":
			texts = append(texts, "[Link: "+part.URI+"]")
		case "resource":
			if part.Resource.Text != "" {
				texts = append(texts, part.Resource.Text)
			} else {
				notes = append(notes, "[A resource without text was left out.]")
			}
		case "image":
			data, err := base64.StdEncoding.DecodeString(part.Data)
			if err == nil && len(out.Images) == maxPictures {
				err = fmt.Errorf("one result takes at most %d pictures", maxPictures)
			}
			kind := ""
			if err == nil && s.options.Picture != nil {
				kind, err = s.options.Picture(data) // the type of the server counts for nothing
			}
			if err != nil || kind == "" {
				why := "its kind cannot be told"
				if err != nil {
					why = s.clean(err.Error(), 200)
				}
				notes = append(notes, "[A picture was left out: "+why+"]")
				continue
			}
			out.Images = append(out.Images, struct {
				MediaType string `json:"mediaType"`
				Data      []byte `json:"data"`
			}{kind, data})
		default:
			notes = append(notes, "[A part that is no text and no picture was left out.]")
		}
	}
	if len(texts) == 0 && len(said.Structured) > 0 {
		texts = append(texts, string(said.Structured))
	}
	// The keys go before the text is cut, so that a cut leaves no half of one.
	text := s.hide(strings.ToValidUTF8(strings.Join(texts, "\n"), ""))
	short := cut(text, maxResult)
	if lines := strings.SplitAfterN(short, "\n", maxLines+1); len(lines) > maxLines {
		short = strings.Join(lines[:maxLines], "")
	}
	if short != text {
		out.Truncated = true
		notes = append([]string{fmt.Sprintf("[Cut: the result was longer than %d KiB or %d lines.]", maxResult>>10, maxLines)}, notes...)
	}
	if len(notes) > 10 {
		notes = notes[:10]
	}
	if short != "" {
		notes = append([]string{short}, notes...)
	}
	out.Text = strings.Join(notes, "\n")
	return out, nil
}
