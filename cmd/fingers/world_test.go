package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/local"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/rpc"
)

// The world of the tests: a provider that answers from a list, over the real encoder, reader and model path, and an owner of
// tools that works on files of a test folder. No network and no other process.

func init() { version = "0.1.0" } // the version of the transcripts

// said is one answer of the provider.
type said struct {
	text   string
	calls  []saidCall
	stop   string // of the provider; empty: end_turn, or tool_use with calls
	usage  dialect.Usage
	status int // not 0: the call fails with it
	fault  string
}

type saidCall struct {
	id, name  string
	arguments string
}

// provider is the network: it gives its answers one after the other and keeps what it was sent.
type provider struct {
	mu      sync.Mutex
	answers []said
	sent    []string
	headers []http.Header
	hosts   []string
}

func (p *provider) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.sent)
	p.sent, p.headers, p.hosts = append(p.sent, string(body)), append(p.headers, r.Header.Clone()), append(p.hosts, r.URL.Host)
	if len(p.answers) == 0 {
		return nil, errors.New("the provider has no answer")
	}
	a := p.answers[min(n, len(p.answers)-1)] // the last one again: a failure stays one
	reply := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Request: r}
	text := a.stream()
	if a.status != 0 {
		reply.StatusCode, text = a.status, a.fault
		reply.Header.Set("Content-Type", "application/json")
	}
	reply.Body = io.NopCloser(strings.NewReader(text))
	return reply, nil
}

func (p *provider) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.sent...)
}

// stream is the answer as a provider of anthropic_messages writes it.
func (a said) stream() string {
	var b strings.Builder
	event := func(kind string, fields object) {
		fields["type"] = kind
		raw, err := json.Marshal(fields)
		if err != nil {
			panic(err)
		}
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", kind, raw)
	}
	event("message_start", object{"message": object{
		"id": "msg_1", "type": "message", "role": "assistant", "content": []any{}, "model": "claude-sonnet-4-5",
		"usage": object{
			"input_tokens": a.usage.Input, "cache_read_input_tokens": a.usage.CachedInput,
			"cache_creation_input_tokens": a.usage.CacheWrite, "output_tokens": 1,
		},
	}})
	index := 0
	block := func(start, delta object) {
		event("content_block_start", object{"index": index, "content_block": start})
		event("content_block_delta", object{"index": index, "delta": delta})
		event("content_block_stop", object{"index": index})
		index++
	}
	if a.text != "" {
		block(object{"type": "text", "text": ""}, object{"type": "text_delta", "text": a.text})
	}
	for _, c := range a.calls {
		block(object{"type": "tool_use", "id": c.id, "name": c.name, "input": object{}},
			object{"type": "input_json_delta", "partial_json": c.arguments})
	}
	stop := a.stop
	if stop == "" {
		if stop = "end_turn"; len(a.calls) > 0 {
			stop = "tool_use"
		}
	}
	event("message_delta", object{
		"delta": object{"stop_reason": stop, "stop_sequence": nil}, "usage": object{"output_tokens": a.usage.Output},
	})
	event("message_stop", object{})
	return b.String()
}

// workshop is the owner of the tools of a test. It has the seven tools, or those of a scenario.
type workshop struct {
	folder string
	defs   []port.ToolDef
	reads  map[string]bool // the tools that only read
	// does answers a call; nil: the files of folder.
	does func(call, tool string, arguments json.RawMessage) (text string, failed bool)

	mu  sync.Mutex
	ran []string // "<tool> <arguments>"
}

func newWorkshop(folder string) *workshop {
	w := &workshop{folder: folder, reads: map[string]bool{"read": true, "grep": true, "find": true, "ls": true}}
	c, err := local.NewToolGateway(nil).Catalogue(context.Background(), port.ManifestRef{})
	if err != nil {
		panic(err)
	}
	w.defs = c.Core
	return w
}

func (w *workshop) calls() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.ran...)
}

// Catalogue implements port.ToolGateway.
func (w *workshop) Catalogue(context.Context, port.ManifestRef) (port.ToolCatalogue, error) {
	c := port.ToolCatalogue{Core: w.defs, Limits: map[string]port.ToolLimit{}, Registry: sha256.Sum256([]byte("workshop"))}
	for _, d := range w.defs {
		c.Limits[d.Name] = port.ToolLimit{MaxResultBytes: 64 << 10, Timeout: time.Minute}
	}
	return c, nil
}

// Plan implements port.ToolGateway.
func (w *workshop) Plan(_ context.Context, _ port.RunContext, c port.ToolCall) (port.ToolPlan, error) {
	canonical, err := core.CanonicalJSON(c.Arguments)
	if err != nil {
		return port.ToolPlan{}, err
	}
	p := port.ToolPlan{
		Tool: c.Tool, Effect: core.EffectReads, Scope: core.ScopeInside, Canonical: canonical,
		Digest: core.DigestOf(c.Tool, canonical), Approval: port.ApprovalNone, MaxBytes: 64 << 10, Money: core.MoneyNo,
	}
	if !w.reads[c.Tool] {
		p.Effect, p.Target = core.EffectNotRepeatable, "workspace"
	}
	return p, nil
}

// Execute implements port.ToolGateway.
func (w *workshop) Execute(_ context.Context, _ port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	w.mu.Lock()
	w.ran = append(w.ran, p.Tool+" "+string(p.Canonical))
	w.mu.Unlock()
	does := w.does
	if does == nil {
		does = w.act
	}
	text, failed := does(fmt.Sprintf("c%d", key.Call), p.Tool, p.Canonical)
	r := port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte(text)}
	if failed {
		r.Status = port.ToolError
	}
	return r, nil
}

// CloseKey implements port.ToolGateway.
func (w *workshop) CloseKey(context.Context, port.RunContext, string, core.ToolKey) (port.CloseOutcome, error) {
	return port.CloseOutcome{State: port.CloseUnknown}, nil
}

func (w *workshop) act(_, tool string, raw json.RawMessage) (text string, failed bool) {
	var args struct {
		Path, Content string
		Edits         []struct{ OldText, NewText string }
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return err.Error(), true
	}
	path := filepath.Join(w.folder, args.Path)
	var err error
	switch tool {
	case "bash":
		return "Tests: 12 passed", false
	case "read":
		var content []byte
		content, err = os.ReadFile(path)
		text = string(content)
	case "write":
		err, text = os.WriteFile(path, []byte(args.Content), 0o600), "Wrote "+args.Path
	case "edit":
		var content []byte
		if content, err = os.ReadFile(path); err == nil {
			for _, e := range args.Edits {
				content = bytes.Replace(content, []byte(e.OldText), []byte(e.NewText), 1)
			}
			err = os.WriteFile(path, content, 0o600)
		}
		text = "Edited " + args.Path
	default:
		text = "done"
	}
	if err != nil {
		return err.Error(), true
	}
	return text, false
}

// noBox is the sandbox of tools that need none: a call of it is a fault of the test.
type noBox struct{}

func (noBox) Bind(_ context.Context, rc port.RunContext, _ string) (port.SandboxRef, error) {
	return port.SandboxRef{Org: rc.Org, Run: rc.Run, ID: "none"}, nil
}

func (noBox) Find(context.Context, port.RunContext) (port.SandboxState, error) {
	return port.SandboxState{}, nil
}

func (noBox) Exec(context.Context, port.SandboxRef, core.ToolKey, port.ToolPlan) (port.ToolResult, error) {
	return port.ToolResult{}, errors.New("no tool of the test needs a sandbox")
}

func (noBox) Save(context.Context, port.SandboxRef, bool) (string, error)              { return "", nil }
func (noBox) SetFlags(context.Context, port.SandboxRef, bool, []string) error          { return nil }
func (noBox) Release(context.Context, port.SandboxRef) (sandboxSeconds int32, _ error) { return 0, nil }

// partsOf puts the provider and the workshop in the place of the network and the tool host.
func partsOf(p *provider, w *workshop) parts {
	return parts{
		models: func(conns map[string]local.Connection) port.ModelStepper { return local.NewModelStepperOver(conns, p) },
		tools: func(_, _ string) (func() (port.ToolGateway, port.SandboxBroker), func() error, error) {
			return func() (port.ToolGateway, port.SandboxBroker) { return w, noBox{} }, func() error { return nil }, nil
		},
	}
}

// settingsOf has the model of the transcripts with its prices. The key of the command line stands in FINGERS_TEST_KEY.
func settingsOf(folder string) *config {
	return &config{
		ToolHost: "unused", WorkDir: folder, Env: "test",
		Models: []model{{
			Provider: "anthropic", ID: "claude-sonnet-4-5", Name: "Claude Sonnet 4.5", Family: dialect.AnthropicMessages,
			BaseURL: "https://models.example.com", KeyEnv: "FINGERS_TEST_KEY", Window: 200_000, MaxOutput: 8192,
			Cost: rpc.Cost{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75},
		}},
	}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	raw, err := encode(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// syncText is a writer that can be read at any time.
type syncText struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (b *syncText) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *syncText) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}
