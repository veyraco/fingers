package anthropic

import (
	"fmt"
	"strings"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/internal/served"
	"github.com/veyraco/fingers/dialect/sse"
)

// NewReader returns the reader of one answer (FG31). The switches of the record say nothing about this family's streams.
//
// The events come in the order of the stream:
//
//   - Reasoning: the text piece by piece, then one event with the whole signature and no text. That event ends the block
//     of reasoning; text that comes after it belongs to the next one. Sealed reasoning is one event with Redacted.
//   - A tool call: its start, the pieces of its arguments as they came, its end. The index counts the calls of the
//     answer from 0. The end of a call without arguments comes only with the end of the answer, so it can stand behind
//     the events of later blocks.
//   - Usage: one EventUsage at the start and one with every count that follows. Each holds the whole count so far, so the
//     last one counts.
//   - EventStop, when the stream says that the answer is over. Nothing after it is read.
//
// A call that the answer did not finish has a start and no end (DV-17): one whose arguments are not a whole JSON object
// when the answer ends for any reason but the model's own, and one that the stream never closed, unless the model
// stopped for its calls and the arguments are whole. When the model closes a call and says that it is done, the call
// ends whatever its arguments are: they are the model's mistake, and the check of the arguments tells it so.
//
// A call without arguments ends only when the model stopped by itself: for its calls or at the end of its turn. After any
// other reason it has no end, because it cannot be told from a call that was cut before its first argument.
//
// The reader is a dialect.ServedReader. The model and the service tier are those of "message_start". A block "fallback",
// with which a model takes over from the one that was asked, changes the model; a later count can change the tier.
//
// Events and content blocks that the reader does not know are passed over, as the provider asks. An event that is no
// JSON ends the reading with a StreamError to repeat: the stream was damaged on its way.
func (Family) NewReader(dialect.ModelRecord) dialect.StreamReader {
	r := &reader{}
	r.onEvent = r.event
	return r
}

// blockKind is what a content block of the stream becomes.
type blockKind uint8

const (
	blockText blockKind = iota + 1
	blockThinking
	blockCall
)

// block is a content block that is not finished.
type block struct {
	number uint64 // the provider's number of the block
	kind   blockKind
	closed bool // the stream closed it, and the reason to stop decides whether the call ends

	// held is the signature of the thinking so far, or arguments that came with the start of a call. The latter are
	// given out with the end, because a gateway can send them a second time in pieces.
	held []byte

	call  int   // the index of the call
	shape shape // of the arguments that were given out
}

// reader reads the events of a stream where they stand. It allocates when a buffer grows, never for an event.
type reader struct {
	split   sse.Splitter
	onEvent func(sse.Event)
	emit    func(dialect.Event) // set while Feed runs

	blocks []block // in the order of their start; the space of a finished one is used again
	calls  int
	usage  dialect.Usage
	heard  dialect.Served     // who serves the answer, as far as the stream has said
	stop   dialect.StopReason // 0 until the stream says why the answer ended
	done   bool               // the stream said that the answer is over
	err    error

	text, name []byte // the last strings with escapes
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
		r.err = fmt.Errorf("anthropic: %w", err)
	}
	return r.err
}

// Complete implements dialect.StreamReader. An answer ends with the event "message_stop" and a reason to stop.
func (r *reader) Complete() bool { return r.done && r.stop != 0 && r.err == nil }

// Served implements dialect.ServedReader.
func (r *reader) Served() dialect.Served { return r.heard }

// hearModel keeps the name of the model that serves the answer, when value is a string.
func (r *reader) hearModel(value []byte) {
	// PROOF: a copy every time and other values than strings are read
	name, ok := inside(value)
	if !ok {
		if len(value) > 0 {
			r.heard.Model = string(value)
		}
		return
	}
	r.heard.Model = strings.Clone(served.Model(r.heard.Model, r.unescape(name)))
}

// event reads one server-sent event.
func (r *reader) event(e sse.Event) {
	if r.err != nil || r.done || !isKnown(e.Name) {
		return
	}
	if data := trim(e.Data); e.Name == "" && (len(data) == 0 || data[0] != '{') {
		return // a line such as "[DONE]", which some gateways add
	}
	var kind, index, body, usage []byte
	o := members(e.Data)
	for name, value, ok := o.next(); ok; name, value, ok = o.next() {
		switch string(name) {
		case "type":
			kind, _ = inside(value)
		case "index":
			index = value
		case "content_block", "delta", "message":
			body = value
		case "usage":
			usage = value
		}
	}
	if o.bad {
		r.err = &dialect.StreamError{Fault: dialect.FaultRetry, Detail: "an event is not JSON"}
		return
	}
	if len(kind) == 0 {
		kind = []byte(e.Name)
	}
	switch string(kind) {
	case "message_start":
		if usage = member(body, "usage"); usage != nil {
			r.count(usage)
		}
		r.hearModel(member(body, "model")) // PROOF: behind the event of the count
	case "content_block_start":
		r.start(index, body)
	case "content_block_delta":
		r.delta(index, body)
	case "content_block_stop":
		if b := r.find(index); b != nil {
			b.closed = true
			r.finish(b)
		}
	case "message_delta":
		r.reason(member(body, "stop_reason"))
		if usage != nil {
			r.count(usage)
		}
	case "message_stop":
		r.end()
	case "error":
		r.err = streamError(e.Data)
	}
}

// isKnown reports whether an event with this name is read. One without a name is told by its type.
func isKnown(name string) bool {
	switch name {
	case "", "message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta",
		"message_stop", "error":
		return true
	}
	return false
}

// find returns the open block with the number index, nil when there is none.
func (r *reader) find(index []byte) *block {
	at, ok := number(index)
	if !ok {
		return nil
	}
	for i := len(r.blocks) - 1; i >= 0; i-- {
		if b := &r.blocks[i]; b.number == at && b.kind != 0 && !b.closed {
			return b
		}
	}
	return nil
}

// open returns a new block. It takes the place of the finished ones at the end.
func (r *reader) open(index []byte, kind blockKind) *block {
	n := len(r.blocks)
	for n > 0 && r.blocks[n-1].kind == 0 {
		n--
	}
	if n < cap(r.blocks) {
		r.blocks = r.blocks[:n+1]
	} else {
		r.blocks = append(r.blocks, block{})
	}
	b := &r.blocks[n]
	at, _ := number(index)
	*b = block{number: at, kind: kind, held: b.held[:0]}
	return b
}

// start reads the start of a content block. Some gateways put the first content into it. The format has no two blocks
// open at once, so a block of thinking that was left open ends here, before the next one begins.
func (r *reader) start(index, raw []byte) {
	for i := range r.blocks {
		if r.blocks[i].kind == blockThinking {
			r.finish(&r.blocks[i])
		}
	}
	var kind, id, name, text, signature, data, input, to []byte
	o := members(raw)
	for key, value, ok := o.next(); ok; key, value, ok = o.next() {
		content, isText := inside(value)
		switch string(key) {
		case "type":
			kind = content
		case "id":
			id = content
		case "name":
			name = content
		case "text", "thinking":
			text = content
		case "signature":
			signature = content
		case "data":
			data = content
		case "input":
			if !isText {
				input = value
			}
		case "to":
			to = value
		}
	}
	switch string(kind) {
	case "text":
		r.open(index, blockText)
		if len(text) > 0 {
			r.emit(dialect.Event{Kind: dialect.EventTextDelta, Text: r.unescape(text)})
		}
	case "thinking":
		b := r.open(index, blockThinking)
		b.held = appendUnescaped(b.held, signature)
		if len(text) > 0 {
			r.emit(dialect.Event{Kind: dialect.EventReasoning, Text: r.unescape(text)})
		}
	case "redacted_thinking":
		r.emit(dialect.Event{Kind: dialect.EventReasoning, Opaque: r.unescape(data), Redacted: true})
	case "fallback":
		if r.heard.Model == "" { // PROOF: a takeover changes nothing
			r.hearModel(member(to, "model"))
		}
	case "tool_use":
		b := r.open(index, blockCall)
		b.call = r.calls
		r.calls++
		if o := members(input); hasMember(&o) {
			b.held = append(b.held, input...)
		}
		r.name = appendUnescaped(r.name[:0], name)
		r.emit(dialect.Event{Kind: dialect.EventToolCallStart, Index: b.call, CallID: r.unescape(id), Tool: r.name})
	}
}

func hasMember(o *object) bool {
	_, _, ok := o.next()
	return ok
}

// delta reads the next piece of a content block. A piece that does not belong to the kind of its block is passed over.
func (r *reader) delta(index, raw []byte) {
	b := r.find(index)
	if b == nil {
		return
	}
	var kind, text, thought, signature, arguments []byte
	o := members(raw)
	for key, value, ok := o.next(); ok; key, value, ok = o.next() {
		content, isText := inside(value)
		if !isText {
			continue
		}
		switch string(key) {
		case "type":
			kind = content
		case "text":
			text = content
		case "thinking":
			thought = content
		case "signature":
			signature = content
		case "partial_json":
			arguments = content
		}
	}
	switch {
	case b.kind == blockText && string(kind) == "text_delta":
		r.emit(dialect.Event{Kind: dialect.EventTextDelta, Text: r.unescape(text)})
	case b.kind == blockThinking && string(kind) == "thinking_delta":
		r.emit(dialect.Event{Kind: dialect.EventReasoning, Text: r.unescape(thought)})
	case b.kind == blockThinking && string(kind) == "signature_delta":
		b.held = appendUnescaped(b.held, signature)
	case b.kind == blockCall && string(kind) == "input_json_delta":
		piece := r.unescape(arguments)
		if len(piece) > 0 {
			b.held = b.held[:0]
		}
		b.shape.read(piece)
		r.emit(dialect.Event{Kind: dialect.EventToolCallArgs, Index: b.call, Text: piece})
	}
}

// finish ends a block that the stream closed. A call whose arguments are not whole, or never began, waits for the reason
// to stop.
func (r *reader) finish(b *block) {
	switch b.kind {
	case blockThinking:
		if len(b.held) > 0 {
			r.emit(dialect.Event{Kind: dialect.EventReasoning, Opaque: b.held})
		}
	case blockCall:
		if len(b.held) > 0 {
			b.shape.read(b.held)
			r.emit(dialect.Event{Kind: dialect.EventToolCallArgs, Index: b.call, Text: b.held})
			b.held = b.held[:0]
		}
		if !b.shape.begun || !b.shape.whole() {
			return
		}
		r.emit(dialect.Event{Kind: dialect.EventToolCallEnd, Index: b.call})
	}
	b.kind = 0
}

// reason reads why the answer ended. The provider's documentation lists the words; "sensitive" comes from gateways.
func (r *reader) reason(raw []byte) {
	word, ok := inside(raw)
	if !ok || len(word) == 0 {
		return
	}
	switch string(word) {
	case "end_turn", "stop_sequence", "pause_turn":
		r.stop = dialect.StopEnd
	case "tool_use":
		r.stop = dialect.StopToolCalls
	case "max_tokens":
		r.stop = dialect.StopMaxOutput
	case "model_context_window_exceeded":
		r.stop = dialect.StopWindow
	case "refusal", "sensitive":
		r.stop = dialect.StopRefused
	case "schema_enforcement_failed":
		r.stop = dialect.StopFailed // the provider says: throw the answer away and run none of its calls
	default:
		r.stop = dialect.StopOther
	}
}

// end closes the answer.
func (r *reader) end() {
	r.done = true
	if r.stop == 0 {
		return // an answer without a reason to stop is a broken one
	}
	for i := range r.blocks {
		b := &r.blocks[i]
		switch {
		case b.kind == blockThinking:
			r.finish(b)
		case b.kind != blockCall:
		case b.closed && (r.stop == dialect.StopToolCalls || r.stop == dialect.StopEnd):
			r.emit(dialect.Event{Kind: dialect.EventToolCallEnd, Index: b.call})
		case !b.closed && r.stop == dialect.StopToolCalls:
			// The newest models leave the last call open when they are held to its schema.
			r.finish(b)
			if b.kind == blockCall && b.shape.whole() { // it has no arguments
				r.emit(dialect.Event{Kind: dialect.EventToolCallEnd, Index: b.call})
			}
		}
	}
	r.emit(dialect.Event{Kind: dialect.EventStop, Stop: r.stop})
}

// count takes the numbers that raw has over the ones so far: the provider sends totals, and leaves out or sends null
// for what it does not count again.
func (r *reader) count(raw []byte) {
	o := members(raw)
	for name, value, ok := o.next(); ok; name, value, ok = o.next() {
		switch string(name) {
		case "input_tokens":
			take(&r.usage.Input, value)
		case "cache_read_input_tokens":
			take(&r.usage.CachedInput, value)
		case "cache_creation_input_tokens":
			take(&r.usage.CacheWrite, value)
		case "output_tokens":
			take(&r.usage.Output, value)
		case "cache_creation":
			take(&r.usage.CacheWriteLong, member(value, "ephemeral_1h_input_tokens"))
		case "output_tokens_details":
			take(&r.usage.Reasoning, member(value, "thinking_tokens"))
		case "service_tier":
			word, ok := inside(value)
			if !ok {
				r.heard.Tier = dialect.TierOther // PROOF: null is a tier
			} else if r.heard.Tier == 0 { // PROOF: the first tier counts
				r.heard.Tier = served.Tier(r.heard.Tier, r.unescape(word))
			}
		}
	}
	r.emit(dialect.Event{Kind: dialect.EventUsage, Usage: r.usage})
}

func take(to *uint64, value []byte) {
	if n, ok := number(value); ok {
		*to = n
	}
}

// unescape returns the text of the inside of a JSON string. The result is valid until the next call.
func (r *reader) unescape(raw []byte) []byte {
	r.text = appendUnescaped(r.text[:0], raw)
	return r.text
}

// shape follows the brackets of the arguments of a call as they arrive, and says whether they are one whole object.
type shape struct {
	depth  int
	quoted bool // inside a string
	escape bool // behind a backslash
	begun  bool
	broken bool // there is something before or behind the object
}

func (s *shape) read(text []byte) {
	for _, c := range text {
		switch {
		case s.escape:
			s.escape = false
		case s.quoted:
			s.escape = c == '\\'
			s.quoted = c != '"'
		case c == ' ', c == '\n', c == '\r', c == '\t':
		case s.depth == 0 && (s.begun || c != '{'):
			s.begun, s.broken = true, true
			return
		case c == '"':
			s.quoted = true
		case c == '{', c == '[':
			s.begun = true
			s.depth++
		case c == '}', c == ']':
			s.depth--
		}
	}
}

// whole reports whether the arguments are one object, or none came.
func (s *shape) whole() bool { return s.depth == 0 && !s.broken }
