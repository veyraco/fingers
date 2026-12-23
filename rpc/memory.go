package rpc

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The memory of the caller. This program has no address and no key of it: every question goes to the caller as a
// memory_request, and the caller asks the memory with its own rights. The questions never say whose memory is meant.
// Memory is a help and never a condition: without an answer in time the run goes on.

// ErrNoMemory means that the caller offers no memory, or that it gave no useful answer in time.
var ErrNoMemory = errors.New("rpc: no memory")

const (
	contextTimeout  = 3 * time.Second // the first model call waits for it
	memoryTimeout   = 10 * time.Second
	eventsTimeout   = 5 * time.Second
	leastBudget     = 50 // tokens; the memory gives nothing for less
	maxMemoryText   = 20000
	maxMemoryItem   = 8000
	maxRecall       = 20
	defaultRecall   = 8
	outcomeOfTask   = "outcome"
	memoryShutDown  = "closed"
	memoryNoAnswer  = "timeout"
	memoryCancelled = "aborted"
	memoryBadAnswer = "invalid_response"
)

// memoryAnswer is what came back for a memory_request: data, or the code of what went wrong.
type memoryAnswer struct {
	data   json.RawMessage
	failed string
}

// askMemory sends one question to the caller and waits for its answer.
func (s *server) askMemory(ctx context.Context, op string, body any, timeout time.Duration) (json.RawMessage, error) {
	raw, err := encode(body)
	if err != nil {
		return nil, err
	}
	answer := make(chan memoryAnswer, 1)
	s.mu.Lock()
	if s.closing || ctx.Err() != nil {
		s.mu.Unlock()
		return nil, s.noMemory(memoryShutDown)
	}
	s.memoryRequests++
	id := fmt.Sprintf("memreq_%d", s.memoryRequests)
	s.waiting[id] = answer
	s.log.info("memory request", fields{"memory_request_id": id, "op": op})
	s.write("memory_request", struct {
		ID      string          `json:"id"`
		Op      string          `json:"op"`
		Body    json.RawMessage `json:"body"`
		Timeout int64           `json:"timeout_ms"`
	}{id, op, raw, timeout.Milliseconds()})
	s.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	late := memoryAnswer{failed: memoryNoAnswer}
	select {
	case a := <-answer:
		return s.memoryData(a)
	case <-timer.C:
	case <-ctx.Done():
		late.failed = memoryCancelled
	}
	s.answerMemory(id, late) // nothing happens when an answer came at the same moment
	return s.memoryData(<-answer)
}

func (s *server) memoryData(a memoryAnswer) (json.RawMessage, error) {
	if a.failed != "" {
		return nil, s.noMemory(a.failed)
	}
	return a.data, nil
}

// answerMemory gives a waiting question its answer. It returns false when nobody waits.
func (s *server) answerMemory(id string, a memoryAnswer) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer, ok := s.waiting[id]
	if ok {
		delete(s.waiting, id)
		answer <- a
	}
	return ok
}

// noMemory tells the person who watches, once in the life of the process.
func (s *server) noMemory(code string) error {
	s.log.warn("memory unavailable; continuing without it", fields{"code": code})
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.memoryNotice || code == memoryNoAnswer { // PROOF 25: the notice comes again and again
		s.memoryNotice = true
		s.notice("warn", "memory_unavailable", "The memory is unavailable; the run continues without it.")
	}
	return fmt.Errorf("%w: %s", ErrNoMemory, code)
}

// origin is what a piece of work belongs to, for the memory.
type origin struct {
	App  string `json:"app"`
	Type string `json:"type"`
	ID   string `json:"id"`
}

func (s *server) origin() origin {
	if s.conf.RunID != "" {
		return origin{"hands", "run", s.conf.RunID}
	}
	return origin{"fingers", "session", s.session.State().SessionID}
}

// contextOf returns the memory for a task. kept is what the conversation has already: it is asked for once and then
// stays the same, so that the prompt cache holds. The memory of another run is never used.
func (s *server) contextOf(ctx context.Context, task string, kept *Memory) *Memory {
	if !s.conf.MemoryRelay {
		return nil
	}
	if kept != nil && kept.Key == s.memoryKey {
		return kept
	}
	if task = strings.TrimSpace(task); task == "" || s.conf.MemoryBudget < leastBudget {
		return nil
	}
	data, err := s.askMemory(ctx, "context", struct {
		Task   string `json:"task"`
		Tokens int    `json:"max_tokens"`
		Format string `json:"format"`
		Run    origin `json:"run_ref"`
	}{clip(task, maxMemoryText), s.conf.MemoryBudget, "markdown", s.origin()}, contextTimeout)
	if err != nil {
		return nil
	}
	var answer struct {
		Context *string `json:"context"`
		Tokens  float64 `json:"tokens"`
	}
	if json.Unmarshal(data, &answer) != nil || answer.Context == nil {
		_ = s.noMemory(memoryBadAnswer)
		return nil
	}
	return &Memory{Key: s.memoryKey, Text: *answer.Context, Tokens: int(answer.Tokens)}
}

// MemoryKey returns whose memory Recall and Remember use (D4). See Recall for what the Host does with it.
func (l *Link) MemoryKey() string { return l.s.memoryKey }

// Recall searches the memory of the caller (D4); limit is the largest number of items, and 0 means the usual one. The
// error wraps ErrNoMemory, or it is that of ctx.
//
// The Host writes whose memory it was into every result of a tool that uses Recall or Remember, before it records it:
// the member owner of the details, with the value of MemoryKey. When the session comes back in a checkpoint, a result
// without it counts as that of another run and is taken out.
func (l *Link) Recall(ctx context.Context, query string, limit int) ([]MemoryItem, error) {
	s := l.s
	if !s.conf.MemoryRelay {
		return nil, ErrNoMemory
	}
	data, err := s.askMemory(ctx, "recall", struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}{clip(query, maxMemoryItem), max(1, min(cmp.Or(limit, defaultRecall), maxRecall))}, memoryTimeout)
	if err != nil {
		return nil, cmp.Or(ctx.Err(), err)
	}
	var answer struct {
		Data []json.RawMessage `json:"data"`
	}
	if json.Unmarshal(data, &answer) != nil || answer.Data == nil {
		return nil, s.noMemory(memoryBadAnswer)
	}
	items := []MemoryItem{}
	for _, raw := range answer.Data {
		item := MemoryItem{Kind: "fact"}
		if json.Unmarshal(raw, &item) == nil && item.Text != "" { // one bad item does not spoil the others
			items = append(items, item)
		}
	}
	return items, nil
}

// Remember saves one item in the memory of the caller (D4). kind is fact, preference, procedure or episode. mergedInto
// is the item that has it now when the memory knew it already. The errors are those of Recall.
func (l *Link) Remember(ctx context.Context, kind, text string) (id, mergedInto string, err error) {
	s := l.s
	if !s.conf.MemoryRelay {
		return "", "", ErrNoMemory
	}
	data, err := s.askMemory(ctx, "remember", struct {
		Type string   `json:"type"`
		Text string   `json:"text"`
		Refs []origin `json:"refs"`
	}{kind, clip(text, maxMemoryItem), []origin{s.origin()}}, memoryTimeout)
	if err != nil {
		return "", "", cmp.Or(ctx.Err(), err)
	}
	var answer struct {
		ID         string `json:"id"`
		MergedInto string `json:"merged_into"`
	}
	if json.Unmarshal(data, &answer) != nil || answer.ID == "" {
		return "", "", s.noMemory(memoryBadAnswer)
	}
	return answer.ID, answer.MergedInto, nil
}

// reportOutcome tells the memory how a run went. The id of the event is the same however often it is sent.
func (s *server) reportOutcome(messages []json.RawMessage) {
	if !s.conf.MemoryRelay {
		return
	}
	var last *message
	for _, raw := range messages {
		var m message
		if json.Unmarshal(raw, &m) == nil && m.Role == roleAssistant {
			last = &m
		}
	}
	if last == nil {
		return
	}
	s.mu.Lock()
	task := strings.TrimSpace(s.task)
	s.task = ""
	s.mu.Unlock()
	var parts []string
	if task != "" {
		parts = append(parts, "Task: "+task)
	}
	if result := strings.TrimSpace(joinTexts(last.Content, "\n")); result != "" {
		parts = append(parts, "Result: "+result)
	}
	type status struct {
		Status string `json:"status"`
	}
	outcome := status{"succeeded"}
	switch last.StopReason {
	case stopAborted:
		outcome.Status = "abandoned"
	case stopError:
		outcome.Status = "failed"
	}
	type event struct {
		ID      string `json:"id"`
		Kind    string `json:"kind"`
		At      string `json:"at"`
		Text    string `json:"text,omitempty"`
		Ref     origin `json:"ref"`
		Outcome status `json:"outcome"`
	}
	from := s.origin()
	_, es := s.session.Snapshot()
	body := struct {
		Events []event `json:"events"`
	}{[]event{{
		ID: from.ID + ":" + leafOf(ordered(es)) + ":" + outcomeOfTask, Kind: outcomeOfTask,
		At: time.Now().UTC().Format("2006-01-02T15:04:05Z"), Text: clip(strings.Join(parts, "\n\n"), maxMemoryText),
		Ref: from, Outcome: outcome,
	}}}
	_, _ = s.askMemory(s.life, "events", body, eventsTimeout) // a failure is noted there
}
