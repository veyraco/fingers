package geminigenerate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/internal/served"
	"github.com/veyraco/fingers/dialect/sse"
)

// NewReader returns the reader of one stream. No switch of the model record changes the stream.
func (Family) NewReader(dialect.ModelRecord) dialect.StreamReader {
	r := &reader{}
	r.onEvent = r.event
	return r
}

// reader decodes the stream. Every event is a whole response with the next parts; a function call arrives whole in one
// part. The answer is over with the event that holds finishReason, and only then are its calls ended.
type reader struct {
	split   sse.Splitter
	onEvent func(sse.Event)
	emit    func(dialect.Event) // set while Feed runs

	calls int
	heard dialect.Served
	done  bool
	err   error
}

// Feed implements dialect.StreamReader. The first error stays.
func (r *reader) Feed(chunk []byte, emit func(dialect.Event)) error {
	if r.err != nil {
		return r.err
	}
	r.emit = emit
	err := r.split.Feed(chunk, r.onEvent)
	r.emit = nil
	if r.err == nil && err != nil {
		r.err = fmt.Errorf("geminigenerate: %w", err)
	}
	return r.err
}

// Complete implements dialect.StreamReader.
func (r *reader) Complete() bool { return r.done && r.err == nil }

// Served implements dialect.ServedReader.
func (r *reader) Served() dialect.Served { return r.heard }

type response struct {
	Candidates []struct {
		Index   int `json:"index"`
		Content struct {
			Parts []part `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	UsageMetadata *struct {
		Prompt      uint64 `json:"promptTokenCount"`
		Cached      uint64 `json:"cachedContentTokenCount"`
		Candidates  uint64 `json:"candidatesTokenCount"`
		ToolPrompt  uint64 `json:"toolUsePromptTokenCount"`
		Thoughts    uint64 `json:"thoughtsTokenCount"`
		ServiceTier string `json:"serviceTier"`
	} `json:"usageMetadata"`
	ModelVersion string `json:"modelVersion"`
	ResponseID   string `json:"responseId"`
	Error        *struct {
		Status string `json:"status"`
	} `json:"error"`
}

type part struct {
	Text             string `json:"text"`
	Thought          bool   `json:"thought"`
	ThoughtSignature string `json:"thoughtSignature"`
	FunctionCall     *struct {
		ID   string          `json:"id"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"functionCall"`
}

func (r *reader) event(e sse.Event) {
	data := bytes.TrimSpace(e.Data)
	if r.err != nil || r.done || len(data) == 0 || data[0] != '{' {
		return
	}
	var in response
	if err := json.Unmarshal(data, &in); err != nil {
		r.err = &dialect.StreamError{Fault: dialect.FaultRetry, Detail: "an event is not JSON"}
		return
	}
	if in.Error != nil {
		r.err = streamError(in.Error.Status, data)
		return
	}
	if in.ModelVersion != "" {
		r.heard = served.Model(r.heard, []byte(in.ModelVersion)) // before the count, whose event carries it
	}
	reason := ""
	for _, c := range in.Candidates {
		if c.Index != 0 {
			continue // one answer is asked for
		}
		for _, p := range c.Content.Parts {
			r.part(p, in.ResponseID)
		}
		reason = c.FinishReason
	}
	if u := in.UsageMetadata; u != nil {
		if u.ServiceTier != "" && u.ServiceTier != "unspecified" {
			r.heard.Tier = served.Tier(r.heard.Tier, []byte(u.ServiceTier))
		}
		cached := min(u.Cached, u.Prompt)
		r.emit(dialect.Event{Kind: dialect.EventUsage, Usage: dialect.Usage{
			Input:       u.Prompt - cached + u.ToolPrompt,
			CachedInput: cached,
			Output:      u.Candidates + u.Thoughts,
			Reasoning:   u.Thoughts,
		}})
	}
	switch {
	case reason != "" && reason != "FINISH_REASON_UNSPECIFIED":
		r.end(stopOf(reason))
	case len(in.Candidates) == 0 && in.PromptFeedback.BlockReason != "":
		r.end(dialect.StopRefused) // the provider's filter stopped the request itself
	}
}

// part gives out one part. A signature can stand on a part with an empty text, at the end of an answer.
func (r *reader) part(p part, response string) {
	var signature []byte
	if p.ThoughtSignature != "" {
		signature = []byte(p.ThoughtSignature)
	}
	switch {
	case p.FunctionCall != nil:
		id := p.FunctionCall.ID
		if id == "" {
			id = madeID + response + "-" + strconv.Itoa(r.calls)
		}
		args := []byte(p.FunctionCall.Args)
		if len(args) == 0 || string(args) == "null" {
			args = []byte("{}")
		}
		r.emit(dialect.Event{Kind: dialect.EventToolCallStart, Index: r.calls,
			CallID: []byte(id), Tool: []byte(p.FunctionCall.Name), Opaque: signature})
		r.emit(dialect.Event{Kind: dialect.EventToolCallArgs, Index: r.calls, Text: args})
		r.calls++
	case p.Thought:
		r.emit(dialect.Event{Kind: dialect.EventReasoning, Text: []byte(p.Text), Opaque: signature})
	case p.Text != "" || signature != nil:
		r.emit(dialect.Event{Kind: dialect.EventTextDelta, Text: []byte(p.Text), Opaque: signature})
	}
}

// end finishes the answer. Its calls are ended only when the model stopped by itself.
func (r *reader) end(stop dialect.StopReason) {
	r.done = true
	if stop == dialect.StopEnd && r.calls > 0 {
		stop = dialect.StopToolCalls
		for i := range r.calls {
			r.emit(dialect.Event{Kind: dialect.EventToolCallEnd, Index: i})
		}
	}
	r.emit(dialect.Event{Kind: dialect.EventStop, Stop: stop})
}

// stopOf maps the provider's reason to stop. Every reason of a safety filter is a refusal.
func stopOf(reason string) dialect.StopReason {
	switch reason {
	case "STOP":
		return dialect.StopEnd
	case "MAX_TOKENS", "CONTINUATION":
		return dialect.StopMaxOutput
	case "SAFETY", "RECITATION", "LANGUAGE", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY",
		"IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION", "ESCALATION", "PUP_LIMITED_DISABLED":
		return dialect.StopRefused
	case "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL", "TOO_MANY_TOOL_CALLS", "MISSING_THOUGHT_SIGNATURE",
		"MALFORMED_RESPONSE":
		return dialect.StopFailed
	}
	return dialect.StopOther
}

// streamError turns an error inside the stream into the error of the reader. The detail is the status and nothing else:
// the message can name the model or repeat a part of the conversation. INTERNAL is a fault inside the provider, so it is
// one to repeat unless the text speaks of a limit of the account or of a conversation that is too long.
func streamError(status string, data []byte) *dialect.StreamError {
	text := string(data)
	switch status {
	case "INTERNAL":
		text = "internal error: " + text
	case "UNAVAILABLE":
		text = "service unavailable, overloaded: " + text
	}
	if !isStatus(status) {
		status = "error without a status"
	}
	return &dialect.StreamError{Fault: dialect.Classify(text), Detail: status}
}

// isStatus reports whether s looks like the name of a status.
func isStatus(s string) bool {
	for _, c := range []byte(s) {
		if (c < 'A' || c > 'Z') && c != '_' {
			return false
		}
	}
	return 0 < len(s) && len(s) <= 48
}
