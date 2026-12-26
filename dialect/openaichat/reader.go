package openaichat

import (
	"bytes"
	"fmt"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/internal/served"
	"github.com/veyraco/fingers/dialect/sse"
)

// NewReader returns the reader of one answer (FG31).
//
// The events come in the order of the stream:
//
//   - A tool call starts when its id and its name are known. Its index counts the calls of the answer from 0.
//   - With the provider's reason to stop come, in this order: what goes back with the reasoning, as one event with
//     Opaque and no text; the ends of the tool calls; the stop. Text and calls that a stream sends after that are not
//     read.
//   - Every EventUsage holds the whole count so far, so the last one counts. Most providers send it after the stop: read
//     the stream to its end.
//
// A call that the answer did not finish has a start and no end (DV-17). That is every call whose arguments are not one
// whole JSON object when the answer was cut at its largest output, and every call of an answer that ended for any
// reason but its own end or its calls. When the model says that it is done, a call ends whatever its arguments are:
// they are the model's mistake, and the check of the arguments tells it so.
//
// The size of the answer is known to end at the reason to stop: Complete is true from there on, unless an error follows.
//
// The reader is a dialect.ServedReader. Who serves is what the chunks say in "model" and "service_tier", also the chunks
// behind the stop and the chunk of an error; the last statement counts.
func (Family) NewReader(m dialect.ModelRecord) dialect.StreamReader {
	r := &reader{field: m.Switches.ReasoningField, priced: m.Switches.CostInUsage}
	r.onEvent = r.event
	return r
}

// reader reads the chunks of a stream where they stand. It allocates for a new tool call and when a buffer grows, never
// for an event.
type reader struct {
	split   sse.Splitter
	onEvent func(sse.Event)
	emit    func(dialect.Event) // set while Feed runs

	field   string // the reasoning field of the record, empty when it names none
	thought string // the field to send the reasoning back in, empty before the first reasoning
	details detailList
	calls   []call
	priced  bool // the record says that the usage holds the cost (Switches.CostInUsage)
	usage   dialect.Usage
	heard   dialect.Served // who serves the answer, as far as the stream has said
	refused bool           // the model wrote a refusal in place of an answer
	text    []byte         // the last string with escapes

	stopped bool // the provider said why the answer ended
	done    bool // the stream said that nothing follows
	err     error
}

// call is one tool call of the answer.
type call struct {
	number  int // the provider's index, -1 when it gives none
	id      []byte
	name    []byte
	started bool
	waiting []byte // arguments that came before the id or the name
	shape   shape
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
		r.err = fmt.Errorf("openaichat: %w", err)
	}
	return r.err
}

// Complete implements dialect.StreamReader. A stream of this format ends an answer with a reason to stop; the line
// "[DONE]" behind it adds nothing, and some providers leave it out.
func (r *reader) Complete() bool { return r.stopped && r.err == nil }

// Served implements dialect.ServedReader.
func (r *reader) Served() dialect.Served { return r.heard }

// hear keeps what a chunk says about who serves the answer. model and tier are values as they are written, nil when the
// chunk has none.
func (r *reader) hear(model, tier []byte) {
	if name, ok := inside(model); ok {
		r.heard = served.Model(r.heard, r.unescape(name))
	}
	if word, ok := inside(tier); ok {
		r.heard.Tier = served.Tier(r.heard.Tier, r.unescape(word))
	}
}

// event reads one server-sent event: one chunk of the answer, or an error.
func (r *reader) event(e sse.Event) {
	if r.err != nil || r.done {
		return
	}
	data := bytes.TrimSpace(e.Data)
	if len(data) == 0 {
		return
	}
	if string(data) == "[DONE]" {
		r.done = true
		return
	}
	c := cursor{b: data}
	var choices, usage, failure, model, tier []byte
	if !c.open('{') {
		r.malformed()
		return
	}
	for {
		name, ok := c.key()
		if !ok {
			break
		}
		value := c.skip()
		switch string(name) {
		case "choices":
			choices = value
		case "usage":
			usage = value
		case "model":
			model = value
		case "service_tier":
			tier = value
		case "error":
			if string(value) != "null" {
				failure = value
			}
		case "object":
			if string(value) == `"error"` {
				failure = data
			}
		}
	}
	if c.bad || c.peek() != 0 {
		r.malformed()
		return
	}
	r.hear(model, tier) // before the events of the chunk, so that they come out with it
	if failure != nil {
		r.fail(failure)
		return
	}
	r.chunk(choices, usage)
}

// chunk reads the first choice of a chunk; a request asks for one only.
func (r *reader) chunk(choices, usage []byte) {
	var delta, reason []byte
	c := cursor{b: choices}
	if len(choices) > 0 && c.open('[') && c.next(']') && c.open('{') {
		for {
			name, ok := c.key()
			if !ok {
				break
			}
			switch string(name) {
			case "delta":
				delta = c.skip()
			case "finish_reason":
				reason, _ = c.text()
			case "usage": // some providers put it here
				if value := c.skip(); len(usage) == 0 || usage[0] != '{' {
					usage = value
				}
			default:
				c.skip()
			}
		}
	}
	if c.bad {
		r.malformed()
		return
	}
	if !r.stopped {
		r.delta(delta)
	}
	r.count(usage)
	if !r.stopped && len(reason) > 0 {
		r.stop(reason)
	}
}

// delta reads what a chunk adds to the answer. Reasoning comes before text, because some proxies put both into one
// chunk. Of several fields with reasoning only one is read: they hold the same text.
func (r *reader) delta(raw []byte) {
	var thought, details, content, refusal, calls []byte
	field := ""
	c := cursor{b: raw}
	if !c.open('{') {
		return
	}
	for {
		name, ok := c.key()
		if !ok {
			break
		}
		switch string(name) {
		case fieldReasoningContent, fieldReasoning, fieldReasoningText:
			own := reasoningField(name)
			if text, _ := c.text(); len(text) > 0 && r.before(own, field) {
				thought, field = text, own
			}
		case "reasoning_details":
			details = c.skip()
		case "content":
			content, _ = c.text()
		case "refusal":
			refusal, _ = c.text()
		case "tool_calls":
			calls = c.skip()
		default:
			c.skip()
		}
	}
	if len(thought) > 0 {
		if r.thought == "" {
			if r.thought = r.field; r.thought == "" {
				r.thought = field
			}
		}
		r.emit(dialect.Event{Kind: dialect.EventReasoning, Text: r.unescape(thought)})
	}
	if len(details) > 0 {
		c := cursor{b: details}
		if c.open('[') {
			for c.next(']') {
				r.details.add(c.skip())
			}
		}
	}
	if len(content) > 0 {
		r.emit(dialect.Event{Kind: dialect.EventTextDelta, Text: r.unescape(content)})
	}
	if len(refusal) > 0 {
		r.refused = true
		r.emit(dialect.Event{Kind: dialect.EventTextDelta, Text: r.unescape(refusal)})
	}
	if len(calls) > 0 {
		c := cursor{b: calls}
		if c.open('[') {
			for c.next(']') {
				r.call(c.skip())
			}
		}
	}
}

// before reports whether the reasoning field a is read rather than b: the field of the record first, then the order of
// the legacy reader.
func (r *reader) before(a, b string) bool {
	rank := func(field string) int {
		switch field {
		case "":
			return 4
		case r.field:
			return 0
		case fieldReasoningContent:
			return 1
		case fieldReasoning:
			return 2
		}
		return 3
	}
	return rank(a) < rank(b)
}

// call reads one entry of tool_calls: the start of a call or the next piece of one.
func (r *reader) call(raw []byte) {
	number := -1
	var id, name, arguments []byte
	written := false // the arguments are an object and not a string
	c := cursor{b: raw}
	if !c.open('{') {
		return
	}
	for {
		key, ok := c.key()
		if !ok {
			break
		}
		switch string(key) {
		case "index":
			if n, ok := c.number(); ok && n < 1<<31 {
				number = int(n)
			}
		case "id":
			id, _ = c.text()
		case "function":
			if !c.open('{') {
				continue
			}
			for {
				key, ok := c.key()
				if !ok {
					break
				}
				switch string(key) {
				case "name":
					name, _ = c.text()
				case "arguments":
					if written = c.peek() == '{'; written {
						arguments = c.skip()
					} else {
						arguments, _ = c.text()
					}
				default:
					c.skip()
				}
			}
		default:
			c.skip()
		}
	}

	at := r.find(number, id, name)
	if at < 0 {
		at = len(r.calls)
		r.calls = append(r.calls, call{number: number})
	}
	call := &r.calls[at]
	if call.number < 0 {
		call.number = number
	}
	// The first id and the first name stay: some providers send a new id with every piece.
	if len(call.id) == 0 {
		call.id = appendUnescaped(call.id, id)
	}
	if len(call.name) == 0 {
		call.name = appendUnescaped(call.name, name)
	}
	if !written {
		arguments = r.unescape(arguments)
	}
	call.shape.read(arguments)
	if !call.started && (len(call.id) == 0 || len(call.name) == 0) {
		call.waiting = append(call.waiting, arguments...)
		return
	}
	r.start(at)
	if len(arguments) > 0 {
		r.emit(dialect.Event{Kind: dialect.EventToolCallArgs, Index: at, Text: arguments})
	}
}

// find returns the call that an entry belongs to, or -1 for a new one: the call with its index, else the one with its
// id. An entry with neither, and without a name, goes on with the last call.
func (r *reader) find(number int, id, name []byte) int {
	for i := range r.calls {
		if number >= 0 && r.calls[i].number == number {
			return i
		}
	}
	if len(id) > 0 {
		for i := range r.calls {
			if bytes.Equal(r.calls[i].id, r.unescape(id)) {
				return i
			}
		}
	}
	if number < 0 && len(id) == 0 && len(name) == 0 {
		return len(r.calls) - 1
	}
	return -1
}

// start emits the start of a call, once, and the arguments that waited for it.
func (r *reader) start(at int) {
	call := &r.calls[at]
	if call.started {
		return
	}
	call.started = true
	r.emit(dialect.Event{Kind: dialect.EventToolCallStart, Index: at, CallID: call.id, Tool: call.name})
	if len(call.waiting) > 0 {
		r.emit(dialect.Event{Kind: dialect.EventToolCallArgs, Index: at, Text: call.waiting})
		call.waiting = nil
	}
}

// count reads the usage of a chunk. The numbers are totals: they replace the ones before.
func (r *reader) count(raw []byte) {
	var input, output, reasoning, written uint64
	var cached [3]struct {
		n  uint64
		ok bool
	}
	var cost uint64
	var priced bool
	c := cursor{b: raw}
	if !c.open('{') {
		return
	}
	for {
		name, ok := c.key()
		if !ok {
			break
		}
		switch string(name) {
		case "prompt_tokens":
			input, _ = c.number()
		case "completion_tokens":
			output, _ = c.number()
		case "prompt_cache_hit_tokens":
			cached[1].n, cached[1].ok = c.number()
		case "cached_tokens":
			cached[2].n, cached[2].ok = c.number()
		case "reasoning_tokens":
			if n, _ := c.number(); reasoning == 0 {
				reasoning = n
			}
		case "prompt_tokens_details":
			details := cursor{b: c.skip()}
			for more := details.open('{'); more; {
				if name, more = details.key(); !more {
					break
				}
				switch string(name) {
				case "cached_tokens":
					cached[0].n, cached[0].ok = details.number()
				case "cache_write_tokens":
					written, _ = details.number()
				default:
					details.skip()
				}
			}
		case "completion_tokens_details":
			details := cursor{b: c.skip()}
			for more := details.open('{'); more; {
				if name, more = details.key(); !more {
					break
				}
				if string(name) != "reasoning_tokens" {
					details.skip()
				} else if n, _ := details.number(); n > 0 {
					reasoning = n
				}
			}
		case "cost":
			if value := c.skip(); r.priced {
				cost, priced = costMicro(value)
			}
		default:
			c.skip()
		}
	}
	u := dialect.Usage{CacheWrite: written, Output: output, Reasoning: reasoning, CostUSDMicro: cost, CostReported: priced}
	if !priced { // a cost that was reported stays when a later count does not repeat it
		u.CostUSDMicro, u.CostReported = r.usage.CostUSDMicro, r.usage.CostReported
	}
	for _, n := range cached {
		if n.ok {
			u.CachedInput = n.n
			break
		}
	}
	// prompt_tokens holds the cached tokens too.
	if known := u.CachedInput + u.CacheWrite; input > known {
		u.Input = input - known
	}
	if u != r.usage {
		r.usage = u
		r.emit(dialect.Event{Kind: dialect.EventUsage, Usage: u})
	}
}

// stop ends the answer for the reason the provider gave.
func (r *reader) stop(raw []byte) {
	reason := dialect.StopOther
	switch string(raw) {
	case "stop", "end":
		if reason = dialect.StopEnd; r.refused {
			reason = dialect.StopRefused
		}
	case "tool_calls", "function_call":
		reason = dialect.StopToolCalls
	case "length":
		reason = dialect.StopMaxOutput
	case "content_filter":
		reason = dialect.StopRefused
	case "model_context_window_exceeded":
		reason = dialect.StopWindow
	case "error", "network_error":
		text := "finish_reason: " + string(raw)
		r.err = &dialect.StreamError{Fault: dialect.Classify(text), Detail: text}
		return
	}
	r.stopped = true
	if opaque := r.details.finish(); opaque != nil {
		r.emit(dialect.Event{Kind: dialect.EventReasoning, Opaque: opaque})
	} else if r.thought != "" {
		r.emit(dialect.Event{Kind: dialect.EventReasoning, Opaque: []byte(r.thought)})
	}
	for i := range r.calls {
		switch {
		case reason == dialect.StopEnd, reason == dialect.StopToolCalls:
		case reason == dialect.StopMaxOutput && r.calls[i].shape.whole():
		default:
			continue
		}
		r.start(i)
		r.emit(dialect.Event{Kind: dialect.EventToolCallEnd, Index: i})
	}
	r.emit(dialect.Event{Kind: dialect.EventStop, Stop: reason})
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

// fail ends the reading with the error a provider sent. raw is the JSON of the error, of any type.
//
// The detail holds the error's type and code only, and only when they look like names: the message of an error can name
// the model or repeat a part of the conversation.
func (r *reader) fail(raw []byte) {
	detail, text := "", string(raw)
	for name, value := range members(raw) {
		key := string(name)
		if key != "type" && key != "code" {
			continue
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
			text = word + " " + text // an HTTP status, which dialect.Classify reads at the start
		}
	}
	if detail == "" {
		detail = "without a type or a code"
	}
	r.err = &dialect.StreamError{Fault: dialect.Classify(text), Detail: detail}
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

// shape follows the brackets of the arguments of a call as they arrive, and says whether they are one whole object.
type shape struct {
	depth  int
	quoted bool // inside a string
	escape bool // behind a backslash
	ended  bool // the object is closed
	broken bool // there is something before or behind it
}

func (s *shape) read(text []byte) {
	for _, c := range text {
		switch {
		case s.escape:
			s.escape = false
		case s.quoted:
			s.escape = c == '\\'
			s.quoted = c != '"'
		case c == ' ', c == '\t', c == '\n', c == '\r':
		case s.ended, s.depth == 0 && c != '{':
			s.broken = true
			return
		case c == '"':
			s.quoted = true
		case c == '{', c == '[':
			s.depth++
		case c == '}', c == ']':
			s.depth--
			s.ended = s.depth == 0
		}
	}
}

// whole reports whether the arguments are complete.
func (s *shape) whole() bool { return s.ended && !s.broken }
