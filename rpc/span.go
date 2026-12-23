package rpc

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// trace is a place in a trace of the W3C Trace Context.
type trace struct {
	id, span, parent, flags string
}

func randomHex(bytes int) string {
	b := make([]byte, bytes)
	for {
		_, _ = rand.Read(b)
		if slices.ContainsFunc(b, func(b byte) bool { return b != 0 }) { // all zeros is no id
			return hex.EncodeToString(b)
		}
	}
}

// continueTrace joins the trace of a command with a span of its own. A traceparent that is missing or has an id of
// zeros starts a new trace; ok is false then.
func continueTrace(traceparent string) (t trace, ok bool) {
	parts := strings.Split(traceparent, "-")
	if len(parts) != 4 || strings.Trim(parts[1], "0") == "" || strings.Trim(parts[2], "0") == "" {
		return trace{id: randomHex(16), span: randomHex(8), flags: "01"}, false
	}
	return trace{id: parts[1], span: randomHex(8), parent: parts[2], flags: parts[3]}, true
}

// child returns a new span below t.
func (t trace) child() trace {
	return trace{id: t.id, span: randomHex(8), parent: t.span, flags: t.flags}
}

func (t trace) header() string { return "00-" + t.id + "-" + t.span + "-" + t.flags }

// above is the parent of what a run does: the span that the caller named. The span of the command itself is known to
// nobody, except when the caller named none.
func (t trace) above() trace {
	if t.parent != "" {
		t.span = t.parent
	}
	t.parent = ""
	return t
}

// span is one finished span in the form of the protocol. Its attributes follow the conventions of OpenTelemetry for
// generative AI.
type span struct {
	TraceID    string         `json:"trace_id"`
	SpanID     string         `json:"span_id"`
	ParentID   string         `json:"parent_span_id,omitempty"`
	Name       string         `json:"name"`
	Kind       string         `json:"kind"`
	Start      string         `json:"start_time_unix_nano"`
	End        string         `json:"end_time_unix_nano"`
	Attributes map[string]any `json:"attributes"`
	Status     spanStatus     `json:"status"`
}

type spanStatus struct {
	Code    string `json:"code"` // unset, ok or error
	Message string `json:"message,omitempty"`
}

// started is a span that has not ended.
type started struct {
	at   trace
	time time.Time
}

type openTool struct {
	started
	args json.RawMessage
}

// tracer makes the spans of a session: one for each model call, tool call and compaction. The server calls it with mu
// held.
type tracer struct {
	content    bool // put messages, arguments and results into the spans
	attributes map[string]any
	secrets    *secrets
	emit       func(span)

	model      *started // the model request that went out and has no answer yet
	answering  time.Time
	tools      map[string]openTool
	compacting time.Time
	attempt    int // how many model calls failed one after the other
	reason     string
}

// maxPayload is how long one text in a span can be, in characters.
const maxPayload = 64 * 1024

// request begins the span of a model call. Its id goes out with the request.
func (t *tracer) request(parent trace) trace {
	t.model = &started{parent.child(), time.Now()}
	return t.model.at
}

func (t *tracer) toolStarted(parent trace, id string, args json.RawMessage) {
	t.tools[id] = openTool{started{parent.child(), time.Now()}, args}
}

func (t *tracer) settled() {
	t.model, t.answering, t.attempt, t.reason = nil, time.Time{}, 0, ""
	clear(t.tools)
}

// answered ends the span of a model call. before is what the call was sent, and system its system prompt; both are
// used only for the content.
func (t *tracer) answered(parent trace, conversation string, m *message, system string, before []json.RawMessage) {
	open := started{at: parent.child(), time: t.answering}
	if t.model != nil {
		open = *t.model
	} else if open.time.IsZero() {
		open.time = time.Now()
	}
	t.model, t.answering = nil, time.Time{}
	a := map[string]any{
		"gen_ai.operation.name":          "chat",
		"gen_ai.provider.name":           providerName(m.Provider),
		"gen_ai.request.model":           m.Model,
		"gen_ai.response.finish_reasons": []string{finishReason(m.StopReason)},
	}
	if m.ResponseModel != "" {
		a["gen_ai.response.model"] = m.ResponseModel
	}
	if m.ResponseID != "" {
		a["gen_ai.response.id"] = m.ResponseID
	}
	if u := m.Usage; u != nil {
		// The conventions count the cached tokens as input; in a session they stand apart.
		a["gen_ai.usage.input_tokens"] = u.Input + u.CacheRead + u.CacheWrite
		a["gen_ai.usage.output_tokens"] = u.Output
		if u.CacheRead > 0 {
			a["gen_ai.usage.cache_read.input_tokens"] = u.CacheRead
		}
		if u.CacheWrite > 0 {
			a["gen_ai.usage.cache_creation.input_tokens"] = u.CacheWrite
		}
	}
	if t.attempt > 0 {
		a["veyra.retry.attempt"], a["veyra.retry.reason"] = t.attempt+1, t.reason
	}
	status := spanStatus{Code: "ok"}
	switch m.StopReason {
	case stopError:
		t.attempt++
		t.reason = errorType(m.Error)
		a["error.type"] = t.reason
		status.Code = "error"
		if t.content { // the error of a provider can quote the request
			status.Message = t.bounded(m.Error, 500)
		}
	case stopAborted:
		status.Code = "unset"
		t.attempt = 0
	default:
		t.attempt = 0
	}
	if t.content {
		if system != "" {
			a["gen_ai.system_instructions"] = t.bounded(system, maxPayload)
		}
		if input := t.messages(before); input != "" {
			a["gen_ai.input.messages"] = input
		}
		if answer, ok := payloadOf(m); ok {
			if raw, err := encode([]payload{answer}); err == nil {
				raw, _ = t.secrets.redactJSON(raw)
				a["gen_ai.output.messages"] = t.bounded(string(raw), maxPayload)
			}
		}
	}
	t.finish(open, "chat "+m.Model, "client", conversation, a, status)
}

// toolEnded ends the span of a tool call.
func (t *tracer) toolEnded(conversation, id, name string, result json.RawMessage, failed bool) {
	open, ok := t.tools[id]
	if !ok {
		return
	}
	delete(t.tools, id)
	a := map[string]any{
		"gen_ai.operation.name": "execute_tool",
		"gen_ai.tool.name":      name,
		"gen_ai.tool.call.id":   id,
		"gen_ai.tool.type":      "function",
	}
	if strings.HasPrefix(name, mcpStart) {
		a["gen_ai.tool.type"] = "extension"
	}
	status := spanStatus{Code: "ok"}
	if failed {
		status.Code = "error"
		a["error.type"] = "tool_error"
	}
	if t.content {
		args, _ := t.secrets.redactJSON(open.args)
		a["gen_ai.tool.call.arguments"] = t.bounded(string(args), maxPayload)
		var r struct {
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(result, &r) // a result of another form has no text
		a["gen_ai.tool.call.result"] = t.bounded(joinTexts(r.Content, "\n"), maxPayload)
	}
	t.finish(open.started, "execute_tool "+name, "internal", conversation, a, status)
}

// compacted ends the span of a compaction. after is negative when nobody knows it.
func (t *tracer) compacted(parent trace, conversation string, before, after float64) {
	open := started{parent.child(), t.compacting}
	if open.time.IsZero() {
		open.time = time.Now()
	}
	t.compacting = time.Time{}
	a := map[string]any{"veyra.compaction.tokens_before": int64(max(0, before))}
	if after >= 0 {
		a["veyra.compaction.tokens_after"] = int64(after)
	}
	t.finish(open, "veyra.compaction", "internal", conversation, a, spanStatus{Code: "ok"})
}

func (t *tracer) finish(open started, name, kind, conversation string, a map[string]any, status spanStatus) {
	if conversation != "" {
		a["gen_ai.conversation.id"] = conversation
	}
	for name, value := range t.attributes {
		a[name] = value
	}
	for name, value := range a {
		switch value := value.(type) {
		case string:
			a[name] = t.mask(value)
		case []string:
			masked := make([]string, len(value))
			for i, item := range value {
				masked[i] = t.mask(item)
			}
			a[name] = masked
		}
	}
	name = t.mask(name)
	if clip(name, 200) != name {
		name = string([]rune(name)[:200])
	}
	end := time.Now()
	if end.Before(open.time) {
		end = open.time
	}
	t.emit(span{
		TraceID: open.at.id, SpanID: open.at.span, ParentID: open.at.parent, Name: name, Kind: kind,
		Start: strconv.FormatInt(open.time.UnixNano(), 10), End: strconv.FormatInt(end.UnixNano(), 10),
		Attributes: a, Status: status,
	})
}

// credentialForms find texts that look like a credential, by the beginnings that everybody knows.
var credentialForms = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\bsk-(?:proj-|or-v1-)?[A-Za-z0-9_-]{20,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`),
}

var bearerForm = regexp.MustCompile(`\b([Bb]earer|[Bb]asic)\s+[A-Za-z0-9._~+/-]{16,}=*`)

// mask takes the secrets of the caller and everything that looks like a credential out of a text.
func (t *tracer) mask(text string) string {
	text = t.secrets.redact(text)
	for _, form := range credentialForms {
		text = form.ReplaceAllLiteralString(text, redacted)
	}
	return bearerForm.ReplaceAllString(text, "${1} "+redacted)
}

// bounded masks a text and then shortens it: a credential cut in two would no longer look like one.
func (t *tracer) bounded(text string, most int) string {
	const mark = "… [truncated]"
	if clip(text, most) == text {
		return t.mask(text)
	}
	return t.mask(string([]rune(text)[:most-20])) + mark // PROOF 13: masked after the cut
}

// messages returns the newest messages that fit into one text of a span, as JSON.
func (t *tracer) messages(raws []json.RawMessage) string {
	size := 2 // the brackets
	var newest []string
	for _, raw := range slices.Backward(raws) {
		var m message
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		p, ok := payloadOf(&m)
		if !ok {
			continue
		}
		text, err := encode(p)
		if err != nil {
			continue
		}
		text, _ = t.secrets.redactJSON(text)
		if size += len(text) + 1; size > maxPayload {
			break
		}
		newest = append(newest, string(text))
	}
	if len(newest) == 0 {
		return ""
	}
	slices.Reverse(newest)
	return "[" + strings.Join(newest, ",") + "]"
}

// payload is one message in the form of the conventions.
type payload struct {
	Role  string           `json:"role"`
	Parts []map[string]any `json:"parts"`
}

// payloadOf turns a message of a session into that form. A picture is only named.
func payloadOf(m *message) (payload, bool) {
	parts := []map[string]any{}
	switch m.Role {
	case "toolResult":
		parts = append(parts, map[string]any{
			"type": "tool_call_response", "id": m.ToolCallID, "result": joinTexts(m.Content, "\n"),
		})
		return payload{"tool", parts}, true
	case "user", roleAssistant:
	default:
		return payload{}, false
	}
	for _, part := range partsOf(m.Content) {
		switch part.Type {
		case "text":
			parts = append(parts, map[string]any{"type": "text", "content": part.Text})
		case "image":
			parts = append(parts, map[string]any{"type": "blob", "modality": "image", "mime_type": part.MimeType})
		case "thinking":
			if !part.Redacted {
				parts = append(parts, map[string]any{"type": "reasoning", "content": part.Thinking})
			}
		case "toolCall":
			parts = append(parts, map[string]any{
				"type": "tool_call", "id": part.ID, "name": part.Name, "arguments": part.Arguments,
			})
		}
	}
	return payload{m.Role, parts}, true
}

// providerName is the name of a provider in the conventions, or its own when they have none.
func providerName(id string) string {
	id = strings.ToLower(id)
	switch {
	case id == "google" || id == "google-gemini-cli" || id == "gemini":
		return "gcp.gemini"
	case strings.HasPrefix(id, "google-vertex") || id == "vertex" || id == "vertex-anthropic":
		return "gcp.vertex_ai"
	case id == "amazon-bedrock" || id == "bedrock":
		return "aws.bedrock"
	case id == "xai":
		return "x_ai"
	case id == "mistral":
		return "mistral_ai"
	case strings.HasPrefix(id, "azure-openai") || id == "azure":
		return "azure.ai.openai"
	}
	return id
}

func finishReason(stop string) string {
	switch stop {
	case "toolUse":
		return "tool_call"
	case "length", stopError:
		return stop
	case stopAborted:
		return "cancelled"
	}
	return "stop"
}

// errorTypes tell why a model call failed. The first form that fits counts.
var errorTypes = []struct {
	form *regexp.Regexp
	name string
}{
	{regexp.MustCompile(`\b429\b|rate.?limit|too many requests`), "rate_limited"},
	{regexp.MustCompile(`\b529\b|overloaded|\b503\b|unavailable`), "overloaded"},
	{regexp.MustCompile(`timed? ?out|timeout|etimedout|econnreset|socket hang up`), "timeout"},
	{regexp.MustCompile(`\b401\b|\b403\b|unauthori[sz]ed|forbidden|invalid.{0,20}(api.?key|token|credential)|expired`), "credentials"},
	{regexp.MustCompile(`context.{0,20}(length|window|overflow)|too long`), "context_overflow"},
}

// errorType is a short name for the error of a model call. It never holds the text of the error.
func errorType(text string) string {
	text = strings.ToLower(text)
	for _, t := range errorTypes {
		if t.form.MatchString(text) {
			return t.name
		}
	}
	return "provider_error"
}
