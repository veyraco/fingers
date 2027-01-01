package openairesponses

import (
	"bytes"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/internal/served"
	"github.com/veyraco/fingers/dialect/sse"
)

// NewReader returns the reader of one answer (FG31).
//
// The events come in the order of the stream:
//
//   - A tool call starts when its id and its name are known. Its index counts the calls of the answer from 0.
//   - A reasoning item with sealed content comes, when the item is done, as one event with Opaque and no text: the
//     whole item, without its spaces. The summary of the reasoning comes as text before it.
//   - "response.completed" and "response.incomplete" give, in this order: the count, the ends of the tool calls, the
//     stop. Nothing behind them, or behind an error, is read.
//
// A call that the answer did not finish has a start and no end (DV-17). That is every call of an answer that failed or
// was cut for another reason than its largest output, and there every call that is not done, that the provider calls
// incomplete or whose arguments are not one JSON object.
//
// With Switches.ToolsAsNamespaces the start of a call carries the namespace the provider names for it.
//
// With Switches.NoMaxOutput the request says no largest output, so the reader holds the answer to ModelRecord.MaxOutput
// itself, where that is not 0. Text, refusal, reasoning text and arguments count, by their decoded bytes, four to a
// token; sealed reasoning is not counted. What is past the limit is dropped, cut between two characters, and so is every
// item after it: a call that the cut reached has no end. The stream is still read to its end. Only then, on
// "response.completed", the answer stops as one that reached its largest output; without that event it is broken, as
// always.
//
// Events of a type that this family does not know are passed over. The reader is a dialect.ServedReader: who serves is
// what "model" and "service_tier" of the response say; the last statement counts.
func (Family) NewReader(m dialect.ModelRecord) dialect.StreamReader {
	r := &reader{namespaces: m.Switches.ToolsAsNamespaces}
	if m.Switches.NoMaxOutput && m.MaxOutput > 0 {
		r.limited, r.left = true, uint64(m.MaxOutput)*bytesPerToken
	}
	r.onEvent = r.event
	return r
}

// bytesPerToken is the estimate by which the reader counts an answer that it holds to a largest output itself.
const bytesPerToken = 4

type reader struct {
	split   sse.Splitter
	onEvent func(sse.Event)
	emit    func(dialect.Event) // set while Feed runs

	calls   []call
	usage   dialect.Usage
	heard   dialect.Served // who serves the answer, as far as the stream has said
	refused bool           // the model wrote a refusal in place of an answer
	text    []byte         // the last string with escapes

	namespaces bool   // calls carry their namespace
	limited    bool   // the reader holds the answer to its largest output
	left       uint64 // the bytes the answer may still hold, when limited
	over       bool   // something was dropped

	stopped bool // the response ended with its count and its stop
	err     error
}

// call is one tool call of the answer.
type call struct {
	output     uint64 // the provider's index of the item
	id         []byte
	name       []byte
	namespace  []byte // of the provider; kept only under Switches.ToolsAsNamespaces
	arguments  []byte
	started    bool
	done       bool
	incomplete bool
}

// Feed implements dialect.StreamReader. After an error every call returns that error.
func (r *reader) Feed(chunk []byte, emit func(dialect.Event)) error {
	if r.err != nil {
		return r.err
	}
	r.emit = emit
	err := r.split.Feed(chunk, r.onEvent)
	r.emit = nil
	if r.err == nil && err != nil {
		r.err = fmt.Errorf("openairesponses: %w", err)
	}
	return r.err
}

// Complete implements dialect.StreamReader.
func (r *reader) Complete() bool { return r.stopped && r.err == nil }

// Served implements dialect.ServedReader.
func (r *reader) Served() dialect.Served { return r.heard }

// fields are the members of one event that the reader reads, as they are written; nil where there is none.
type fields struct {
	kind, response, output, item, delta, summary, failure, code []byte
}

// event reads one server-sent event.
func (r *reader) event(e sse.Event) {
	if r.err != nil || r.stopped {
		return
	}
	data := bytes.TrimSpace(e.Data)
	if len(data) == 0 || string(data) == "[DONE]" {
		return
	}
	var f fields
	c := cursor{b: data}
	if !c.open('{') {
		r.malformed()
		return
	}
	for {
		name, ok := c.key()
		if !ok {
			break
		}
		switch value := c.skip(); string(name) {
		case "type":
			f.kind = value
		case "response":
			f.response = value
		case "output_index":
			f.output = value
		case "item":
			f.item = value
		case "delta":
			f.delta = value
		case "summary_index":
			f.summary = value
		case "error":
			f.failure = value
		case "code":
			f.code = value
		}
	}
	if c.bad || c.peek() != 0 {
		r.malformed()
		return
	}
	r.dispatch(e.Name, data, f)
}

func (r *reader) dispatch(name string, data []byte, f fields) {
	if word, ok := inside(f.kind); ok {
		name = string(word)
	} else if len(f.failure) > 0 && string(f.failure) != "null" {
		name = "error"
	}
	if len(f.response) > 0 {
		r.hear(f.response) // before the events, so that who serves comes out with them
	}
	if r.over && (name == "response.output_item.added" || name == "response.output_item.done") {
		return // behind the cut
	}
	switch name {
	case "response.output_item.added":
		if string(member(f.item, "type")) == `"function_call"` {
			r.start(r.call(f.output, f.item))
		}
	case "response.function_call_arguments.delta":
		if text := r.str(f.delta); len(text) > 0 {
			if !r.over {
				r.arguments(r.call(f.output, nil), text)
			}
		}
	case "response.output_item.done":
		r.done(f.output, f.item)
	case "response.output_text.delta":
		r.words(dialect.EventTextDelta, r.str(f.delta))
	case "response.refusal.delta":
		r.refused = true
		r.words(dialect.EventTextDelta, r.str(f.delta))
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		r.words(dialect.EventReasoning, r.str(f.delta))
	case "response.reasoning_summary_part.added":
		if n, ok := number(f.summary); ok && n > 0 {
			r.words(dialect.EventReasoning, []byte("\n\n"))
		}
	case "response.completed":
		r.count(member(f.response, "usage"))
		if r.over {
			r.cut([]byte(`"max_output_tokens"`))
		} else {
			r.complete()
		}
	case "response.incomplete":
		r.count(member(f.response, "usage"))
		r.cut(member(member(f.response, "incomplete_details"), "reason"))
	case "response.failed":
		// Only the error is read: the rest of the response repeats the request.
		r.count(member(f.response, "usage"))
		r.fail(member(f.response, "error"), nil)
	case "error":
		if len(f.failure) > 0 && f.failure[0] == '{' {
			r.fail(f.failure, nil)
		} else {
			r.fail(data, f.code)
		}
	}
}

// words sends a piece of answer text or of reasoning text.
func (r *reader) words(kind dialect.EventKind, text []byte) {
	if text = r.fit(text); len(text) > 0 {
		r.emit(dialect.Event{Kind: kind, Text: text})
	}
}

// fit returns the part of a piece of the answer that its largest output leaves room for: all of it when the reader does
// not hold the answer to a limit, nothing once something was dropped.
func (r *reader) fit(text []byte) []byte {
	switch {
	case !r.limited:
		return text
	case r.over:
		return nil
	case uint64(len(text)) <= r.left:
		r.left -= uint64(len(text))
		return text
	}
	n := int(r.left)
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	r.over = true
	return text[:n]
}

// hear keeps what the response says about who serves the answer.
func (r *reader) hear(response []byte) {
	if name, ok := inside(member(response, "model")); ok {
		r.heard = served.Model(r.heard, r.unescape(name))
	}
	if word, ok := inside(member(response, "service_tier")); ok {
		r.heard.Tier = served.Tier(r.heard.Tier, r.unescape(word))
	}
}

// call returns the index of the call that the item at output belongs to, a new one for a new item. item is the item,
// nil when the event does not carry it.
func (r *reader) call(output, item []byte) int {
	n, _ := number(output)
	at := slices.IndexFunc(r.calls, func(c call) bool { return c.output == n })
	if at < 0 {
		r.calls = append(r.calls, call{output: n})
		at = len(r.calls) - 1
	}
	c := &r.calls[at]
	if len(c.id) == 0 {
		c.id = slices.Clone(r.str(member(item, "call_id")))
	}
	if len(c.name) == 0 {
		c.name = slices.Clone(r.str(member(item, "name")))
	}
	if r.namespaces && len(c.namespace) == 0 {
		c.namespace = slices.Clone(r.str(member(item, "namespace")))
	}
	return at
}

// start starts a call when its id and its name are known, with the arguments that came before.
func (r *reader) start(i int) {
	c := &r.calls[i]
	if c.started || len(c.id) == 0 || len(c.name) == 0 {
		return
	}
	c.started = true
	r.emit(dialect.Event{Kind: dialect.EventToolCallStart, Index: i, CallID: c.id, Tool: c.name, Namespace: c.namespace})
	if len(c.arguments) > 0 {
		r.emit(dialect.Event{Kind: dialect.EventToolCallArgs, Index: i, Text: c.arguments})
	}
}

// arguments adds a piece of arguments to a call.
func (r *reader) arguments(i int, text []byte) {
	if text = r.fit(text); len(text) == 0 {
		return
	}
	c := &r.calls[i]
	c.arguments = append(c.arguments, text...)
	if c.started {
		r.emit(dialect.Event{Kind: dialect.EventToolCallArgs, Index: i, Text: text})
	}
}

// done reads an item that is finished: a call, or the sealed reasoning. The item of "added" may be incomplete, so the
// sealed content is taken from here only.
func (r *reader) done(output, item []byte) {
	switch string(member(item, "type")) {
	case `"function_call"`:
		i := r.call(output, item)
		r.start(i)
		if len(r.calls[i].arguments) == 0 {
			if text := r.str(member(item, "arguments")); len(text) > 0 {
				r.arguments(i, text)
			}
		}
		if r.over {
			return // the cut reached its arguments
		}
		r.calls[i].done = true
		r.calls[i].incomplete = string(member(item, "status")) == `"incomplete"`
	case `"reasoning"`:
		if isSealed(item) {
			r.emit(dialect.Event{Kind: dialect.EventReasoning, Opaque: appendCompact(nil, item)})
		}
	}
}

// complete ends an answer that the model finished: every call that started ends.
func (r *reader) complete() {
	reason := dialect.StopEnd
	if r.refused {
		reason = dialect.StopRefused
	}
	for i := range r.calls {
		if r.calls[i].started {
			reason = dialect.StopToolCalls
			r.emit(dialect.Event{Kind: dialect.EventToolCallEnd, Index: i})
		}
	}
	r.stop(reason)
}

// cut ends an answer that the provider did not let finish. why is the reason as it is written.
func (r *reader) cut(why []byte) {
	reason := dialect.StopOther
	switch string(why) {
	case `"max_output_tokens"`:
		reason = dialect.StopMaxOutput
		for i := range r.calls {
			if c := &r.calls[i]; c.started && c.done && !c.incomplete && isObject(c.arguments) {
				r.emit(dialect.Event{Kind: dialect.EventToolCallEnd, Index: i})
			}
		}
	case `"content_filter"`:
		reason = dialect.StopRefused
	case `"reasoning_deadline_exceeded"`:
		reason = dialect.StopTimeLimit
	}
	r.stop(reason)
}

func (r *reader) stop(reason dialect.StopReason) {
	r.stopped = true
	r.emit(dialect.Event{Kind: dialect.EventStop, Stop: reason})
}

// count reads the usage of the response. The provider's input holds what it read from its cache and what it wrote to
// it.
func (r *reader) count(usage []byte) {
	var u dialect.Usage
	in := member(usage, "input_tokens_details")
	input, _ := number(member(usage, "input_tokens"))
	u.CachedInput, _ = number(member(in, "cached_tokens"))
	u.CacheWrite, _ = number(member(in, "cache_write_tokens"))
	u.Output, _ = number(member(usage, "output_tokens"))
	u.Reasoning, _ = number(member(member(usage, "output_tokens_details"), "reasoning_tokens"))
	if known := u.CachedInput + u.CacheWrite; input > known {
		u.Input = input - known
	}
	if u != r.usage {
		r.usage = u
		r.emit(dialect.Event{Kind: dialect.EventUsage, Usage: u})
	}
}

// number returns a value that is a number and not negative.
func number(value []byte) (uint64, bool) {
	c := cursor{b: value}
	return c.number()
}

// str returns the text of a value that is a string, nil for another value. The result is valid until the next call.
func (r *reader) str(value []byte) []byte {
	raw, ok := inside(value)
	if !ok {
		return nil
	}
	return r.unescape(raw)
}

// unescape returns the text of the inside of a JSON string. The result is valid until the next call.
func (r *reader) unescape(raw []byte) []byte {
	if bytes.IndexByte(raw, '\\') < 0 {
		return raw
	}
	r.text = appendUnescaped(r.text[:0], raw)
	return r.text
}

// malformed ends the reading of a stream that holds something else than JSON: it was damaged on its way.
func (r *reader) malformed() {
	r.err = &dialect.StreamError{Fault: dialect.FaultRetry, Detail: "a chunk is not JSON"}
}

// fail ends the reading with the error a provider sent. raw is the JSON that holds the error. code is the error's code
// where raw is a whole event, else nil.
//
// Only the error's type, code and message are classified: what else stands beside them, such as the number of the event
// in the stream, can look like an HTTP status.
//
// The detail holds the error's type and code only, and only when they look like names: the message of an error can name
// the model or repeat a part of the conversation.
func (r *reader) fail(raw, code []byte) {
	detail, status, text := "", "", []byte("{")
	for _, key := range [...]string{"type", "code", "message"} {
		value := member(raw, key)
		if key == "code" && code != nil {
			value = code
		}
		// "error" is the type of the event, not of the error.
		if len(value) == 0 || key == "type" && string(value) == `"error"` {
			continue
		}
		text = append(append(append(append(text, '"'), key...), `":`...), value...)
		text = append(text, ',')
		if key == "message" {
			continue // it never goes into the detail
		}
		word := string(bytes.Trim(value, `"`))
		if !isWord(word) {
			continue
		}
		if detail != "" {
			detail += ", "
		}
		detail += key + " " + word
		if key == "code" && len(word) == 3 && (word[0] == '4' || word[0] == '5') {
			status = word + " " // an HTTP status, which dialect.Classify reads at the start
		}
	}
	if detail == "" {
		detail = "without a type or a code"
	}
	r.err = &dialect.StreamError{Fault: dialect.Classify(status + string(text) + "}"), Detail: detail}
}

// isWord reports whether s looks like the name of an error or like a number.
func isWord(s string) bool {
	for i := range len(s) {
		c := s[i]
		if !isDigit(c) && (c|0x20 < 'a' || c|0x20 > 'z') && c != '_' && c != '-' && c != '.' {
			return false
		}
	}
	return 0 < len(s) && len(s) <= 48 && s != "null"
}
