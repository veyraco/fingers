package rpc

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	roleAssistant = "assistant"
	stopError     = "error"
	stopAborted   = "aborted"
)

// message is what this package reads of a message of a session.
type message struct {
	Role          string          `json:"role"`
	Content       json.RawMessage `json:"content"`
	Provider      string          `json:"provider"`
	Model         string          `json:"model"`
	ResponseModel string          `json:"responseModel"`
	ResponseID    string          `json:"responseId"`
	StopReason    string          `json:"stopReason"`
	Error         string          `json:"errorMessage"`
	Usage         *usage          `json:"usage"`
	ToolCallID    string          `json:"toolCallId"`
}

// usage is the use of one model call as a session holds it.
type usage struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
	Cost       struct {
		Input      float64 `json:"input"`
		Output     float64 `json:"output"`
		CacheRead  float64 `json:"cacheRead"`
		CacheWrite float64 `json:"cacheWrite"`
		Total      float64 `json:"total"`
	} `json:"cost"`
}

// part is one part of the content of a message.
type part struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	MimeType  string          `json:"mimeType"`
	Thinking  string          `json:"thinking"`
	Redacted  bool            `json:"redacted"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// partsOf reads the content of a message: a text, or a list of parts.
func partsOf(content json.RawMessage) []part {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return []part{{Type: "text", Text: text}}
	}
	var parts []part
	_ = json.Unmarshal(content, &parts) // content of another form has no parts
	return parts
}

func joinTexts(content json.RawMessage, between string) string {
	var texts []string
	for _, p := range partsOf(content) {
		if p.Type == "text" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, between)
}

// totals are the tokens and the cost of one or more model calls, in the form of the protocol.
type totals struct {
	Tokens tokens `json:"tokens"`
	Cost   costs  `json:"cost_usd"`
}

type tokens struct {
	Input      int64 `json:"input_tokens"`
	Output     int64 `json:"output_tokens"`
	CacheRead  int64 `json:"cache_read_tokens"`
	CacheWrite int64 `json:"cache_write_tokens"`
}

type costs struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
	Total      float64 `json:"total"`
}

func (t *tokens) none() bool { return *t == tokens{} }

// add adds the use of one more call. Sums of prices drift in their last digits, so twelve decimals are kept.
func (t *totals) add(u totals) {
	t.Tokens.Input += u.Tokens.Input
	t.Tokens.Output += u.Tokens.Output
	t.Tokens.CacheRead += u.Tokens.CacheRead
	t.Tokens.CacheWrite += u.Tokens.CacheWrite
	sum := func(a *float64, b float64) { *a = math.Round((*a+b)*1e12) / 1e12 }
	sum(&t.Cost.Input, u.Cost.Input)
	sum(&t.Cost.Output, u.Cost.Output)
	sum(&t.Cost.CacheRead, u.Cost.CacheRead)
	sum(&t.Cost.CacheWrite, u.Cost.CacheWrite)
	sum(&t.Cost.Total, u.Cost.Total)
}

// totalsOf turns the use of a message into the form of the protocol. What cannot be is counted as nothing, because a
// negative number would give a run more than its limits.
func totalsOf(u *usage) totals {
	if u == nil {
		return totals{}
	}
	count := func(n float64) int64 { return int64(max(0, min(n, largest))) }
	cost := func(n float64) float64 { return max(0, n) }
	return totals{
		tokens{count(u.Input), count(u.Output), count(u.CacheRead), count(u.CacheWrite)},
		costs{cost(u.Cost.Input), cost(u.Cost.Output), cost(u.Cost.CacheRead), cost(u.Cost.CacheWrite), cost(u.Cost.Total)},
	}
}

// run is the state of the active run.
type run struct {
	began   time.Time
	turns   int
	failed  string // the error of the turn that is about to end
	lastErr string // the last error of the model in this run
	noticed bool   // the caller was told that a limit was reached
}

// reached is a limit that was reached. It ends this run and every later one of the process.
type reached struct{ reason, title, notice string }

// The names of the session events that the protocol has. The records that this package makes itself are not among them.
var sessionEvents = []string{
	"agent_start", "agent_end", "agent_settled", "turn_start", "turn_end", "message_start", "message_update",
	"message_end", "tool_execution_start", "tool_execution_update", "tool_execution_end", "queue_update",
	"entry_appended", "session_info_changed", "thinking_level_changed", "compaction_start", "compaction_end",
	"auto_retry_start", "auto_retry_end", "summarization_retry_scheduled", "summarization_retry_attempt_start",
	"summarization_retry_finished", "extension_error",
}

// eventFields are the members of an event that this package looks at.
type eventFields struct {
	Message    json.RawMessage   `json:"message"`
	Messages   []json.RawMessage `json:"messages"`
	WillRetry  bool              `json:"willRetry"`
	Aborted    bool              `json:"aborted"`
	ToolCallID string            `json:"toolCallId"`
	ToolName   string            `json:"toolName"`
	Args       json.RawMessage   `json:"args"`
	Result     json.RawMessage   `json:"result"`
	IsError    bool              `json:"isError"`
	Entry      struct {
		Type       string `json:"type"`
		CustomType string `json:"customType"`
	} `json:"entry"`
}

// Emit tells the caller what happened (D4). The session emits its events one after the other, and tool_execution_start
// before it calls Check for that call. Emit returns when the caller has the record; before agent_end it can wait a few
// seconds for the memory of the caller.
func (l *Link) Emit(e Event) {
	s := l.s
	raw := compact(e.Fields)
	if len(e.Fields) == 0 {
		raw = json.RawMessage("{}")
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil || top == nil || !slices.Contains(sessionEvents, e.Type) ||
		top["type"] != nil || top["seq"] != nil || top["agent_id"] != nil {
		s.log.error("event of the session not sent: the protocol does not have it", fields{"event": e.Type})
		return
	}
	var f eventFields
	if e.Type != "message_update" && e.Type != "tool_execution_update" { // these come often and are read below
		if json.Unmarshal(raw, &f) != nil {
			s.log.error("event of the session not sent: a member has another form", fields{"event": e.Type})
			return
		}
	}

	switch e.Type { // what must not hold mu
	case "agent_end":
		if !f.WillRetry {
			s.reportOutcome(f.Messages)
		}
	case "tool_execution_end":
		change := s.changeOf(f.ToolCallID)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.releaseHeld(f.ToolCallID)
		s.writeRaw(e.Type, raw)
		if change != nil && !f.IsError {
			s.write("file_changed", change)
		}
		if s.tracer != nil {
			s.tracer.toolEnded(s.session.State().SessionID, f.ToolCallID, f.ToolName, f.Result, f.IsError)
		}
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	switch e.Type {
	case "agent_start":
		s.startRun()
	case "agent_settled":
		s.settled(f.Aborted, "")
		return
	case "tool_execution_start":
		// It waits for the decision, so that the question for an approval comes before the start of the call.
		s.held[f.ToolCallID] = raw
		if s.tracer != nil {
			s.tracer.toolStarted(s.above(), f.ToolCallID, f.Args)
		}
		return
	case "entry_appended":
		if f.Entry.Type == entryCustom && f.Entry.CustomType == MemoryEntry {
			return
		}
	case "message_start":
		clear(s.pieces) // of an answer that never ended
		if s.tracer != nil && roleOf(f.Message) == roleAssistant {
			s.tracer.answering = time.Now()
		}
	case "message_update":
		raw = s.holdBack(raw)
	case "message_end":
		s.letAllGo()
	case "tool_execution_update":
		raw = s.shorten(raw)
	case "compaction_start":
		if s.tracer != nil {
			s.tracer.compacting = time.Now()
		}
	}
	if raw == nil {
		s.log.error("event of the session not sent: a member has another form", fields{"event": e.Type})
		return
	}
	if e.Type == "agent_end" {
		// PROOF s.tellLimit() // a summary can reach it between two turns, and then no turn tells it
	}
	s.writeRaw(e.Type, raw)
	switch e.Type {
	case "message_end":
		if roleOf(f.Message) == roleAssistant {
			s.answered(f.Message)
		}
	case "turn_end":
		s.endTurn()
	case "compaction_end":
		s.traceCompaction(f.Result)
	}
}

func roleOf(raw json.RawMessage) string {
	var m struct {
		Role string `json:"role"`
	}
	_ = json.Unmarshal(raw, &m) // what is no message has no role
	return m.Role
}

// release sends the start of a tool call that waited for the decision.
func (s *server) release(callID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseHeld(callID)
}

func (s *server) releaseHeld(callID string) {
	if raw, ok := s.held[callID]; ok {
		delete(s.held, callID)
		s.writeRaw("tool_execution_start", raw)
	}
}

func (s *server) startRun() {
	s.active = true
	if s.run == nil {
		s.run = &run{began: time.Now()}
	}
}

// answered counts a model call: its use, its cost and the limits. The caller holds mu.
func (s *server) answered(raw json.RawMessage) {
	var m message
	if json.Unmarshal(raw, &m) != nil {
		s.log.error("answer of a model not counted: a member has another form", nil)
		return
	}
	s.startRun()
	s.run.turns++
	s.turns++
	if m.StopReason == stopError {
		s.run.failed = m.Error
		if m.Error == "" {
			s.run.failed = "unknown error"
		}
		s.run.lastErr = s.run.failed
	}
	turn := totalsOf(m.Usage)
	priced := true
	// A call that failed before it began has nothing to report.
	if !turn.Tokens.none() || m.StopReason != stopError && m.StopReason != stopAborted {
		priced = s.count(m.Provider, m.Model, m.ResponseID, turn)
	}
	s.checkLimits(priced)
	if s.tracer != nil {
		var before []json.RawMessage
		var system string
		if s.tracer.content {
			before = withoutAnswer(s.session.Messages(), m.Content)
			system = s.session.State().SystemPrompt
		}
		s.tracer.answered(s.above(), s.session.State().SessionID, &m, system, before)
	}
}

// count adds the use of one model call to that of the process and tells the caller. priced says whether the price of the model
// is known. The caller holds mu.
func (s *server) count(provider, id, response string, turn totals) (priced bool) {
	model, ok := s.session.Model(provider, id)
	priced = ok && (model.Cost.Input > 0 || model.Cost.Output > 0)
	source := "unknown"
	if priced {
		source = "list_price"
	}
	s.total.add(turn)
	s.write("usage", struct {
		Provider   string `json:"provider"`
		Model      string `json:"model"`
		ResponseID string `json:"response_id,omitempty"`
		Turn       totals `json:"turn"`
		Source     string `json:"cost_source"`
		Cumulative totals `json:"cumulative"`
	}{provider, id, clip(response, 240), turn, source, s.total})
	if !priced && !s.costNotice {
		s.costNotice = true
		text := "No list price is known for " + provider + "/" + id + "."
		if s.conf.Limits.CostUSD > 0 {
			text += " max_cost_usd cannot stop this run."
		}
		s.notice("warn", "cost_unknown", text)
	}
	return priced
}

// Used tells what a model call used that brought no answer (D4). The session calls it once for each such call, when the call
// is over, also when it broke off, and outside of every other method of Link. An answer has its own use in message_end, and
// nothing is told twice. The use counts for the limits, but the call is no turn. After Used the session asks Stopped before it
// makes another model call: one call can reach a limit.
func (l *Link) Used(u ModelUse) {
	s := l.s
	var used usage
	if err := json.Unmarshal(u.Usage, &used); err != nil {
		s.log.error("model call not counted: its use has another form", nil)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count(u.Provider, u.Model, "", totalsOf(&used)) // PROOF
	s.checkLimits(s.count(u.Provider, u.Model, "", totalsOf(&used)))
}

// withoutAnswer returns the messages that a model call was sent: those before its answer.
func withoutAnswer(messages []json.RawMessage, answer json.RawMessage) []json.RawMessage {
	if len(messages) == 0 {
		return nil
	}
	var last message
	if json.Unmarshal(messages[len(messages)-1], &last) == nil && last.Role == roleAssistant &&
		bytes.Equal(compact(last.Content), compact(answer)) {
		return messages[:len(messages)-1]
	}
	return messages
}

// checkLimits looks at the limits after a model call. The use of the whole process counts. A call without a price
// cannot reach the limit of the cost.
func (s *server) checkLimits(priced bool) {
	limits := s.conf.Limits
	number := func(n int64) string { return strconv.FormatInt(n, 10) }
	switch {
	case s.limit != nil:
	case priced && limits.CostUSD > 0 && s.total.Cost.Total >= limits.CostUSD:
		s.reach("max_cost_reached", "max cost reached", dollars(s.total.Cost.Total)+" of "+dollars(limits.CostUSD))
	case limits.OutputTokens > 0 && s.total.Tokens.Output >= limits.OutputTokens:
		s.reach("max_output_tokens_reached", "max output tokens reached",
			number(s.total.Tokens.Output)+" of "+number(limits.OutputTokens))
	case limits.Turns > 0 && s.turns >= limits.Turns:
		s.reach("max_turns_reached", "max turns reached", number(s.turns)+" of "+number(limits.Turns))
	}
}

// dollars writes an amount with six significant digits.
func dollars(amount float64) string {
	short, err := strconv.ParseFloat(strconv.FormatFloat(amount, 'g', 6, 64), 64)
	if err != nil {
		short = amount
	}
	return "$" + strconv.FormatFloat(short, 'f', -1, 64)
}

// reach marks a limit as reached: from now on no model runs in this process. The caller holds mu.
func (s *server) reach(reason, title, numbers string) {
	title = "Stopped: " + title
	s.limit = &reached{reason, title, title + " (" + numbers + ")."}
	s.log.warn("limit reached", fields{"stop_reason": reason, "cost_usd": s.total.Cost.Total, "turns": s.turns})
	s.cancelQuestions() // an answer would only make the end later
}

// Stopped reports whether the run has to end because a limit was reached (D4). The session asks before every model
// call. When it is true the session makes no more calls, and the run ends the way every run does.
func (l *Link) Stopped() bool {
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	return l.s.limit != nil
}

func (s *server) endTurn() {
	if s.run == nil {
		return
	}
	if s.run.failed != "" {
		s.notice("error", "model_error", modelFailed+s.run.failed)
		s.run.failed = ""
	}
	s.tellLimit()
}

// tellLimit tells the caller once in a run that a limit was reached. The caller holds mu.
func (s *server) tellLimit() {
	if s.run != nil && s.limit != nil && !s.run.noticed {
		s.run.noticed = true
		s.notice("warn", "limit_reached", s.limit.notice)
	}
}

const modelFailed = "The model provider returned an error: "

// notice tells the caller something that a person should see. The caller of notice holds mu.
func (s *server) notice(level, code, text string) {
	s.write("notice", struct {
		Level   string `json:"level"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}{level, code, clip(text, 2000)})
}

// settled ends a run with its result. broken tells what went wrong when the session could not begin the run. The caller
// holds mu.
func (s *server) settled(aborted bool, broken string) {
	r := s.run
	if r == nil {
		r = &run{began: time.Now()}
	}
	s.run, s.active = nil, false
	clear(s.held)
	clear(s.watched)
	clear(s.pieces)
	if s.tracer != nil {
		s.tracer.settled()
	}
	type failed struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	status, reason := "completed", "completed"
	var why *failed
	switch {
	case s.limit != nil:
		status, reason, why = "stopped", s.limit.reason, &failed{s.limit.reason, s.limit.title}
		if reason == "max_turns_reached" {
			why.Code = "agent_error" // the protocol has no code of its own for it
		}
	case aborted:
		status, reason, why = "cancelled", "aborted", &failed{"cancelled_by_actor", "Cancelled by the host"}
	case broken != "":
		status, reason, why = "failed", "agent_error", &failed{"agent_error", clip(broken, 2000)}
	case r.lastErr != "":
		status, reason, why = "failed", "model_error", &failed{"model_error", clip(modelFailed+r.lastErr, 2000)}
		if s.expired(s.session.State().Model.Provider) {
			reason = "credentials_expired"
		}
	}
	s.write("agent_settled", struct {
		Aborted bool `json:"aborted"`
	}{status == "cancelled" || status == "stopped"})
	var text *string
	if last := lastAnswer(s.session.Messages()); last != "" {
		text = &last
	}
	took := max(0, time.Since(r.began).Milliseconds())
	s.write("result", struct {
		Agent    string  `json:"agent_id"`
		Status   string  `json:"status"`
		Reason   string  `json:"stop_reason"`
		Failure  *failed `json:"failure"`
		Session  string  `json:"session_id"`
		Text     *string `json:"text"`
		Usage    totals  `json:"usage"`
		Duration int64   `json:"duration_ms"`
		Turns    int     `json:"turns"`
	}{"main", status, reason, why, s.session.State().SessionID, text, s.total, took, r.turns})
	s.log.info("run settled", fields{
		"status": status, "stop_reason": reason, "turns": r.turns, "duration_ms": took, "cost_usd": s.total.Cost.Total,
	})
}

// expired reports whether the credentials of a provider named a time that is over.
func (s *server) expired(provider string) bool {
	at := s.credentials[provider]
	return !at.IsZero() && !time.Now().Before(at)
}

// lastAnswer returns the text of the last answer of the model. An answer without text that did not end by itself does
// not count: it was cut off, or only called tools.
func lastAnswer(messages []json.RawMessage) string {
	for _, raw := range slices.Backward(messages) {
		var m message
		if json.Unmarshal(raw, &m) != nil || m.Role != roleAssistant {
			continue
		}
		text := strings.TrimSpace(joinTexts(m.Content, ""))
		if text != "" || m.StopReason == "stop" {
			return text
		}
	}
	return ""
}

func (s *server) traceCompaction(result json.RawMessage) {
	if s.tracer == nil {
		return
	}
	var r struct {
		Before float64  `json:"tokensBefore"`
		After  *float64 `json:"estimatedTokensAfter"`
	}
	if json.Unmarshal(result, &r) != nil || len(result) == 0 || string(result) == "null" {
		s.tracer.compacting = time.Time{}
		return
	}
	after := -1.0
	if r.After != nil {
		after = max(0, *r.After)
	}
	s.tracer.compacted(s.above(), s.session.State().SessionID, r.Before, after)
}

// above is the span under which a run works: that of the caller who started it.
func (s *server) above() trace {
	if s.work.id != "" {
		return s.work.above()
	}
	return s.at.above()
}

// RequestHeaders returns the headers that a model request carries, so that the caller finds it again (D4). The session
// calls it once for every request, right before the request goes out.
func (l *Link) RequestHeaders() map[string]string {
	s := l.s
	s.mu.Lock()
	defer s.mu.Unlock()
	above := s.above()
	var at trace
	if s.tracer != nil {
		at = s.tracer.request(above)
	} else {
		at = above.child()
	}
	s.log.write("debug", "model request", fields{"request_span_id": at.span, "parent_span_id": at.parent})
	headers := map[string]string{"traceparent": at.header()}
	if s.conf.RequestID != "" {
		headers["x-request-id"] = s.conf.RequestID
	}
	return headers
}

// Log writes a line into the log of the program (D4). The secrets of the caller are taken out of it.
func (l *Link) Log(level, msg string, more map[string]any) {
	if !slices.Contains([]string{"debug", "info", "warn", "error"}, level) {
		level = "info"
	}
	l.s.log.write(level, msg, more)
}

const removedSecret = "secret value removed from a protocol record"

// write sends one record. Every record but a response gets the next number. The caller holds mu, so the numbers rise
// in the order of the lines.
func (s *server) write(kind string, v any) {
	raw, err := encode(v)
	if err != nil {
		s.log.error("record not sent", fields{"record_type": kind, "err": err})
		return
	}
	s.writeRaw(kind, raw)
}

// writeRaw is write for a JSON object on one line.
func (s *server) writeRaw(kind string, raw []byte) {
	if s.broken != nil {
		return
	}
	line := append([]byte(`{"type":`), strconv.Quote(kind)...) // the names of records are plain words
	if kind != "response" {
		s.seq++
		line = strconv.AppendInt(append(line, `,"seq":`...), s.seq, 10)
	}
	if len(raw) > 2 {
		line = append(append(line, ','), raw[1:]...)
	} else {
		line = append(line, '}')
	}
	if !utf8.Valid(line) {
		line = bytes.ToValidUTF8(line, []byte("\uFFFD"))
	}
	line, found := s.secrets.redactJSON(line)
	if found {
		s.log.warn(removedSecret, fields{"record_type": kind})
	}
	if _, err := s.out.Write(append(line, '\n')); err != nil {
		s.broken = err
		s.stop()
	}
}
