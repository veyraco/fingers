package main

import (
	"bytes"
	"cmp"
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
	"testing/iotest"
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
	silent bool   // nothing comes until the caller gives up
	broken bool   // the connection breaks after the text; the provider told the use of the input before it
	bare   bool   // the connection breaks behind the head: nothing of the body comes
	raw    string // not empty: the stream as it is, in place of text and calls
	stuck  bool   // after the text nothing comes until the caller gives up; the provider told the use of the input before it
}

// untilGone is the rest of an answer that never comes: it ends when the caller gives up.
type untilGone struct{ ctx context.Context }

func (r untilGone) Read([]byte) (int, error) {
	<-r.ctx.Done()
	return 0, r.ctx.Err()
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
	a, ok := p.next(r, string(body))
	if !ok {
		return nil, errors.New("the provider has no answer")
	}
	if a.silent {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	reply := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Request: r}
	text := cmp.Or(a.raw, a.stream())
	if a.status != 0 {
		reply.StatusCode, text = a.status, a.fault
		reply.Header.Set("Content-Type", "application/json")
	}
	reply.Body = io.NopCloser(strings.NewReader(text))
	if a.broken {
		reply.Body = io.NopCloser(io.MultiReader(strings.NewReader(text), iotest.ErrReader(io.ErrUnexpectedEOF)))
	}
	if a.bare {
		reply.Body = io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))
	}
	if a.stuck {
		reply.Body = io.NopCloser(io.MultiReader(strings.NewReader(text), untilGone{r.Context()}))
	}
	return reply, nil
}

// next keeps a request and returns its answer: the last one again when there are no more, so a failure stays one.
func (p *provider) next(r *http.Request, body string) (a said, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.sent)
	p.sent, p.headers, p.hosts = append(p.sent, body), append(p.headers, r.Header.Clone()), append(p.hosts, r.URL.Host)
	if len(p.answers) == 0 {
		return said{}, false
	}
	return p.answers[min(n, len(p.answers)-1)], true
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
	if a.broken || a.stuck {
		return b.String()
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
	// ends names the calls, as c1, whose result asks the run to end.
	ends map[string]bool
	// details is the data beside the text of every result.
	details string
	// shows is the content of every result in place of its text, for a result with a picture; nil: the text.
	shows []dialect.ContentPart

	mu  sync.Mutex
	ran []string // "<tool> <arguments>"
	// protected are the paths that the tools were told to leave alone.
	protected []string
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
	call := fmt.Sprintf("c%d", key.Call)
	text, failed := does(call, p.Tool, p.Canonical)
	r := port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte(text), EndRun: w.ends[call]}
	if w.details != "" {
		r.Details = []byte(w.details)
	}
	if w.shows != nil {
		r.Body, r.Content = nil, w.shows
	}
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

func (noBox) Bind(_ context.Context, rc port.RunContext, _ string, _ bool) (port.SandboxRef, error) {
	return port.SandboxRef{Org: rc.Org, Run: rc.Run, ID: "none"}, nil
}

func (noBox) Find(context.Context, port.RunContext) (port.SandboxState, error) {
	return port.SandboxState{}, nil
}

func (noBox) Exec(context.Context, port.SandboxRef, core.ToolKey, port.ToolPlan) (port.ToolResult, error) {
	return port.ToolResult{}, errors.New("no tool of the test needs a sandbox")
}

func (noBox) Save(context.Context, port.SandboxRef, bool, uint64) (string, error)      { return "", nil }
func (noBox) SetFlags(context.Context, port.SandboxRef, bool, []string) error          { return nil }
func (noBox) Release(context.Context, port.SandboxRef) (sandboxSeconds int32, _ error) { return 0, nil }

// bubbleRuntime is the Runtime of a bubble of synctest. The steady clock of the real one is that of the machine, which a
// bubble does not replace: the engine would sleep on one clock and measure on the other.
type bubbleRuntime struct {
	core.Runtime
	began time.Time
}

// Steady implements core.Clock.
func (r bubbleRuntime) Steady() time.Duration { return time.Second + time.Since(r.began) }

// Sleep implements core.Runtime.
func (bubbleRuntime) Sleep(d time.Duration) { time.Sleep(d) }

// After implements core.Runtime.
func (bubbleRuntime) After(d time.Duration, fn func()) (cancel func() bool) {
	return time.AfterFunc(d, fn).Stop
}

// NewQueue implements core.Runtime.
func (bubbleRuntime) NewQueue(capacity int) core.Queue {
	return bubbleQueue(make(chan any, max(capacity, 1)))
}

type bubbleQueue chan any

// Put implements core.Queue.
func (q bubbleQueue) Put(v any) bool {
	select {
	case q <- v:
		return true
	default:
		return false
	}
}

// Take implements core.Queue.
func (q bubbleQueue) Take(timeout time.Duration) (any, bool) {
	if timeout < 0 {
		return <-q, true
	}
	select { // a value that is there wins against a time that is over
	case v := <-q:
		return v, true
	default:
	}
	over := time.NewTimer(timeout)
	defer over.Stop()
	select {
	case v := <-q:
		return v, true
	case <-over.C:
		return nil, false
	}
}

// Len implements core.Queue.
func (q bubbleQueue) Len() int { return len(q) }

// settle lets what a job leaves behind end before the bubble does: its loops look at the clock four times a second. It is called
// first in a bubble, so that it is the last cleanup.
func settle(t *testing.T) { t.Cleanup(func() { time.Sleep(time.Minute) }) }

// partsOf puts the provider and the workshop in the place of the network and the tool host.
func partsOf(p *provider, w *workshop) parts {
	return parts{
		runtime: func() core.Runtime { return bubbleRuntime{core.NewRuntime(), time.Now()} },
		models:  func(conns map[string]local.Connection) port.ModelStepper { return local.NewModelStepperOver(conns, p) },
		tools: func(_, _ string, protected ...string) (func() (port.ToolGateway, port.SandboxBroker), func() error, error) {
			w.protected = protected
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
