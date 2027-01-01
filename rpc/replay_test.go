package rpc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
)

// line is one line of a transcript.
type line struct {
	Dir    string
	Record object
	text   string
}

// arguments returns the arguments of the parts of a message as they were written, because their order counts: it is
// that of the model.
func (l line) arguments(t *testing.T) []json.RawMessage {
	t.Helper()
	var written struct {
		Record struct {
			Message struct {
				Content []struct{ Arguments json.RawMessage }
			}
		}
	}
	if err := json.Unmarshal([]byte(l.text), &written); err != nil {
		t.Fatal(err)
	}
	var out []json.RawMessage
	for _, part := range written.Record.Message.Content {
		out = append(out, part.Arguments)
	}
	return out
}

func transcript(t *testing.T, name string) []line {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("../conformance/rpc", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []line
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
		return mcpStart + name
	}
	return name
}

func recordsOf(lines []line, types ...string) []object {
	var out []object
	for _, l := range lines {
		if l.Dir == "out" && slices.Contains(types, l.Record["type"].(string)) {
			out = append(out, l.Record)
		}
	}
	return out
}

// keyOf names a record for the question whether it came already.
func keyOf(record object) string {
	if record["type"] == "response" {
		return "response " + record["id"].(string)
	}
	return record["type"].(string)
}

// replay plays the caller of a transcript against Serve, with a model that gives the answers of the transcript.
func replay(t *testing.T, name string, files map[string]string) ([]line, *talk) {
	t.Helper()
	lines := transcript(t, name)
	if name == "limit-max-cost" {
		refusedAfterLimit(lines)
	}
	h := &script{about: About{Servers: true}, waits: map[int]bool{}}
	for _, l := range lines {
		last := len(h.answers)
		switch {
		case l.Dir == "in" && l.Record["type"] == "steer":
			h.waits[last] = true // the message came while the run was going on
		case l.Dir == "out" && l.Record["type"] == "message_end" && at(l.Record, "message.role") == roleAssistant:
			m := l.Record["message"].(object)
			arguments := l.arguments(t)
			for i, part := range m["content"].([]any) {
				if part := part.(object); part["type"] == "toolCall" {
					part["name"], part["arguments"] = ours(part["name"].(string)), arguments[i]
				}
			}
			h.answers = append(h.answers, m)
		}
	}
	c := begin(t, h)
	for path, text := range files {
		path = filepath.Join(c.workspace(), path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The folders of the transcript become those of the test.
	folders := strings.NewReplacer(`"/workspace"`, toJSON(t, c.workspace()),
		`"/run/veyra/checkpoints`, `"`+c.checkpoints(), `"/run/veyra"`, toJSON(t, filepath.Dir(c.checkpoints())))

	var written, asked []string // the ids of the approvals: those of the transcript, and ours
	for _, record := range recordsOf(lines, "approval_request") {
		written = append(written, record["id"].(string))
	}
	after, times := "", map[string]int{}
	for i, l := range lines {
		if l.Dir == "out" {
			if l.Record["type"] != "message_update" {
				after = keyOf(l.Record)
				times[after]++
			}
			continue
		}
		seen := 0
		asked = asked[:0]
		for _, record := range c.records() {
			if keyOf(record) == after {
				seen++
			}
			if record["type"] == "approval_request" {
				asked = append(asked, record["id"].(string))
			}
		}
		if seen < times[after] {
			t.Fatalf("line %d waits for %s, but Serve stands still after\n%s", i+1, after, toJSON(t, c.order()))
		}
		var record object
		if err := json.Unmarshal([]byte(folders.Replace(toJSON(t, l.Record))), &record); err != nil {
			t.Fatal(err)
		}
		switch record["type"] {
		case "approval_response":
			record["id"] = asked[slices.Index(written, record["id"].(string))]
		case "checkpoint_import":
			record["sha256"] = at(c.last("checkpoint_created"), "sha256")
		}
		c.send(record)
	}
	c.end()
	compareTalks(t, lines, c)
	return lines, c
}

// compareTalks holds what Serve wrote against the transcript, by the rules of conformance/rpc/README.md.
func compareTalks(t *testing.T, lines []line, c *talk) {
	t.Helper()
	order := func(records []object) []string {
		var out []string
		for _, record := range records {
			kind := record["type"].(string)
			role := at(record, "message.role")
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
	for _, l := range lines {
		if l.Dir == "out" {
			want = append(want, l.Record)
		}
	}
	got := c.records()
	if g, w := order(got), order(want); !slices.Equal(g, w) {
		t.Errorf("the records come in the order\n%v\nwant\n%v", g, w)
	}

	for _, w := range recordsOf(lines, "response") {
		g := c.response(w["id"].(string))
		if g["command"] != w["command"] || g["success"] != w["success"] {
			t.Errorf("the answer to %v is %s", w["id"], toJSON(t, g))
		}
		switch w["command"] {
		case "credentials", "prompt", "steer":
			if !reflect.DeepEqual(g["data"], w["data"]) {
				t.Errorf("the answer to %v is %s", w["id"], toJSON(t, g))
			}
		}
	}

	// equal compares members of the records of one type, one record with the other.
	equal := func(kind string, members ...string) {
		t.Helper()
		ours, theirs := c.records(kind), recordsOf(lines, kind)
		if len(ours) != len(theirs) {
			t.Errorf("there are %d records %s, want %d", len(ours), kind, len(theirs))
			return
		}
		for i, w := range theirs {
			for _, member := range members {
				if g, w := at(ours[i], member), at(w, member); !same(g, w) {
					t.Errorf("%s of %s %d is %v, want %v", member, kind, i+1, g, w)
				}
			}
		}
	}
	for _, record := range recordsOf(lines, "tool_execution_end") {
		record["toolName"] = ours(record["toolName"].(string))
	}
	equal("tool_execution_end", "toolCallId", "toolName", "isError")
	for i, w := range recordsOf(lines, "tool_execution_end") {
		const text = "result.content.0.text"
		if g := c.records("tool_execution_end"); w["isError"] == true && i < len(g) && at(g[i], text) != at(w, text) {
			t.Errorf("the model reads %q, want %q", at(g[i], text), at(w, text))
		}
	}
	equal("approval_request", "tool_call_id", "tool", "kind", "summary", "reason")
	equal("approval_resolved", "decision")
	equal("file_changed", "path", "change", "additions", "deletions", "tool_call_id")
	equal("usage", "provider", "model", "turn", "cost_source", "cumulative")
	equal("notice", "level", "code")
	equal("agent_settled", "aborted")
	equal("result", "agent_id", "status", "stop_reason", "text", "turns", "failure.code", "usage")

	hello := c.records()[0]
	if hello["protocol"] != Protocol || hello["managed"] != true || hello["fingers_version"] != "0.1.0" {
		t.Errorf("hello is %s", toJSON(t, hello))
	}
	for _, capability := range hello["capabilities"].([]any) {
		if capability != "approval_rules" && !slices.Contains(want[0]["capabilities"].([]any), capability) {
			t.Errorf("hello announces %v", capability)
		}
	}

	// No credential of the caller is anywhere but in the session.
	text := toJSON(t, got) + c.log.String()
	err := filepath.WalkDir(c.root, func(path string, d os.DirEntry, err error) error {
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
	secrets := 0
	for _, l := range lines {
		values := []any{l.Record["credential"], at(l.Record, "mcp_servers.0.headers.Authorization")}
		for _, value := range values {
			if value, ok := value.(string); ok && l.Dir == "in" {
				secrets++
				if strings.Contains(text, value) {
					t.Error("a credential got out")
				}
			}
		}
	}
	if secrets == 0 {
		t.Error("the transcript has no credential, so nothing was proved")
	}

	configure := lines[1].Record
	fields, ok := c.logged("configured")
	if !ok || fields["run_id"] != configure["run_id"] || fields["request_id"] != configure["request_id"] ||
		!strings.Contains(configure["traceparent"].(string), fields["trace_id"].(string)) ||
		fields["service"] != "fingers" || fields["version"] != "0.1.0" || fields["env"] != "test" {
		t.Errorf("the log line of the configuration is %v", fields)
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

func TestReplayManagedRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, c := replay(t, "managed-run", map[string]string{"src/server/routes/auth.ts": "export const auth = Router();\n"})
		route, err := os.ReadFile(filepath.Join(c.workspace(), "src/server/routes/auth.ts"))
		if err != nil || string(route) != "export const auth = Router().use(rateLimit());\n" {
			t.Errorf("the route is %q, %v", route, err)
		}
		// The steering message is in the second model call.
		if text := toJSON(t, c.host.session.calls[1]); !strings.Contains(text, "Reuse the existing rate-limit middleware.") {
			t.Errorf("the second call was sent %s", text)
		}
		if stats := at(c.response("cmd-5"), "data"); !same(at(stats, "cost"), 0.04419) || at(stats, "toolCalls") != 2.0 ||
			at(stats, "userMessages") != 2.0 || at(stats, "tokens.total") != 22150.0 {
			t.Errorf("the numbers of the session are %v", stats)
		}
	})
}

func TestReplayApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, c := replay(t, "approval", nil)
		if ran := c.host.session.ran; len(ran) != 1 || !strings.HasPrefix(ran[0], "bash ") {
			t.Errorf("these calls had an effect: %v", ran)
		}
		if pattern := c.records("approval_request")[0]["allow_always_pattern"]; pattern != "pnpm vitest" {
			t.Errorf("the pattern is %v", pattern)
		}
		if token := c.host.session.conf.MCPServers[0].Headers["Authorization"].Reveal(); !strings.HasPrefix(token, "Bearer ") {
			t.Error("the session did not get the header of the server")
		}
	})
}

func TestReplayApprovalRules(t *testing.T) {
	const route = "export const auth = Router().use(rateLimit());\n"
	synctest.Test(t, func(t *testing.T) {
		_, c := replay(t, "approval-rules", map[string]string{"src/server/routes/auth.ts": route})
		// The write ran without a question. The edit was refused, so the route is as it was.
		for path, want := range map[string]string{
			"CHANGELOG.md": "## Unreleased\n\n- The login route is rate limited.\n", "src/server/routes/auth.ts": route,
		} {
			if got, err := os.ReadFile(filepath.Join(c.workspace(), path)); err != nil || string(got) != want {
				t.Errorf("%s is %q, %v", path, got, err)
			}
		}
	})
}

// refusedAfterLimit changes the transcript of a reached limit where Fingers differs from it on purpose
// (docs/notes/proposal-FX-171-1.md): no tool call runs after the limit, also not those of the answer that reached it.
func refusedAfterLimit(lines []line) {
	for _, w := range recordsOf(lines, "tool_execution_end") {
		w["isError"] = true
		w["result"] = object{"content": []any{object{"type": "text", "text": "Denied: the run was stopped"}}}
	}
}

func TestReplayLimitMaxCost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lines, c := replay(t, "limit-max-cost", map[string]string{"src/billing/index.ts": "export {};\n"})
		if n := len(c.host.session.calls); n != 1 {
			t.Errorf("the model was called %d times", n)
		}
		if got, want := c.last("notice")["message"], recordsOf(lines, "notice")[0]["message"]; got != want {
			t.Errorf("the notice says %q, want %q", got, want)
		}
	})
}

func TestReplayModelError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, c := replay(t, "model-error", nil)
		if text := at(c.last("result"), "failure.message"); text != modelFailed+"529 overloaded_error: Overloaded" {
			t.Errorf("the failure is %q", text)
		}
	})
}

func TestReplayMemoryTelemetryRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lines, c := replay(t, "memory-telemetry-relay", nil)
		requests := c.records("memory_request")
		for i, want := range recordsOf(lines, "memory_request") {
			if requests[i]["id"] != want["id"] || requests[i]["op"] != want["op"] {
				t.Errorf("question %d is %s", i+1, toJSON(t, requests[i]))
			}
		}
		run := object{"app": "hands", "type": "run", "id": "run_01JDK2M8Q"}
		if want := (object{
			"task": "Fix the flaky checkout test.", "max_tokens": 2000.0, "format": "markdown", "run_ref": run,
		}); !reflect.DeepEqual(requests[0]["body"], want) || requests[0]["timeout_ms"] != 3000.0 {
			t.Errorf("the first question is %s", toJSON(t, requests[0]))
		}
		event := at(requests[1], "body.events.0").(object)
		if id := event["id"].(string); !strings.HasPrefix(id, "run_01JDK2M8Q:e_") || !strings.HasSuffix(id, ":outcome") {
			t.Errorf("the id of the outcome is %q", id)
		}
		const text = "Task: Fix the flaky checkout test.\n\nResult: Set STRIPE_FAKE=1 in the test setup."
		if event["text"] != text || !reflect.DeepEqual(event["outcome"], object{"status": "succeeded"}) ||
			!reflect.DeepEqual(event["ref"], run) {
			t.Errorf("the outcome is %s", toJSON(t, event))
		}
		if m := c.host.session.memories[0]; m == nil || m.Text != "- checkout tests need STRIPE_FAKE=1" || m.Tokens != 12 ||
			m.Key != "hands-run:run_01JDK2M8Q" {
			t.Errorf("the session got the memory %v", m)
		}

		span := c.last("telemetry_span")["span"].(object)
		want := recordsOf(lines, "telemetry_span")[0]["span"].(object)
		for _, name := range []string{"trace_id", "name", "kind", "status"} {
			if !reflect.DeepEqual(span[name], want[name]) {
				t.Errorf("%s of the span is %v, want %v", name, span[name], want[name])
			}
		}
		// The parent is the span that the command named.
		if span["parent_span_id"] != "00f067aa0ba90213" {
			t.Errorf("the parent of the span is %v", span["parent_span_id"])
		}
		attributes := span["attributes"].(object)
		for name, value := range want["attributes"].(object) {
			if !reflect.DeepEqual(attributes[name], value) {
				t.Errorf("%s is %v, want %v", name, attributes[name], value)
			}
		}
		if attributes["veyra.correlation_id"] != "req_01JDK2M8Q" || attributes["gen_ai.input.messages"] != nil {
			t.Errorf("the attributes are %v", attributes)
		}
		// The model request carries the id of the span.
		header := "00-" + span["trace_id"].(string) + "-" + span["span_id"].(string) + "-01"
		if got := c.host.session.headers[0]; got["traceparent"] != header || got["x-request-id"] != "req_01JDK2M8Q" {
			t.Errorf("the model request carries %v", got)
		}
	})
}

func TestReplayCheckpointFork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lines, c := replay(t, "checkpoint-fork", nil)
		first := at(c.response("cmd-1"), "data.session_id")
		checkpoint := at(c.response("cmd-4"), "data.checkpoint").(object)
		content, err := os.ReadFile(filepath.Join(c.checkpoints(), "cp_6.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		var written any
		for _, record := range recordsOf(lines, "response") {
			if record["id"] == "cmd-4" {
				written = at(record, "data.checkpoint.message_count")
			}
		}
		if checkpoint["id"] != "cp_6" || checkpoint["format"] != CheckpointFormat || checkpoint["label"] != "plan written" ||
			checkpoint["session_id"] != first || checkpoint["size_bytes"] != float64(len(content)) ||
			checkpoint["sha256"] != hex.EncodeToString(sum[:]) || checkpoint["message_count"] != written {
			t.Errorf("the checkpoint is %s", toJSON(t, checkpoint))
		}
		imported := at(c.response("cmd-5"), "data").(object)
		if imported["mode"] != "fork" || imported["entry_id"] != checkpoint["entry_id"] || imported["forked_from"] != first ||
			imported["session_id"] == first {
			t.Errorf("the import is %s", toJSON(t, imported))
		}
		results := c.records("result")
		if results[0]["session_id"] != first || results[1]["session_id"] != imported["session_id"] {
			t.Error("the results name other sessions")
		}
		// The fork has the first exchange.
		if text := toJSON(t, c.host.session.calls[1]); !strings.Contains(text, "Plan: 1. schema 2. backfill 3. switch.") {
			t.Errorf("the model was sent %s", text)
		}
	})
}
