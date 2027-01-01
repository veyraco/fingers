package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/rpc"
)

// at returns a member deep inside a value, by its path; it is nil when there is none.
func at(v any, path string) any {
	for name := range strings.SplitSeq(path, ".") {
		switch in := v.(type) {
		case object:
			v = in[name]
		case []any:
			var i int
			if _, err := fmt.Sscan(name, &i); err != nil || i >= len(in) {
				return nil
			}
			v = in[i]
		default:
			return nil
		}
	}
	return v
}

// caller leads one rpc.Serve with the Host of this program, in a bubble of synctest: a second of waiting takes no time.
type caller struct {
	t    *testing.T
	root string // a new folder, with the workspace and the folder for checkpoints in it
	in   *io.PipeWriter
	log  *syncText
	done chan error

	mu   sync.Mutex
	outs []object
}

func (c *caller) workspace() string   { return filepath.Join(c.root, "workspace") }
func (c *caller) checkpoints() string { return filepath.Join(c.root, "run", "checkpoints") }

// lead makes the folders and starts Serve with the host that build returns.
func lead(t *testing.T, build func(c *caller) *host) *caller {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &caller{t: t, root: root, log: &syncText{}, done: make(chan error, 1)}
	for _, dir := range []string{c.workspace(), c.checkpoints()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h := build(c)
	h.errs = c.log
	in, toServe := io.Pipe()
	fromServe, out := io.Pipe()
	c.in = toServe
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(func() { // a test that gave up leaves nothing waiting in the bubble
		stop()
		_ = toServe.Close()
	})
	go func() {
		err := rpc.Serve(ctx, in, out, h)
		_ = out.Close()
		c.done <- err
	}()
	go func() {
		lines := bufio.NewReader(fromServe)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			var record object
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				record = object{"type": "no JSON: " + line}
			}
			c.mu.Lock()
			c.outs = append(c.outs, record)
			c.mu.Unlock()
		}
	}()
	return c
}

func (c *caller) send(record object) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, jsonOf(c.t, record)+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

// records returns every record so far, or those of the given types.
func (c *caller) records(types ...string) []object {
	synctest.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []object
	for _, record := range c.outs {
		if len(types) == 0 || slices.Contains(types, record["type"].(string)) {
			out = append(out, record)
		}
	}
	return out
}

// until waits for a record that came n times. key is a type, or "response <id>".
func (c *caller) until(key string, n int) object {
	c.t.Helper()
	for range 3000 {
		seen := 0
		for _, record := range c.records() {
			if keyOf(record) == key {
				if seen++; seen == n {
					return record
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	var order []string
	for _, record := range c.records() {
		order = append(order, keyOf(record))
	}
	c.t.Fatalf("%s did not come %d times, only\n%v\nand the log\n%s", key, n, order, c.log)
	return nil
}

// end ends the input and waits for the end of Serve.
func (c *caller) end() {
	c.t.Helper()
	_ = c.in.Close()
	if err := <-c.done; err != nil {
		c.t.Errorf("Serve returned %v", err)
	}
}

func keyOf(record object) string {
	if record["type"] == "response" {
		return fmt.Sprintf("response %v", record["id"])
	}
	return record["type"].(string)
}

// line is one line of a transcript.
type line struct {
	Dir    string
	Record object
	text   string
}

func transcript(t *testing.T, name string) (lines []line) {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("../../conformance/rpc", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for text := range strings.Lines(string(text)) {
		l := line{text: text}
		if err := json.Unmarshal([]byte(text), &l); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, l)
	}
	return lines
}

// ours is a tool name of a transcript as Fingers writes it: a tool of a server has mcp__ in front.
func ours(name string) string {
	if strings.Contains(name, "__") {
		return "mcp__" + name
	}
	return name
}

// saidIn returns the answer of the model that a record of a transcript shows.
func saidIn(t *testing.T, l line) said {
	t.Helper()
	var r struct {
		Record struct {
			Message struct {
				Content []struct {
					Type, Text, ID, Name string
					Arguments            json.RawMessage
				}
				Usage struct{ Input, Output, CacheRead, CacheWrite uint64 }
				Stop  string `json:"stopReason"`
			}
		}
	}
	if err := json.Unmarshal([]byte(l.text), &r); err != nil {
		t.Fatal(err)
	}
	m := r.Record.Message
	if m.Stop == "error" {
		return said{status: 529, fault: `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`}
	}
	a := said{usage: dialect.Usage{
		Input: m.Usage.Input, Output: m.Usage.Output, CachedInput: m.Usage.CacheRead, CacheWrite: m.Usage.CacheWrite,
	}}
	for _, part := range m.Content {
		if part.Type == "text" {
			a.text += part.Text
		} else {
			a.calls = append(a.calls, saidCall{part.ID, ours(part.Name), string(part.Arguments)})
		}
	}
	return a
}

// held holds the engine after one end of a turn until the message of the caller was taken. The engine of the test is faster
// than any caller, and the transcript has a message that comes between two turns.
type held struct {
	door
	turns   int // how many ends of a turn go by before the one that waits
	release chan struct{}
}

func (h *held) Emit(e rpc.Event) {
	h.door.Emit(e)
	if e.Type != "turn_end" {
		return
	}
	if h.turns == 0 {
		<-h.release
	}
	h.turns--
}

// replayed is a replay that is over.
type replayed struct {
	*caller
	lines    []line
	provider *provider
	tools    *workshop
}

// refusedAfterLimit changes the transcript of a reached limit where Fingers differs from it on purpose
// (docs/notes/proposal-FX-171-1.md): no tool call runs after the limit, also not those of the answer that reached it.
func refusedAfterLimit(lines []line) {
	for _, l := range lines {
		if l.Dir == "out" && l.Record["type"] == "tool_execution_end" {
			l.Record["isError"] = true
			l.Record["result"] = object{"content": []any{object{"type": "text", "text": "Denied: the run was stopped"}}}
		}
	}
}

// replay plays the caller of a transcript against rpc.Serve with the Host of this program. The provider gives the answers of
// the transcript; the engine, the compaction, the model path and the session are the real ones.
func replay(t *testing.T, name string, files map[string]string) *replayed {
	t.Helper()
	r := &replayed{lines: transcript(t, name), provider: &provider{}}
	if name == "limit-max-cost" {
		refusedAfterLimit(r.lines)
	}
	turns, holdAt := 0, -1
	for _, l := range r.lines {
		switch kind := l.Record["type"]; {
		case l.Dir == "in" && kind == "steer":
			holdAt = turns - 1
		case l.Dir == "out" && kind == "turn_end":
			turns++
		case l.Dir == "out" && kind == "message_end" && at(l.Record, "message.role") == "assistant":
			r.provider.answers = append(r.provider.answers, saidIn(t, l))
		case l.Dir == "out" && kind == "compaction_end": // the summary is a model call too, and no message shows it
			input, _ := at(l.Record, "result.usage.input").(float64)
			output, _ := at(l.Record, "result.usage.output").(float64)
			r.provider.answers = append(r.provider.answers,
				said{text: "SUMMARY.", usage: dialect.Usage{Input: uint64(input), Output: uint64(output)}})
		}
	}
	release := make(chan struct{})
	r.caller = lead(t, func(c *caller) *host {
		r.tools = newWorkshop(c.workspace())
		// This program has no client for tool servers, so the one tool of a server comes from the workshop.
		r.tools.defs = append(slices.Clip(r.tools.defs), port.ToolDef{
			Name: "mcp__github__create_pull_request", Description: "Opens a pull request.", Schema: []byte(`{"type":"object"}`),
		})
		h := &host{set: settingsOf(c.workspace()), parts: partsOf(r.provider, r.tools)}
		h.set.Models[0].Images = name == "limit-picture"
		if name == "compaction" { // the model of the second message has a low threshold and prices of its own
			short := h.set.Models[0]
			short.ID, short.CompactAt, short.Cost = "claude-haiku-4-5", 500, rpc.Cost{Input: 1, Output: 5}
			h.set.Models = append(h.set.Models, short)
		}
		if holdAt >= 0 {
			h.door = func(l *rpc.Link) door { return &held{l, holdAt, release} }
		}
		return h
	})
	c := r.caller
	for path, text := range files {
		path = filepath.Join(c.workspace(), path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	folders := strings.NewReplacer(`"/workspace"`, jsonOf(t, c.workspace()),
		`"/run/veyra/checkpoints`, `"`+c.checkpoints(), `"/run/veyra"`, jsonOf(t, filepath.Dir(c.checkpoints())))
	after, times, approvals := "", map[string]int{}, 0
	for _, l := range r.lines {
		if l.Dir == "out" {
			if l.Record["type"] != "message_update" {
				after = keyOf(l.Record)
				times[after]++
			}
			continue
		}
		c.until(after, times[after])
		var record object
		if err := json.Unmarshal([]byte(folders.Replace(jsonOf(t, l.Record))), &record); err != nil {
			t.Fatal(err)
		}
		delete(record, "mcp_servers")
		switch record["type"] {
		case "approval_response":
			approvals++
			record["id"] = c.until("approval_request", approvals)["id"]
		case "checkpoint_import":
			record["sha256"] = c.until("checkpoint_created", 1)["sha256"]
		}
		c.send(record)
		if record["type"] == "steer" {
			c.until(fmt.Sprintf("response %v", record["id"]), 1)
			close(release)
		}
	}
	c.until(after, times[after])
	c.end()
	r.compare(t)
	return r
}

// compare holds what Serve wrote against the transcript, by the rules of conformance/rpc/README.md.
func (r *replayed) compare(t *testing.T) {
	t.Helper()
	order := func(records []object) (out []string) {
		for _, record := range records {
			kind, role := record["type"].(string), at(record, "message.role")
			switch {
			case kind == "response" || kind == "message_update" || kind == "tool_execution_update":
			case strings.HasPrefix(kind, "message_") && (role == "system" || role == "toolResult"):
			default:
				out = append(out, kind)
			}
		}
		return out
	}
	var want []object
	for _, l := range r.lines {
		if l.Dir == "out" {
			want = append(want, l.Record)
		}
	}
	got := r.records()
	if g, w := order(got), order(want); !slices.Equal(g, w) {
		t.Errorf("the records come in the order\n%v\nwant\n%v", g, w)
	}
	for _, capability := range at(got[0], "capabilities").([]any) {
		if capability == "mcp" || capability == "browser" {
			t.Errorf("hello announces %s, which this program cannot do", capability)
		}
	}
	seq := 0.0
	for _, record := range got {
		if record["type"] != "response" {
			if seq++; record["seq"] != seq {
				t.Fatalf("a %v has the number %v, want %v", record["type"], record["seq"], seq)
			}
		}
	}
	only := func(records []object, kind string) (out []object) {
		for _, record := range records {
			if record["type"] == kind {
				out = append(out, record)
			}
		}
		return out
	}
	for _, w := range only(want, "response") {
		g := r.until(keyOf(w), 1)
		if g["command"] != w["command"] || g["success"] != w["success"] {
			t.Errorf("the answer to %v is %s", w["id"], jsonOf(t, g))
		}
		if slices.Contains([]any{"credentials", "prompt", "steer"}, w["command"]) && !reflect.DeepEqual(g["data"], w["data"]) {
			t.Errorf("the answer to %v is %s", w["id"], jsonOf(t, g))
		}
	}
	equal := func(kind string, members ...string) {
		t.Helper()
		g, w := only(got, kind), only(want, kind)
		if len(g) != len(w) {
			t.Errorf("there are %d records %s, want %d", len(g), kind, len(w))
			return
		}
		for i := range w {
			for _, member := range members {
				if g, w := at(g[i], member), at(w[i], member); !same(g, w) {
					t.Errorf("%s of %s %d is %v, want %v", member, kind, i+1, g, w)
				}
			}
		}
	}
	for _, record := range only(want, "tool_execution_end") {
		record["toolName"] = ours(record["toolName"].(string))
	}
	equal("tool_execution_end", "toolCallId", "toolName", "isError")
	for i, w := range only(want, "tool_execution_end") {
		const text = "result.content.0.text"
		if g := only(got, "tool_execution_end"); w["isError"] == true && i < len(g) && at(g[i], text) != at(w, text) {
			t.Errorf("the model reads %q, want %q", at(g[i], text), at(w, text))
		}
	}
	for _, record := range only(want, "approval_request") { // this program has no servers, so it does not know the one of the tool
		if server, _ := at(record, "tool.server").(string); server != "builtin" {
			record["summary"] = strings.Replace(record["summary"].(string), server+": ", "(unknown): mcp__"+server+"__", 1)
		}
	}
	equal("approval_request", "tool_call_id", "kind", "summary")
	equal("approval_resolved", "decision")
	equal("file_changed", "path", "change", "additions", "deletions", "tool_call_id")
	equal("usage", "provider", "model", "turn", "cost_source", "cumulative")
	equal("notice", "level", "code")
	equal("agent_settled", "aborted")
	equal("result", "agent_id", "status", "stop_reason", "text", "turns", "failure.code", "usage")

	// The credential went to the provider and nowhere else.
	text := jsonOf(t, got) + r.log.String() + strings.Join(r.provider.requests(), "")
	err := filepath.WalkDir(r.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		text += string(content)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	secret := ""
	for _, l := range r.lines {
		if l.Record["type"] == "credentials" {
			secret = l.Record["credential"].(string)
		}
	}
	if secret == "" || strings.Contains(text, secret) {
		t.Error("the credential got out, or the transcript has none")
	}
	for i, h := range r.provider.headers {
		if h.Get("X-Api-Key") != secret || r.provider.hosts[i] != "model-proxy.example.com" {
			t.Errorf("request %d went to %s without the credential of the caller", i+1, r.provider.hosts[i])
		}
	}
}

// same compares two values; numbers may differ by 1e-9, because the costs are sums.
func same(a, b any) bool {
	switch b := b.(type) {
	case float64:
		a, ok := a.(float64)
		return ok && math.Abs(a-b) < 1e-9
	case object:
		a, ok := a.(object)
		if !ok || len(a) != len(b) {
			return false
		}
		for name := range b {
			if !same(a[name], b[name]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}

const route = "src/server/routes/auth.ts"

// TestReplay: the transcripts of the protocol, with the real engine.
func TestReplay(t *testing.T) {
	limited := "export const auth = Router().use(rateLimit());\n"
	for _, c := range []struct {
		name  string
		files map[string]string
		check func(t *testing.T, r *replayed)
	}{
		{"managed-run", map[string]string{route: "export const auth = Router();\n"}, func(t *testing.T, r *replayed) {
			if text, err := os.ReadFile(filepath.Join(r.workspace(), route)); err != nil || string(text) != limited {
				t.Errorf("the route is %q, %v", text, err)
			}
			const steer = "Reuse the existing rate-limit middleware."
			if sent := r.provider.requests(); strings.Contains(sent[0], steer) || !strings.Contains(sent[1], steer) {
				t.Error("the steering message is not in the second model call")
			}
		}},
		{"approval", nil, func(t *testing.T, r *replayed) {
			if ran := r.tools.calls(); len(ran) != 1 || !strings.HasPrefix(ran[0], "bash ") {
				t.Errorf("these calls ran: %v", ran)
			}
		}},
		{"approval-rules", map[string]string{route: limited}, func(t *testing.T, r *replayed) {
			if text, err := os.ReadFile(filepath.Join(r.workspace(), route)); err != nil || string(text) != limited {
				t.Errorf("the refused edit left %q, %v", text, err)
			}
		}},
		{"checkpoint-fork", nil, func(t *testing.T, r *replayed) {
			if sent := r.provider.requests(); !strings.Contains(sent[1], "Plan: 1. schema 2. backfill 3. switch.") {
				t.Error("the fork does not carry the conversation on")
			}
		}},
		{"limit-max-cost", map[string]string{"src/billing/index.ts": "export {};\n"}, func(t *testing.T, r *replayed) {
			if n := len(r.provider.requests()); n != 1 {
				t.Errorf("%d model calls went out, want 1", n)
			}
		}},
		{"limit-picture", map[string]string{"src/billing/index.ts": "export {};\n"}, func(t *testing.T, r *replayed) {
			var data string
			for _, l := range r.lines {
				if l.Dir == "in" && l.Record["type"] == "prompt" {
					data = at(l.Record, "images.0.data").(string)
				}
			}
			if sent := r.provider.requests(); len(sent) != 1 || data == "" || !strings.Contains(sent[0], data) {
				t.Errorf("the picture is not in the one model call: %d calls", len(sent))
			}
		}},
		{"compaction", nil, func(t *testing.T, r *replayed) {
			var want object
			for _, l := range r.lines {
				if l.Dir == "out" && l.Record["type"] == "compaction_end" {
					want = l.Record
				}
			}
			got := r.until("compaction_end", 1)
			for _, member := range []string{"result.provider", "result.model", "result.usage"} {
				if w := at(want, member); w == nil || !same(at(got, member), w) {
					t.Errorf("%s of the compaction is %v, want %v", member, at(got, member), w)
				}
			}
			if n := len(r.provider.requests()); n != 3 {
				t.Errorf("%d model calls went out, want two answers and the summary", n)
			}
		}},
		{"model-error", nil, func(t *testing.T, r *replayed) {
			if n := len(r.provider.requests()); n != maxTries {
				t.Errorf("%d model calls went out, want %d", n, maxTries)
			}
		}},
		{"memory-telemetry-relay", nil, func(t *testing.T, r *replayed) {
			if !strings.Contains(r.provider.requests()[0], "checkout tests need STRIPE_FAKE=1") {
				t.Error("the memory is not in the model call")
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				settle(t)
				c.check(t, replay(t, c.name, c.files))
			})
		})
	}
}

// TestNetworkList: credentials whose address is not on the list of the caller are refused, and nothing goes out.
func TestNetworkList(t *testing.T) {
	bubble(t, "another host", func(t *testing.T) {
		p := &provider{answers: []said{{text: "Yes."}}}
		c := lead(t, func(c *caller) *host {
			return &host{set: settingsOf(c.workspace()), parts: partsOf(p, newWorkshop(c.workspace()))}
		})
		c.until("hello", 1)
		c.send(object{
			"id": "cmd-1", "type": "configure", "run_id": "run_1", "workspace": object{"root": c.workspace()},
			"model":   object{"provider": "anthropic", "model_id": "claude-sonnet-4-5", "thinking_level": "medium"},
			"network": object{"mode": "allow_list", "hosts": []string{"other.example.com"}},
			"tools":   object{"approval": "never"}, "memory": object{"mode": "off"}, "telemetry": object{"mode": "off"},
			"checkpoints": object{"dir": c.checkpoints()},
		})
		if r := c.until("response cmd-1", 1); r["success"] != true {
			t.Fatalf("configure was refused: %v", r)
		}
		c.send(object{
			"id": "cmd-2", "type": "credentials", "provider": "anthropic", "base_url": "https://models.example.com",
			"credential_kind": "api_key", "credential": "test-credential-1",
		})
		if r := c.until("response cmd-2", 1); r["success"] != false || !strings.Contains(jsonOf(t, r), "configure.network does not allow") {
			t.Errorf("the credentials were taken: %v", r)
		}
		c.send(object{"id": "cmd-3", "type": "prompt", "message": "Hello."})
		if r := c.until("response cmd-3", 1); r["success"] != false {
			t.Errorf("a run began without credentials: %v", r)
			c.until("agent_settled", 1)
		}
		c.end()
		if sent := p.requests(); len(sent) != 0 {
			t.Errorf("%d requests went out", len(sent))
		}
	})
}
