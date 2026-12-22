package fake

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// Answer is one scripted answer of a model (FG31, RC74). It has the meaning that the scenarios of conformance/loop
// give it; Scripted turns it into the bytes a provider of the asked family would send.
type Answer struct {
	// Parts is what the model says, in order.
	Parts []Part
	// Stop is why the answer ended. Zero means dialect.StopToolCalls when Parts holds a call, else dialect.StopEnd.
	Stop dialect.StopReason
	// Usage is the count of record. The bytes of the stream carry the same numbers. Its Limits are sent as they
	// are, unless the model has Limits of its own.
	Usage port.Usage

	// Refuse is the error of the step itself: no byte of an answer arrives. Nothing else is set then.
	Refuse error
	// Break is the error that comes after Parts, in place of the end of the stream.
	Break error
	// Failure is the text of an error that the provider puts into the stream after Parts.
	Failure string

	// Wait is the time to the first part, Gap the time between two parts.
	Wait, Gap time.Duration
}

// PartKind says what a Part is (FG31).
type PartKind uint8

// The kinds of parts.
const (
	// PartText is a piece of the text. Neighbours of one kind form one block.
	PartText PartKind = 1
	// PartThinking is a piece of the reasoning.
	PartThinking PartKind = 2
	// PartCall is one whole tool call.
	PartCall PartKind = 3
	// PartRaw is a raw event of the provider that is no part of the answer. Its Text is one JSON object.
	PartRaw PartKind = 4
)

// Part is one piece of a scripted answer; it arrives in one piece (FG31).
type Part struct {
	Kind PartKind
	Text string

	CallID    string // the provider's id of the call
	Tool      string
	Arguments string // the arguments as the model wrote them, right or wrong
}

// Text returns a piece of text.
func Text(text string) Part { return Part{Kind: PartText, Text: text} }

// Thinking returns a piece of reasoning.
func Thinking(text string) Part { return Part{Kind: PartThinking, Text: text} }

// Call returns a tool call.
func Call(id, tool, arguments string) Part {
	return Part{Kind: PartCall, CallID: id, Tool: tool, Arguments: arguments}
}

// check reports what is wrong with an answer. An error whose own word about the start of the answer is not true
// would teach the engine the wrong rule, so it is refused here.
func (a Answer) check() error {
	if a.Refuse != nil {
		if len(a.Parts) > 0 || a.Break != nil || a.Failure != "" {
			return errors.New("fake: a refused step has no answer")
		}
		if step, ok := errors.AsType[port.StepError](a.Refuse); ok && step.AnswerStarted() {
			return errors.New("fake: a refused step cannot say that its answer had started")
		}
		return nil
	}
	if a.Break != nil && a.Failure != "" {
		return errors.New("fake: an answer ends in one way: Break or Failure")
	}
	if step, ok := errors.AsType[port.StepError](a.Break); ok && step.AnswerStarted() != (len(a.Parts) > 0) {
		return errors.New("fake: Break does not say whether the answer had started, as its Parts do")
	}
	for i, part := range a.Parts {
		switch part.Kind {
		case PartText, PartThinking:
		case PartCall:
			if part.CallID == "" || part.Tool == "" {
				return fmt.Errorf("fake: part %d is a call without an id or a tool", i+1)
			}
		case PartRaw:
			if !json.Valid([]byte(part.Text)) || !bytes.HasPrefix(bytes.TrimSpace([]byte(part.Text)), []byte("{")) {
				return fmt.Errorf("fake: part %d is raw and no JSON object", i+1)
			}
		default:
			return fmt.Errorf("fake: part %d has no kind", i+1)
		}
	}
	return nil
}

// stop returns the reason the answer ends with.
func (a Answer) stop() dialect.StopReason {
	if a.Stop != 0 {
		return a.Stop
	}
	for _, part := range a.Parts {
		if part.Kind == PartCall {
			return dialect.StopToolCalls
		}
	}
	return dialect.StopEnd
}

// writer writes answers in the wire format of one family.
type writer interface {
	begin(model string, u port.Usage) string
	part(p Part) string
	failure(text string) string
	end(stop dialect.StopReason, u port.Usage) (string, error)
}

// render turns an answer into a tape. The answer must have passed check.
func render(a Answer, family, model string) (*tape, error) {
	var w writer
	switch family {
	case dialect.OpenAIChat:
		w = &openAIWriter{}
	case dialect.AnthropicMessages:
		w = &anthropicWriter{open: -1}
	default:
		return nil, fmt.Errorf("fake: no scripted answer can be written for the family %q", family)
	}
	t := &tape{usage: a.Usage, fail: a.Break}
	at := a.Wait
	if a.Break == nil || len(a.Parts) > 0 {
		t.add(at, []byte(w.begin(model, a.Usage)))
	}
	for i, part := range a.Parts {
		if i > 0 {
			at += a.Gap
		}
		t.add(at, []byte(w.part(part)))
	}
	t.endAt = at
	switch {
	case a.Break != nil:
	case a.Failure != "":
		t.add(at, []byte(w.failure(a.Failure)))
	default:
		end, err := w.end(a.stop(), a.Usage)
		if err != nil {
			return nil, err
		}
		t.add(at, []byte(end))
	}
	return t, nil
}

// quote returns text as a JSON string. Text that is no UTF-8 is repaired, as every JSON writer does.
func quote(text string) string {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(text); err != nil {
		panic(err) // a string always has a JSON form
	}
	return string(bytes.TrimSuffix(out.Bytes(), []byte("\n")))
}

func number(n uint64) string { return strconv.FormatUint(n, 10) }

// openAIWriter writes the chunks of the family openai_chat.
type openAIWriter struct {
	model string
	calls int
}

func (w *openAIWriter) chunk(choices string) string {
	return `data: {"id":"chatcmpl-fake","object":"chat.completion.chunk","created":1767225600,"model":` + w.model +
		`,"choices":[` + choices + "]"
}

func (w *openAIWriter) delta(delta, finish string) string {
	return w.chunk(`{"index":0,"delta":{`+delta+`},"finish_reason":`+finish+`}`) + "}\n\n"
}

func (w *openAIWriter) begin(model string, _ port.Usage) string {
	w.model = quote(model)
	return w.delta(`"role":"assistant","content":""`, "null")
}

func (w *openAIWriter) part(p Part) string {
	switch p.Kind {
	case PartText:
		return w.delta(`"content":`+quote(p.Text), "null")
	case PartThinking:
		return w.delta(`"reasoning":`+quote(p.Text), "null")
	case PartCall:
		index := strconv.Itoa(w.calls)
		w.calls++
		return w.delta(`"tool_calls":[{"index":`+index+`,"id":`+quote(p.CallID)+`,"type":"function","function":{"name":`+
			quote(p.Tool)+`,"arguments":""}}]`, "null") +
			w.delta(`"tool_calls":[{"index":`+index+`,"function":{"arguments":`+quote(p.Arguments)+`}}]`, "null")
	default:
		return "data: " + oneLine(p.Text) + "\n\n"
	}
}

func (w *openAIWriter) failure(text string) string {
	return `data: {"error":{"message":` + quote(text) + `,"type":"server_error"}}` + "\n\n"
}

func (w *openAIWriter) end(stop dialect.StopReason, u port.Usage) (string, error) {
	var finish string
	switch stop {
	case dialect.StopEnd:
		finish = "stop"
	case dialect.StopToolCalls:
		finish = "tool_calls"
	case dialect.StopMaxOutput:
		finish = "length"
	case dialect.StopRefused:
		finish = "content_filter"
	default:
		return "", fmt.Errorf("fake: the family openai_chat has no word for the stop reason %d", stop)
	}
	// What was written to the cache is not told apart from new input in this family.
	input := u.Input + u.CacheWrite + u.CachedInput
	return w.delta("", quote(finish)) +
		w.chunk("") + `,"usage":{"prompt_tokens":` + number(input) + `,"prompt_tokens_details":{"cached_tokens":` +
		number(u.CachedInput) + `},"completion_tokens":` + number(u.Output) + `,"total_tokens":` +
		number(input+u.Output) + "}}\n\n" +
		"data: [DONE]\n\n", nil
}

// anthropicWriter writes the events of the family anthropic_messages.
type anthropicWriter struct {
	open  int // the index of the open block, or -1
	kind  PartKind
	count int // blocks begun so far
}

func event(name, fields string) string {
	return "event: " + name + "\ndata: {\"type\":\"" + name + "\"" + fields + "}\n\n"
}

func (w *anthropicWriter) begin(model string, u port.Usage) string {
	return event("message_start", `,"message":{"id":"msg_fake","type":"message","role":"assistant","model":`+
		quote(model)+`,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":`+number(u.Input)+
		`,"cache_creation_input_tokens":`+number(u.CacheWrite)+`,"cache_read_input_tokens":`+number(u.CachedInput)+
		`,"output_tokens":1}}`)
}

func (w *anthropicWriter) begins(kind PartKind, block string) string {
	closing := w.closes()
	w.open, w.kind = w.count, kind
	w.count++
	return closing + event("content_block_start", `,"index":`+strconv.Itoa(w.open)+`,"content_block":`+block)
}

func (w *anthropicWriter) delta(delta string) string {
	return event("content_block_delta", `,"index":`+strconv.Itoa(w.open)+`,"delta":`+delta)
}

func (w *anthropicWriter) closes() string {
	if w.open < 0 {
		return ""
	}
	var out string
	if w.kind == PartThinking {
		out = w.delta(`{"type":"signature_delta","signature":"ZmFrZQ=="}`)
	}
	out += event("content_block_stop", `,"index":`+strconv.Itoa(w.open))
	w.open = -1
	return out
}

func (w *anthropicWriter) part(p Part) string {
	var out string
	switch p.Kind {
	case PartText:
		if w.open < 0 || w.kind != PartText {
			out = w.begins(PartText, `{"type":"text","text":""}`)
		}
		return out + w.delta(`{"type":"text_delta","text":`+quote(p.Text)+`}`)
	case PartThinking:
		if w.open < 0 || w.kind != PartThinking {
			out = w.begins(PartThinking, `{"type":"thinking","thinking":"","signature":""}`)
		}
		return out + w.delta(`{"type":"thinking_delta","thinking":`+quote(p.Text)+`}`)
	case PartCall:
		return w.begins(PartCall, `{"type":"tool_use","id":`+quote(p.CallID)+`,"name":`+quote(p.Tool)+`,"input":{}}`) +
			w.delta(`{"type":"input_json_delta","partial_json":`+quote(p.Arguments)+`}`) + w.closes()
	default:
		return "data: " + oneLine(p.Text) + "\n\n"
	}
}

func (w *anthropicWriter) failure(text string) string {
	return event("error", `,"error":{"type":"api_error","message":`+quote(text)+`}`)
}

func (w *anthropicWriter) end(stop dialect.StopReason, u port.Usage) (string, error) {
	var reason string
	switch stop {
	case dialect.StopEnd:
		reason = "end_turn"
	case dialect.StopToolCalls:
		reason = "tool_use"
	case dialect.StopMaxOutput:
		reason = "max_tokens"
	case dialect.StopRefused:
		reason = "refusal"
	case dialect.StopWindow:
		reason = "model_context_window_exceeded"
	default:
		return "", fmt.Errorf("fake: the family anthropic_messages has no word for the stop reason %d", stop)
	}
	return w.closes() +
		event("message_delta", `,"delta":{"stop_reason":`+quote(reason)+`,"stop_sequence":null},"usage":{"output_tokens":`+
			number(u.Output)+`}`) +
		event("message_stop", ""), nil
}

// oneLine writes a JSON object on one line, as an event of a stream needs it.
func oneLine(object string) string {
	var out bytes.Buffer
	if err := json.Compact(&out, []byte(object)); err != nil {
		return object
	}
	return out.String()
}
