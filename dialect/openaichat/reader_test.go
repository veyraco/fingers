package openaichat

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
)

type streamFile struct {
	Name      string
	Deviation string
	Broken    bool
	Stream    []jsonText
	Expect    struct {
		Events []struct {
			Type, Reason, ID, Name string
			ContentIndex           int
			Delta                  jsonText
		}
		Message struct {
			RawStopReason string
			Content       []struct {
				Type      string
				Signature string
			}
			Usage struct{ Input, Output, CacheRead, CacheWrite, Reasoning uint64 }
		}
	}
}

func (f *streamFile) bytes() []byte {
	var out []byte
	for _, piece := range f.Stream {
		out = append(out, piece...)
	}
	return out
}

// reading is everything a reader said about a stream. It is comparable by its text.
type reading struct {
	events   []string // without the usage and what goes back with the reasoning
	opaque   []string
	usage    dialect.Usage
	served   dialect.Served
	complete bool
	err      error
}

func (r *reading) emit(e dialect.Event) {
	switch e.Kind {
	case dialect.EventTextDelta:
		r.events = append(r.events, fmt.Sprintf("text %q", e.Text))
	case dialect.EventReasoning:
		if e.Opaque != nil {
			r.opaque = append(r.opaque, string(e.Opaque))
		} else {
			r.events = append(r.events, fmt.Sprintf("reasoning %q", e.Text))
		}
	case dialect.EventToolCallStart:
		r.events = append(r.events, fmt.Sprintf("start %d %q %q", e.Index, e.CallID, e.Tool))
	case dialect.EventToolCallArgs:
		r.events = append(r.events, fmt.Sprintf("arguments %d %q", e.Index, e.Text))
	case dialect.EventToolCallEnd:
		r.events = append(r.events, fmt.Sprintf("end %d", e.Index))
	case dialect.EventStop:
		r.events = append(r.events, fmt.Sprintf("stop %d", e.Stop))
	case dialect.EventUsage:
		r.usage = e.Usage
	}
}

func (r *reading) String() string {
	return fmt.Sprintf("%q %q %+v %+v %t %v", r.events, r.opaque, r.usage, r.served, r.complete, r.err)
}

// read gives the chunks to a new reader, each in memory that is overwritten afterwards.
func read(m dialect.ModelRecord, chunks ...[]byte) *reading {
	r := new(reading)
	reader := Family{}.NewReader(m)
	for _, chunk := range chunks {
		own := append([]byte(nil), chunk...)
		err := reader.Feed(own, r.emit)
		for i := range own {
			own[i] = '#'
		}
		if r.err != nil && err == nil {
			panic("the reader forgot its error")
		}
		r.err = err
	}
	r.complete = reader.Complete()
	r.served = dialect.ServedBy(reader)
	return r
}

func TestStreamsOfTheCorpusAtEveryCut(t *testing.T) {
	stops := map[string]dialect.StopReason{
		"stop": dialect.StopEnd, "length": dialect.StopMaxOutput, "toolUse": dialect.StopToolCalls,
	}
	// The one deviation that each file of engine/ is there for.
	deviations := map[string]string{
		"openai-broken-in-tool-call":       "DV-17",
		"openai-output-limit-in-tool-call": "DV-17",
		"openai-reasoning-details":         "DV-30",
	}
	used := 0
	for _, path := range streamPaths(t) {
		var f streamFile
		load(t, path, &f)
		if strings.Contains(path, "/engine/") {
			used++
			if f.Deviation == "" || f.Deviation != deviations[f.Name] || f.Name+".json" != filepath.Base(path) {
				t.Errorf("%s: deviation %q, name %q", path, f.Deviation, f.Name)
			}
			var recorded streamFile
			load(t, corpus+"streams/"+filepath.Base(path), &recorded)
			if !reflect.DeepEqual(f.Stream, recorded.Stream) {
				t.Errorf("%s: the stream is not the recorded one", path)
			}
		}
		t.Run(f.Name, func(t *testing.T) {
			var want []string
			calls := map[int]int{}
			// DV-33: the legacy code ends such an answer with an error, the engine with StopRefused.
			refused := f.Expect.Message.RawStopReason == "content_filter"
			for _, e := range f.Expect.Events {
				switch e.Type {
				case "text_delta":
					want = append(want, fmt.Sprintf("text %q", e.Delta))
				case "thinking_delta":
					want = append(want, fmt.Sprintf("reasoning %q", e.Delta))
				case "toolcall_start":
					calls[e.ContentIndex] = len(calls)
					want = append(want, fmt.Sprintf("start %d %q %q", calls[e.ContentIndex], e.ID, e.Name))
				case "toolcall_delta":
					if len(e.Delta) > 0 {
						want = append(want, fmt.Sprintf("arguments %d %q", calls[e.ContentIndex], e.Delta))
					}
				case "toolcall_end":
					want = append(want, fmt.Sprintf("end %d", calls[e.ContentIndex]))
				case "done":
					want = append(want, fmt.Sprintf("stop %d", stops[e.Reason]))
				case "error":
					if refused { // DV-33
						want = append(want, fmt.Sprintf("stop %d", dialect.StopRefused))
					}
				}
			}

			stream := f.bytes()
			whole := read(dialect.ModelRecord{Family: dialect.OpenAIChat}, stream)
			// Every recorded stream names its model and no tier.
			if want := (dialect.Served{Model: "model-1"}); whole.served != want {
				t.Errorf("the served model is %+v, want %+v", whole.served, want)
			}
			if !reflect.DeepEqual(whole.events, want) {
				t.Errorf("the events are\n%q, want\n%q", whole.events, want)
			}
			if whole.complete != (!f.Broken || refused) {
				t.Errorf("Complete is %t", whole.complete)
			}
			if u := f.Expect.Message.Usage; whole.usage != (dialect.Usage{
				Input: u.Input, CachedInput: u.CacheRead, CacheWrite: u.CacheWrite, Output: u.Output, Reasoning: u.Reasoning,
			}) {
				t.Errorf("the usage is %+v, want %+v", whole.usage, u)
			}
			var signatures []string
			for _, part := range f.Expect.Message.Content {
				if part.Type == "thinking" {
					signatures = append(signatures, part.Signature)
				}
			}
			if !sameSignatures(whole.opaque, signatures) {
				t.Errorf("the reasoning goes back with %q, want %q", whole.opaque, signatures)
			}

			for cut := range stream {
				if got := read(dialect.ModelRecord{Family: dialect.OpenAIChat}, stream[:cut], stream[cut:]); got.String() != whole.String() {
					t.Fatalf("cut at %d:\n got %v\nwant %v", cut, got, whole)
				}
			}
			var single [][]byte
			for i := range stream {
				single = append(single, stream[i:i+1])
			}
			if got := read(dialect.ModelRecord{Family: dialect.OpenAIChat}, single...); got.String() != whole.String() {
				t.Fatalf("byte by byte:\n got %v\nwant %v", got, whole)
			}
		})
	}
	if used != len(deviations) {
		t.Errorf("%d files of engine/ were used, want %d", used, len(deviations))
	}
}

// sameSignatures compares names of fields as texts and lists of details as JSON.
func sameSignatures(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		var g, w any
		if json.Unmarshal([]byte(got[i]), &g) != nil || json.Unmarshal([]byte(want[i]), &w) != nil {
			g, w = got[i], want[i]
		}
		if !reflect.DeepEqual(g, w) {
			return false
		}
	}
	return true
}

// chunkOf writes one event of a stream.
func chunkOf(delta, finish, rest string) string {
	if finish != "" {
		finish = `,"finish_reason":"` + finish + `"`
	}
	return `data: {"choices":[{"index":0,"delta":{` + delta + `}` + finish + `}]` + rest + "}\n\n"
}

func TestReader(t *testing.T) {
	const call = `"tool_calls":[{"index":0,"id":"a","function":{"name":"read","arguments":"{\"p\":1}"}}]`
	const half = `"tool_calls":[{"index":1,"id":"b","function":{"name":"read","arguments":"{\"p\":"}}]`
	for name, c := range map[string]struct {
		field  string
		stream string
		want   []string
		opaque []string
		usage  dialect.Usage
		open   bool // the stream does not end the answer
	}{
		"only whole calls end at the largest output": {
			stream: chunkOf(call, "", "") + chunkOf(half, "length", ""),
			want: []string{
				`start 0 "a" "read"`, `arguments 0 "{\"p\":1}"`, `start 1 "b" "read"`, `arguments 1 "{\"p\":"`, "end 0", "stop 3",
			},
		},
		"no call ends in a refused answer": {
			stream: chunkOf(call, "content_filter", ""),
			want:   []string{`start 0 "a" "read"`, `arguments 0 "{\"p\":1}"`, "stop 4"},
		},
		"no call ends for a reason nobody knows": {
			stream: chunkOf(call, "new_reason", ""),
			want:   []string{`start 0 "a" "read"`, `arguments 0 "{\"p\":1}"`, "stop 6"},
		},
		"calls end although the reason is stop": {
			stream: chunkOf(call, "stop", ""),
			want:   []string{`start 0 "a" "read"`, `arguments 0 "{\"p\":1}"`, "end 0", "stop 1"},
		},
		"the window is full": {stream: chunkOf("", "model_context_window_exceeded", ""), want: []string{"stop 5"}},
		"a start waits for the name": {
			stream: chunkOf(`"tool_calls":[{"index":0,"id":"a","function":{"arguments":"{"}}]`, "", "") +
				chunkOf(`"tool_calls":[{"index":0,"function":{"name":"read","arguments":"}"}}]`, "tool_calls", ""),
			want: []string{`start 0 "a" "read"`, `arguments 0 "{"`, `arguments 0 "}"`, "end 0", "stop 2"},
		},
		"calls without an index follow their ids": {
			stream: chunkOf(`"tool_calls":[{"id":"a","function":{"name":"x","arguments":"{"}},{"id":"b","function":{"name":"y","arguments":"{"}}]`, "", "") +
				chunkOf(`"tool_calls":[{"id":"a","function":{"arguments":"}"}},{"function":{"arguments":"}"}}]`, "tool_calls", ""),
			want: []string{
				`start 0 "a" "x"`, `arguments 0 "{"`, `start 1 "b" "y"`, `arguments 1 "{"`, `arguments 0 "}"`, `arguments 1 "}"`,
				"end 0", "end 1", "stop 2",
			},
		},
		"arguments as an object": {
			stream: chunkOf(`"tool_calls":[{"index":0,"id":"a","function":{"name":"x","arguments":{"p":"\n"}}}]`, "tool_calls", ""),
			want:   []string{`start 0 "a" "x"`, `arguments 0 "{\"p\":\"\\n\"}"`, "end 0", "stop 2"},
		},
		"a refusal is text": {
			stream: chunkOf(`"content":null,"refusal":"No."`, "", "") + chunkOf("", "stop", ""),
			want:   []string{`text "No."`, "stop 4"},
		},
		"reasoning stands before text in one chunk": {
			stream: chunkOf(`"content":"b","reasoning":"a","reasoning_content":"a"`, "stop", ""),
			want:   []string{`reasoning "a"`, `text "b"`, "stop 1"},
			opaque: []string{"reasoning_content"},
		},
		"the field of the record comes first": {
			field:  "reasoning",
			stream: chunkOf(`"reasoning_content":"no","reasoning":"yes"`, "stop", ""),
			want:   []string{`reasoning "yes"`, "stop 1"},
			opaque: []string{"reasoning"},
		},
		"the last count counts, also behind the stop": {
			stream: chunkOf(`"content":"a"`, "", `,"usage":{"prompt_tokens":10,"completion_tokens":1}`) +
				chunkOf("", "stop", "") +
				chunkOf(`"content":"late"`, "stop", "") +
				`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":4,"cache_write_tokens":2},"completion_tokens_details":{"reasoning_tokens":3}}}` +
				"\n\ndata: [DONE]\n\n",
			want:  []string{`text "a"`, "stop 1"},
			usage: dialect.Usage{Input: 4, CachedInput: 4, CacheWrite: 2, Output: 7, Reasoning: 3},
		},
		"details come in pieces": {
			stream: chunkOf(`"reasoning_details":[{"type":"reasoning.summary","summary":"a","index":0},{"type":"reasoning.summary","summary":"\"b","index":0,"id":"s"}]`, "", "") +
				chunkOf(`"reasoning_details":[{"type":"reasoning.encrypted","data":"x","id":"e"},{"type":"reasoning.encrypted","data":"y"},{"type":"new"}]`, "stop", ""),
			want: []string{"stop 1"},
			opaque: []string{
				`[{"type":"reasoning.summary","summary":"a\"b","index":0,"id":"s"},{"type":"reasoning.encrypted","data":"x","id":"e"},{"type":"reasoning.encrypted","data":"y"}]`,
			},
		},
		"a signature behind its text completes the entry": { // DV-30
			stream: chunkOf(`"reasoning_details":[{"type":"reasoning.text","text":"a","index":0},{"type":"reasoning.text","text":null,"index":7,"id":"i","signature":"s"}]`, "", "") +
				chunkOf(`"reasoning_details":[{"type":"reasoning.text","signature":"late"},{"type":"reasoning.text","text":"b"}]`, "stop", ""),
			want:   []string{"stop 1"},
			opaque: []string{`[{"type":"reasoning.text","text":"ab","index":0,"id":"i","signature":"s"}]`},
		},
		"a signature without a text before it is dropped": { // DV-30
			stream: chunkOf(`"reasoning_details":[{"type":"reasoning.text","signature":"s"},{"type":"reasoning.summary","summary":"a"},{"type":"reasoning.text","signature":"s"},{"type":"reasoning.summary"}]`, "stop", ""),
			want:   []string{"stop 1"},
			opaque: []string{`[{"type":"reasoning.summary","summary":"a"}]`},
		},
		"the end of the stream is not the end of the answer": {
			stream: chunkOf(`"content":"a"`, "", "") + "data: [DONE]\n\n",
			want:   []string{`text "a"`},
			open:   true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := dialect.ModelRecord{Family: dialect.OpenAIChat, Switches: dialect.Switches{ReasoningField: c.field}}
			got := read(m, []byte(c.stream))
			want := &reading{events: c.want, opaque: c.opaque, usage: c.usage, complete: !c.open}
			if got.String() != want.String() {
				t.Errorf("\n got %v\nwant %v", got, want)
			}
		})
	}
}

func TestReaderErrors(t *testing.T) {
	for name, c := range map[string]struct {
		event  string
		fault  dialect.Fault
		detail string
	}{
		"a router's limit": {
			`{"error":{"code":429,"message":"secret-model is busy"},"choices":[{"delta":{"content":""},"finish_reason":"error"}]}`,
			dialect.FaultRetry, "code 429",
		},
		"a long conversation": {
			`{"error":{"message":"secret-model has a limit","type":"invalid_request_error","code":"context_length_exceeded"}}`,
			dialect.FaultTooLong, "type invalid_request_error, code context_length_exceeded",
		},
		"a text only":         {`{"error":"secret-model does not exist"}`, dialect.FaultFinal, "without a type or a code"},
		"an error object":     {`{"object":"error","message":"secret-model","type":"BadRequestError","code":400}`, dialect.FaultFinal, "type BadRequestError, code 400"},
		"a broken network":    {`{"choices":[{"delta":{},"finish_reason":"network_error"}]}`, dialect.FaultRetry, "finish_reason: network_error"},
		"a chunk that broke":  {`{"choices":[{"delta":{"content":"secret-model"`, dialect.FaultRetry, "a chunk is not JSON"},
		"something else":      {`<html>secret-model</html>`, dialect.FaultRetry, "a chunk is not JSON"},
		"a type with a text":  {`{"error":{"type":"secret-model is down","code":null}}`, dialect.FaultFinal, "without a type or a code"},
		"two values in a row": {`{"choices":[]} {}`, dialect.FaultRetry, "a chunk is not JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			// The error counts behind a reason to stop too, and nothing behind it is read.
			for _, before := range []string{"", chunkOf(`"content":"a"`, "stop", "")} {
				if before != "" && strings.Contains(c.event, "network_error") {
					continue // the reason to stop came already
				}
				got := read(dialect.ModelRecord{}, []byte(before+"data: "+c.event+"\n\n"+chunkOf(`"content":"b"`, "stop", "")))
				var failure *dialect.StreamError
				if !errors.As(got.err, &failure) {
					t.Fatalf("the error is %v", got.err)
				}
				if failure.Fault != c.fault || failure.Detail != c.detail {
					t.Errorf("got %d %q, want %d %q", failure.Fault, failure.Detail, c.fault, c.detail)
				}
				if got.complete || strings.Contains(fmt.Sprint(got.events), `"b"`) {
					t.Errorf("the reading went on: %v", got)
				}
			}
		})
	}
}

func TestReaderAllocatesNothingPerEvent(t *testing.T) {
	reader := Family{}.NewReader(dialect.ModelRecord{Family: dialect.OpenAIChat})
	events := 0
	emit := func(dialect.Event) { events++ }
	feed := func(chunk []byte) {
		if err := reader.Feed(chunk, emit); err != nil {
			t.Fatal(err)
		}
	}
	const who = `,"model":"model-1","service_tier":"default"`
	chunks := [][]byte{
		[]byte(chunkOf(`"reasoning_content":"a\nb"`, "", who)),
		[]byte(chunkOf(`"content":"plain text"`, "", `,"model":"model\u002d1","service_tier":null`)),
		[]byte(chunkOf(`"content":"with \"escapes\" \ud83d\ude48"`, "", `,"usage":{"prompt_tokens":10,"completion_tokens":1}`)),
		[]byte(chunkOf(`"tool_calls":[{"index":0,"id":"a","function":{"name":"write","arguments":"{\"t\":\"x\"}"}}]`, "", "")),
	}
	for _, chunk := range chunks {
		feed(chunk)
	}
	events = 0
	if n := testing.AllocsPerRun(200, func() {
		for _, chunk := range chunks {
			feed(chunk)
		}
	}); n != 0 {
		t.Errorf("%v allocations for %d events", n, len(chunks))
	}
	if events < 4*200 {
		t.Errorf("only %d events", events)
	}
}

// checkReading fails when a reading breaks a rule that holds for every stream, a damaged one too.
func checkReading(t testing.TB, stream []byte, cuts []int) {
	t.Helper()
	var chunks [][]byte
	from := 0
	for _, cut := range cuts {
		cut = min(max(cut, from), len(stream))
		chunks = append(chunks, stream[from:cut])
		from = cut
	}
	chunks = append(chunks, stream[from:])
	whole, got := read(dialect.ModelRecord{}, stream), read(dialect.ModelRecord{}, chunks...)
	if got.String() != whole.String() {
		t.Fatalf("cut at %v:\n got %v\nwant %v\nstream %q", cuts, got, whole, stream)
	}
	started, ended, stops := map[string]bool{}, map[string]bool{}, 0
	for _, e := range whole.events {
		word, rest, _ := strings.Cut(e, " ")
		number, _, _ := strings.Cut(rest, " ")
		if stops > 0 {
			t.Fatalf("%q behind the stop: %v", e, whole)
		}
		switch word {
		case "start":
			if started[number] {
				t.Fatalf("a second start: %v", whole)
			}
			started[number] = true
		case "arguments", "end":
			if !started[number] || ended[number] {
				t.Fatalf("%q does not belong to an open call: %v", e, whole)
			}
			ended[number] = word == "end"
		case "stop":
			stops++
		}
	}
	if whole.complete != (stops == 1 && whole.err == nil) {
		t.Fatalf("Complete is %t: %v", whole.complete, whole)
	}
	if len(ended) > 0 && stops == 0 {
		for number := range ended {
			if ended[number] {
				t.Fatalf("call %s ended in an answer that did not: %v", number, whole)
			}
		}
	}
}

func TestDamagedStreams(t *testing.T) {
	random := rand.New(rand.NewPCG(13, 1))
	var streams [][]byte
	for _, path := range streamPaths(t) {
		var f streamFile
		load(t, path, &f)
		streams = append(streams, f.bytes())
	}
	for range 5000 {
		stream := append([]byte(nil), streams[random.IntN(len(streams))]...)
		for range random.IntN(4) {
			at := random.IntN(len(stream))
			switch random.IntN(3) {
			case 0:
				stream[at] = `{}[]",:\ 0nul`[random.IntN(12)]
			case 1:
				end := min(len(stream), at+random.IntN(12))
				stream = append(stream[:at], stream[end:]...)
			case 2:
				other := streams[random.IntN(len(streams))]
				stream = append(stream[:at:at], other[random.IntN(len(other)):]...)
			}
			if len(stream) == 0 {
				stream = []byte("\n")
			}
		}
		var cuts []int
		for at := 0; at < len(stream); at += 1 + random.IntN(200) {
			cuts = append(cuts, at)
		}
		checkReading(t, stream, cuts)
	}
}

func FuzzReader(f *testing.F) {
	for _, path := range streamPaths(f) {
		var file streamFile
		load(f, path, &file)
		f.Add(file.bytes(), uint16(7), uint16(300))
	}
	f.Fuzz(func(t *testing.T, stream []byte, a, b uint16) {
		checkReading(t, stream, []int{int(min(a, b)), int(max(a, b))})
	})
}

// A list that an older session stored goes back only when every entry of it is whole (DV-30 is about the stream alone).
func TestAStoredEntryWithoutItsTextIsRefused(t *testing.T) {
	const whole = `{"type":"reasoning.text","text":"a","signature":"s"}`
	if !areDetails([]byte("[" + whole + "]")) {
		t.Error("a whole entry is refused")
	}
	for _, bare := range []string{`{"type":"reasoning.text","signature":"s"}`, `{"type":"reasoning.text","text":null,"signature":"s"}`} {
		if areDetails([]byte("["+whole+","+bare+"]")) || areDetails([]byte("["+bare+"]")) {
			t.Errorf("%s is taken", bare)
		}
	}
}
