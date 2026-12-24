package anthropic

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/sse"
)

// outcome is everything a caller learns from a stream. Every event is one line.
type outcome struct {
	events   []string
	usage    dialect.Usage
	served   dialect.Served
	complete bool
	err      string
}

func (o outcome) equal(p outcome) bool {
	return slices.Equal(o.events, p.events) && o.usage == p.usage && o.served == p.served && o.complete == p.complete &&
		o.err == p.err
}

func line(e dialect.Event) string {
	switch e.Kind {
	case dialect.EventTextDelta:
		return "text " + string(e.Text)
	case dialect.EventReasoning:
		if e.Redacted {
			return "sealed " + string(e.Opaque)
		}
		if len(e.Opaque) > 0 {
			return "signature " + string(e.Opaque)
		}
		return "reasoning " + string(e.Text)
	case dialect.EventToolCallStart:
		return fmt.Sprintf("call %d %s %s", e.Index, e.CallID, e.Tool)
	case dialect.EventToolCallArgs:
		return fmt.Sprintf("arguments %d %s", e.Index, e.Text)
	case dialect.EventToolCallEnd:
		return fmt.Sprintf("end %d", e.Index)
	case dialect.EventStop:
		return fmt.Sprintf("stop %d", e.Stop)
	}
	return fmt.Sprintf("event %d", e.Kind)
}

// feed gives the pieces to one reader. Every chunk is overwritten after its call, because the caller may do that.
func feed(pieces ...string) outcome {
	r := Family{}.NewReader(dialect.ModelRecord{})
	var o outcome
	for _, piece := range pieces {
		chunk := []byte(piece)
		err := r.Feed(chunk, func(e dialect.Event) {
			if e.Kind == dialect.EventUsage {
				o.usage = e.Usage
			} else {
				o.events = append(o.events, line(e))
			}
		})
		for i := range chunk {
			chunk[i] = '#'
		}
		if err != nil {
			o.err = err.Error()
			break
		}
	}
	o.complete = r.Complete()
	o.served = dialect.ServedBy(r)
	return o
}

type streamFile struct {
	Name      string
	Family    string
	Broken    bool
	Deviation string
	Stream    []string
	Expect    struct {
		Events []struct {
			Type         string
			ContentIndex int
			Delta        string
			ID           string
			Name         string
		}
		Message struct {
			Content []struct {
				Type      string
				Text      string
				Thinking  string
				Signature string
				Redacted  bool
				ID        string
				Name      string
				Arguments json.RawMessage
			}
			RawStopReason string
			Usage         struct{ Input, Output, CacheRead, CacheWrite, CacheWrite1h uint64 }
		}
	}
}

// streams returns the recorded streams of the family. The file of the engine replaces the recorded one of the same name
// where the engine differs on purpose (DV-17, DV-18).
func streams(t *testing.T) []streamFile {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(corpus, "streams", "anthropic-*.json"))
	if err != nil || len(names) == 0 {
		t.Fatalf("no stream files: %v", err)
	}
	engine, _ := filepath.Glob(filepath.Join(corpus, "engine", "anthropic-*.json"))
	files := make([]streamFile, len(names))
	for i, name := range names {
		read(t, name, &files[i])
		own := filepath.Join(corpus, "engine", filepath.Base(name))
		if _, err := os.Stat(own); err != nil {
			continue
		}
		recorded := files[i]
		files[i] = streamFile{}
		read(t, own, &files[i])
		if files[i].Name != recorded.Name || files[i].Family != recorded.Family || files[i].Broken != recorded.Broken ||
			!slices.Equal(files[i].Stream, recorded.Stream) || files[i].Deviation == "" {
			t.Errorf("%s is not the recorded stream with a deviation", own)
		}
		engine = slices.DeleteFunc(engine, func(name string) bool { return name == own })
	}
	if len(engine) > 0 {
		t.Errorf("%q belong to no recorded stream", engine)
	}
	return files
}

// wantedEvents translates the events of a file into lines, without signatures and the stop, which the format of the
// file has only in the message.
func (f streamFile) wantedEvents() (lines []string) {
	calls := map[int]int{}
	for _, e := range f.Expect.Events {
		switch e.Type {
		case "text_delta":
			lines = append(lines, "text "+e.Delta)
		case "thinking_delta":
			lines = append(lines, "reasoning "+e.Delta)
		case "toolcall_start":
			calls[e.ContentIndex] = len(calls)
			lines = append(lines, fmt.Sprintf("call %d %s %s", calls[e.ContentIndex], e.ID, e.Name))
		case "toolcall_delta":
			lines = append(lines, fmt.Sprintf("arguments %d %s", calls[e.ContentIndex], e.Delta))
		case "toolcall_end":
			lines = append(lines, fmt.Sprintf("end %d", calls[e.ContentIndex]))
		}
	}
	return lines
}

// wantedMessage translates the message of a file into one line for each part.
func (f streamFile) wantedMessage(t *testing.T) (parts []string) {
	t.Helper()
	for _, p := range f.Expect.Message.Content {
		switch {
		case p.Type == "text":
			parts = append(parts, "text "+p.Text)
		case p.Type == "thinking" && p.Redacted:
			parts = append(parts, "sealed "+p.Signature)
		case p.Type == "thinking":
			parts = append(parts, "reasoning "+p.Thinking+" / "+p.Signature)
		case p.Type == "toolCall":
			parts = append(parts, "call "+p.ID+" "+p.Name+" "+canonical(t, p.Arguments))
		default:
			t.Fatalf("a message has a part %q", p.Type)
		}
	}
	return parts
}

// canonical returns JSON in one form.
func canonical(t *testing.T, raw []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	out, _ := json.Marshal(v)
	return string(out)
}

// message puts the events together, as the engine does: a call without an end is dropped.
func (o outcome) message(t *testing.T) (parts []string) {
	t.Helper()
	open := "" // the kind of the last part, when it can still grow
	head, arguments := "", ""
	for _, e := range o.events {
		kind, rest, _ := strings.Cut(e, " ")
		last := len(parts) - 1
		switch kind {
		case "text":
			if open == kind {
				parts[last] += rest
			} else {
				parts = append(parts, "text "+rest)
			}
			open = kind
		case "reasoning":
			if open == kind {
				parts[last] = strings.TrimSuffix(parts[last], " / ") + rest + " / "
			} else {
				parts = append(parts, "reasoning "+rest+" / ")
			}
			open = kind
		case "signature":
			if open != "reasoning" {
				parts = append(parts, "reasoning  / ")
			}
			parts[len(parts)-1] += rest
			open = ""
		case "sealed":
			parts, open = append(parts, e), ""
		case "call":
			_, head, _ = strings.Cut(rest, " ")
			arguments, open = "", ""
		case "arguments":
			_, piece, _ := strings.Cut(rest, " ")
			arguments += piece
		case "end":
			parts = append(parts, "call "+head+" "+canonical(t, appendObject(nil, []byte(arguments))))
		}
	}
	return parts
}

func TestStreamsGiveTheRecordedEventsAtEveryCut(t *testing.T) {
	// DV-33: the legacy code ends an answer with the reason "refusal" with an error, the engine with StopRefused.
	stops := map[string]dialect.StopReason{
		"end_turn": dialect.StopEnd, "max_tokens": dialect.StopMaxOutput, "tool_use": dialect.StopToolCalls, "refusal": dialect.StopRefused,
	}
	for _, f := range streams(t) {
		t.Run(f.Name, func(t *testing.T) {
			stream := strings.Join(f.Stream, "")
			whole := feed(stream)
			// Every recorded stream names its model and no tier.
			if want := (dialect.Served{Model: "model-1"}); whole.served != want {
				t.Errorf("the served model is %+v, want %+v", whole.served, want)
			}

			var stop string
			seen := slices.Clone(whole.events)
			if n := len(seen); n > 0 && strings.HasPrefix(seen[n-1], "stop ") {
				seen, stop = seen[:n-1], seen[n-1]
			}
			seen = slices.DeleteFunc(seen, func(e string) bool {
				return strings.HasPrefix(e, "signature ") || strings.HasPrefix(e, "sealed ")
			})
			if want := f.wantedEvents(); !slices.Equal(seen, want) {
				t.Errorf("the events are\n%q\nwant\n%q", seen, want)
			}
			if want := f.wantedMessage(t); !f.Broken || f.Deviation != "" {
				if got := whole.message(t); !slices.Equal(got, want) {
					t.Errorf("the message is\n%q\nwant\n%q", got, want)
				}
			}
			u := f.Expect.Message.Usage
			if want := (dialect.Usage{
				Input: u.Input, CachedInput: u.CacheRead, CacheWrite: u.CacheWrite, CacheWriteLong: u.CacheWrite1h, Output: u.Output,
			}); whole.usage != want {
				t.Errorf("the usage is %+v, want %+v", whole.usage, want)
			}
			if whole.complete == f.Broken {
				t.Errorf("complete is %t, broken %t", whole.complete, f.Broken)
			}
			wantStop := ""
			if !f.Broken {
				wantStop = fmt.Sprintf("stop %d", stops[f.Expect.Message.RawStopReason])
			}
			if stop != wantStop {
				t.Errorf("the stop is %q, want %q", stop, wantStop)
			}

			for cut := range len(stream) + 1 {
				if got := feed(stream[:cut], stream[cut:]); !got.equal(whole) {
					t.Fatalf("cut at byte %d the stream gives\n%+v\nwant\n%+v", cut, got, whole)
				}
			}
			if got := feed(strings.Split(stream, "")...); !got.equal(whole) {
				t.Errorf("one character at a time the stream gives\n%+v\nwant\n%+v", got, whole)
			}
		})
	}
}

// TestDamagedStreamsReadTheSameAtEveryCut changes the recorded streams at random places. Whatever comes out, it must not
// depend on the cut, a broken text must not stop the program, and no call may end twice or without a start.
func TestDamagedStreamsReadTheSameAtEveryCut(t *testing.T) {
	random := rand.New(rand.NewPCG(14, 2026))
	const damage = "{}[]\",:\\\r\n\t 0u\xed\xa0"
	for _, f := range streams(t) {
		for range 200 {
			stream := []byte(strings.Join(f.Stream, ""))
			for range 1 + random.IntN(4) {
				at := random.IntN(len(stream))
				switch random.IntN(3) {
				case 0:
					stream[at] = damage[random.IntN(len(damage))]
				case 1:
					stream = slices.Delete(stream, at, min(len(stream), at+1+random.IntN(30)))
				case 2:
					stream = slices.Insert(stream, at, stream[at:min(len(stream), at+random.IntN(200))]...)
				}
				if len(stream) == 0 {
					stream = []byte("\n")
				}
			}
			whole := feed(string(stream))
			var pieces []string
			for rest := string(stream); rest != ""; {
				n := 1 + random.IntN(len(rest))
				pieces, rest = append(pieces, rest[:n]), rest[n:]
			}
			if got := feed(pieces...); !got.equal(whole) {
				t.Fatalf("%s: the stream\n%q\ngives\n%+v\nin %d pieces and whole\n%+v", f.Name, stream, got, len(pieces), whole)
			}
			state := map[string]string{}
			for _, e := range whole.events {
				word, rest, _ := strings.Cut(e, " ")
				index, _, _ := strings.Cut(rest, " ")
				switch before := state[index]; {
				case word == "call" && before != "", word == "arguments" && before != "call", word == "end" && before != "call":
					t.Fatalf("%s: the events of a call are out of order: %q", f.Name, whole.events)
				case word == "call", word == "end":
					state[index] = word
				}
			}
		}
	}
}

// event writes one server-sent event of the provider. data is written without the type.
func event(name, data string) string {
	if data != "" {
		data = "," + data
	}
	return "event: " + name + "\ndata: {\"type\":\"" + name + "\"" + data + "}\n\n"
}

func begin(index, block string) string {
	return event("content_block_start", `"index":`+index+`,"content_block":{`+block+`}`)
}

func delta(index, body string) string {
	return event("content_block_delta", `"index":`+index+`,"delta":{`+body+`}`)
}

func closed(index string) string { return event("content_block_stop", `"index":`+index) }

func over(reason string) string {
	return event("message_delta", `"delta":{"stop_reason":"`+reason+`"},"usage":{"output_tokens":5}`) + event("message_stop", "")
}

func TestReader(t *testing.T) {
	bash := begin("0", `"type":"tool_use","id":"t1","name":"bash","input":{}`)
	args := func(index, piece string) string {
		return delta(index, `"type":"input_json_delta","partial_json":`+string(dialect.AppendJSONString(nil, piece)))
	}
	tests := []struct {
		name     string
		stream   string
		want     []string
		complete bool
	}{
		{"a cut call that the stream closed", bash + args("0", `{"a":"b`) + closed("0") + over("max_tokens"),
			[]string{"call 0 t1 bash", `arguments 0 {"a":"b`, "stop 3"}, true},
		{"a cut call that stays open", bash + args("0", `{"a":"b`) + over("max_tokens"),
			[]string{"call 0 t1 bash", `arguments 0 {"a":"b`, "stop 3"}, true},
		{"a whole call before the cut one", bash + args("0", `{"a":1}`) + closed("0") +
			begin("1", `"type":"tool_use","id":"t2","name":"read"`) + args("1", `{`) + closed("1") + over("max_tokens"),
			[]string{"call 0 t1 bash", `arguments 0 {"a":1}`, "end 0", "call 1 t2 read", "arguments 1 {", "stop 3"}, true},
		{"bad arguments are the model's mistake", bash + args("0", `{"a":"b`) + closed("0") + over("tool_use"),
			[]string{"call 0 t1 bash", `arguments 0 {"a":"b`, "end 0", "stop 2"}, true},
		{"arguments that are no object", bash + args("0", `["a"]`) + closed("0") + over("tool_use"),
			[]string{"call 0 t1 bash", `arguments 0 ["a"]`, "end 0", "stop 2"}, true},
		{"the last call may stay open", bash + args("0", `{"a":1}`) + over("tool_use"),
			[]string{"call 0 t1 bash", `arguments 0 {"a":1}`, "end 0", "stop 2"}, true},
		{"but not with half its arguments", bash + args("0", `{"a":`) + over("tool_use"),
			[]string{"call 0 t1 bash", `arguments 0 {"a":`, "stop 2"}, true},
		{"nor when the model did not stop for it", bash + args("0", `{"a":1}`) + over("end_turn"),
			[]string{"call 0 t1 bash", `arguments 0 {"a":1}`, "stop 1"}, true},
		{"a call without arguments", bash + closed("0") + over("tool_use"),
			[]string{"call 0 t1 bash", "end 0", "stop 2"}, true},
		{"a call without arguments that stays open", bash + over("tool_use"),
			[]string{"call 0 t1 bash", "end 0", "stop 2"}, true},
		{"a call cut before its first argument", bash + closed("0") + over("max_tokens"),
			[]string{"call 0 t1 bash", "stop 3"}, true},
		{"a call cut behind an empty piece", bash + args("0", "") + closed("0") + over("max_tokens"),
			[]string{"call 0 t1 bash", "arguments 0 ", "stop 3"}, true},
		{"a call without arguments before a refusal", bash + closed("0") + over("refusal"),
			[]string{"call 0 t1 bash", "stop 4"}, true},
		{"a whole call before one cut before its first argument", bash + args("0", `{"a":1}`) + closed("0") +
			begin("1", `"type":"tool_use","id":"t2","name":"read","input":{}`) + closed("1") + over("max_tokens"),
			[]string{"call 0 t1 bash", `arguments 0 {"a":1}`, "end 0", "call 1 t2 read", "stop 3"}, true},
		{"arguments at the start and again in pieces", begin("0", `"type":"tool_use","id":"t1","name":"bash","input":{"a":1}`) +
			args("0", "") + args("0", `{"a"`) + args("0", `:1}`) + closed("0") + over("tool_use"),
			[]string{"call 0 t1 bash", "arguments 0 ", `arguments 0 {"a"`, "arguments 0 :1}", "end 0", "stop 2"}, true},
		{"two blocks of reasoning without a text", begin("0", `"type":"thinking","thinking":"","signature":""`) +
			delta("0", `"type":"signature_delta","signature":"A"`) + delta("0", `"type":"signature_delta","signature":"B"`) + closed("0") +
			begin("1", `"type":"thinking"`) + delta("1", `"type":"signature_delta","signature":"C"`) + over("end_turn"),
			[]string{"signature AB", "signature C", "stop 1"}, true},
		{"reasoning that stays open ends before the text", begin("0", `"type":"thinking","signature":"A"`) +
			delta("0", `"type":"thinking_delta","thinking":"hm"`) + begin("1", `"type":"text","text":"hi"`) + over("end_turn"),
			[]string{"reasoning hm", "signature A", "text hi", "stop 1"}, true},
		{"what the reader does not know is passed over", begin("0", `"type":"server_tool_use","id":"s","name":"x","input":{}`) + args("0", "{}") + closed("0") +
			begin("1", `"type":"fallback"`) + event("content_block_grow", "") + begin("2", `"type":"text","text":""`) +
			delta("2", `"type":"citations_delta","citation":{"text":"no"}`) + delta("7", `"type":"text_delta","text":"no"`) +
			args("2", "no") + delta("2", `"type":"text_delta","text":"yes"`) + "data: [DONE]\n\n" + over("end_turn"),
			[]string{"text yes", "stop 1"}, true},
		{"an event without a name", `data: {"index":0,"content_block":{"text":"a","type":"text"},"type":"content_block_start"}` + "\n\n" + over("end_turn"),
			[]string{"text a", "stop 1"}, true},
		{"nothing after the end", over("end_turn") + begin("0", `"type":"text","text":"no"`), []string{"stop 1"}, true},
		{"no reason to stop", begin("0", `"type":"text","text":"a"`) + event("message_stop", ""), []string{"text a"}, false},
		{"no end", event("message_delta", `"delta":{"stop_reason":"end_turn"}`), nil, false},
		{"a later null keeps the reason", event("message_delta", `"delta":{"stop_reason":"end_turn"}`) +
			event("message_delta", `"delta":{"stop_reason":null}`) + event("message_stop", ""), []string{"stop 1"}, true},
		{"escapes", begin("0", `"type":"text","text":"\u00e9\ud83d\ude48\/\"\\\n\H"`) + over("end_turn"),
			[]string{"text é\U0001F648/\"\\\n\\H", "stop 1"}, true},
		{"a pair in two pieces", begin("0", `"type":"text","text":"\ud83d"`) + delta("0", `"type":"text_delta","text":"\ude48"`) + over("end_turn"),
			[]string{"text \xed\xa0\xbd", "text \xed\xb9\x88", "stop 1"}, true},
		{"stop: stop_sequence", over("stop_sequence"), []string{"stop 1"}, true},
		{"stop: pause_turn", over("pause_turn"), []string{"stop 1"}, true},
		{"stop: sensitive", over("sensitive"), []string{"stop 4"}, true},
		{"stop: the window", over("model_context_window_exceeded"), []string{"stop 5"}, true},
		{"stop: a new word", over("something_new"), []string{"stop 6"}, true},
		{"stop: the schema was not kept", over("schema_enforcement_failed"), []string{"stop 8"}, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := feed(test.stream)
			if got.err != "" || !slices.Equal(got.events, test.want) || got.complete != test.complete {
				t.Errorf("the stream gives\n%q\nwant\n%q\ncomplete %t, error %q", got.events, test.want, got.complete, got.err)
			}
			for cut := range len(test.stream) {
				if again := feed(test.stream[:cut], test.stream[cut:]); !again.equal(got) {
					t.Fatalf("cut at byte %d the stream gives\n%+v", cut, again)
				}
			}
		})
	}
}

func TestUsageIsTheWholeCountSoFar(t *testing.T) {
	stream := event("message_start", `"message":{"usage":{"input_tokens":10,"cache_creation_input_tokens":30,"cache_read_input_tokens":20,`+
		`"cache_creation":{"ephemeral_5m_input_tokens":25,"ephemeral_1h_input_tokens":5},"output_tokens":1}}`) +
		event("message_delta", `"delta":{},"usage":{"output_tokens":40,"input_tokens":null}`) +
		event("message_delta", `"usage":{"output_tokens":50,"output_tokens_details":{"thinking_tokens":7}},"delta":{"stop_reason":"end_turn"}`) +
		event("message_stop", "")
	first := dialect.Usage{Input: 10, CachedInput: 20, CacheWrite: 30, CacheWriteLong: 5, Output: 1}
	second, third := first, first
	second.Output = 40
	third.Output, third.Reasoning = 50, 7
	var got []dialect.Usage
	r := Family{}.NewReader(dialect.ModelRecord{})
	if err := r.Feed([]byte(stream), func(e dialect.Event) {
		if e.Kind == dialect.EventUsage {
			got = append(got, e.Usage)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if want := []dialect.Usage{first, second, third}; !reflect.DeepEqual(got, want) {
		t.Errorf("the counts are\n%+v\nwant\n%+v", got, want)
	}
}

func TestErrorsInsideTheStream(t *testing.T) {
	failure := func(kind, message string) string {
		return event("error", `"error":{"type":"`+kind+`","message":"`+message+`"}`)
	}
	tests := []struct {
		name, stream string
		fault        dialect.Fault
		detail       string
	}{
		{"overloaded", failure("overloaded_error", "Overloaded"), dialect.FaultRetry, "overloaded_error"},
		{"rate limit", failure("rate_limit_error", "secret words"), dialect.FaultRetry, "rate_limit_error"},
		{"timeout", failure("timeout_error", ""), dialect.FaultRetry, "timeout_error"},
		{"an unexpected fault", failure("api_error", "secret words"), dialect.FaultRetry, "api_error"},
		{"a limit of the account", failure("api_error", "quota exceeded"), dialect.FaultFinal, "api_error"},
		{"billing", failure("billing_error", "x"), dialect.FaultFinal, "billing_error"},
		{"a bad request", failure("invalid_request_error", "secret words"), dialect.FaultFinal, "invalid_request_error"},
		{"too long", failure("invalid_request_error", "prompt is too long: 213462 tokens > 200000 maximum"), dialect.FaultTooLong, "invalid_request_error"},
		{"too large", failure("request_too_large", "x"), dialect.FaultTooLong, "request_too_large"},
		{"a strange type", failure("Secret words", "x"), dialect.FaultFinal, "error without a type"},
		{"no type", event("error", `"error":"secret words"`), dialect.FaultFinal, "error without a type"},
		{"no JSON", "event: message_stop\ndata: {\"type\":\n\n", dialect.FaultRetry, "an event is not JSON"},
		{"no object", "event: message_stop\ndata: 1\n\n", dialect.FaultRetry, "an event is not JSON"},
		{"something behind the object", "event: message_stop\ndata: {}{}\n\n", dialect.FaultRetry, "an event is not JSON"},
	}
	for _, test := range tests {
		r := Family{}.NewReader(dialect.ModelRecord{})
		none := func(dialect.Event) { t.Errorf("%s: an event came with the error", test.name) }
		err := r.Feed([]byte(test.stream+over("end_turn")), none)
		var got *dialect.StreamError
		if !errors.As(err, &got) || got.Fault != test.fault || got.Detail != test.detail {
			t.Errorf("%s: the error is %#v", test.name, err)
		}
		if again := r.Feed([]byte(over("end_turn")), none); again != err {
			t.Errorf("%s: the next call returns %v", test.name, again)
		}
		if r.Complete() {
			t.Errorf("%s: the answer is complete", test.name)
		}
	}

	r := Family{}.NewReader(dialect.ModelRecord{})
	err := r.Feed([]byte("data: "+strings.Repeat("x", sse.MaxEvent+1)), func(dialect.Event) {})
	if !errors.Is(err, sse.ErrTooLong) || r.Complete() {
		t.Errorf("an event that is too long gives %v", err)
	}
}

// TestReadingAllocatesNothing feeds every kind of delta to a reader whose buffers have grown.
func TestReadingAllocatesNothing(t *testing.T) {
	round := []byte(begin("0", `"type":"thinking","thinking":"","signature":""`) +
		delta("0", `"type":"thinking_delta","thinking":"h\u00e9 \"m\""`) + delta("0", `"type":"signature_delta","signature":"QUJD"`) + closed("0") +
		begin("1", `"type":"text","text":""`) + delta("1", `"type":"text_delta","text":"a \ud83d\ude48\n"`) + closed("1") + event("ping", "") +
		begin("2", `"type":"tool_use","id":"t1","name":"bash","input":{}`) + delta("2", `"type":"input_json_delta","partial_json":"{\"a\":1}"`) +
		closed("2") + event("message_delta", `"delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}`))
	r := Family{}.NewReader(dialect.ModelRecord{})
	events := 0
	emit := func(dialect.Event) { events++ }
	read := func() {
		if err := r.Feed(round, emit); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if events != 7 {
		t.Fatalf("a round gives %d events", events)
	}
	if n := testing.AllocsPerRun(100, read); n != 0 {
		t.Errorf("a round of %d events allocates %v times", events, n)
	}
}
