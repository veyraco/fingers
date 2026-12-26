package geminigenerate_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
	gemini "github.com/veyraco/fingers/dialect/geminigenerate"
)

var family = gemini.Family{}

func golden(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/v0.7.0/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func record() dialect.ModelRecord {
	return dialect.ModelRecord{Family: gemini.Name}
}

func piece(t *testing.T, b dialect.Block) []byte {
	t.Helper()
	out, err := family.EncodePiece(b)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func answer(author string) dialect.Block {
	return dialect.Block{Kind: dialect.BlockAnswer, Author: dialect.Author{Family: author}, Parts: []dialect.AnswerPart{
		{Kind: dialect.AnswerReasoning, Text: []byte("Two files."), Opaque: []byte("c2lnMQ==")},
		{Kind: dialect.AnswerText, Text: []byte("Two reads."), Opaque: []byte("c2lnMw==")},
		{Kind: dialect.AnswerToolCall, CallID: "c1", Tool: "read", Arguments: []byte(`{"path": "a.txt"}`),
			Opaque: []byte("c2lnMg==")},
		{Kind: dialect.AnswerToolCall, CallID: "gemini-noid-r-1", Tool: "read", Arguments: []byte(`{"path":"b.txt"}`)},
		// The provider puts the signature of an answer without a call on a text part, often an empty one.
		{Kind: dialect.AnswerText, Text: []byte(""), Opaque: []byte("c2lnNA==")},
	}}
}

func TestRequestBytes(t *testing.T) {
	tools := []dialect.ToolDef{{Name: "read", Description: "Read a file.",
		Schema: []byte(`{"type": "object", "properties": {"path": {"type": "string"}}, "required": ["path"]}`)}}
	parts := dialect.StableParts{Parts: []dialect.StablePart{{Text: []byte("Rules.")}, {Text: []byte("Job.")}}}
	prefix, err := family.EncodePrefix(parts, tools, record())
	if err != nil {
		t.Fatal(err)
	}
	results := dialect.Block{Kind: dialect.BlockResults, Results: []dialect.CallResult{
		{CallID: "c1", Tool: "read", Content: []dialect.ContentPart{
			{Kind: dialect.ContentText, Text: []byte("alpha")},
			{Kind: dialect.ContentImage, Image: dialect.ImageRef{MediaType: "image/png", Data: []byte{1, 2, 3}}},
		}},
		{CallID: "gemini-noid-r-1", Tool: "read", Body: []byte("no such file"), Failed: true},
	}}
	content := family.Assemble(prefix, [][]byte{
		piece(t, dialect.Block{Kind: dialect.BlockOrder, Text: []byte("Read a.txt and b.txt.")}),
		nil,
		piece(t, answer(gemini.Name)),
		piece(t, results),
	})
	temperature := float32(0.5)
	got := bytes.Join(family.Frame(dialect.CallOptions{
		StepOptions: dialect.StepOptions{Reasoning: "low", Temperature: &temperature, ForceTool: "read",
			Stop: &dialect.StopSequences{"END"}},
		Model: "never-in-the-body", MaxOutput: 1000, Stream: true,
		Switches: dialect.Switches{AdaptiveThinking: true},
	}, []byte(`Today.\n\n`), content), nil)
	if want := bytes.TrimSuffix(golden(t, "request.json"), []byte("\n")); !bytes.Equal(got, want) {
		t.Errorf("request\n got %s\nwant %s", got, want)
	}
}

func TestForeignAnswer(t *testing.T) {
	got := string(piece(t, answer(dialect.AnthropicMessages)))
	want := `{"role":"model","parts":[{"text":"Two reads."},{"functionCall":{"id":"c1","name":"read","args":{"path":"a.txt"}},` +
		`"thoughtSignature":"skip_thought_signature_validator"},` +
		`{"functionCall":{"name":"read","args":{"path":"b.txt"}}}]}`
	if got != want {
		t.Errorf("an answer of another family\n got %s\nwant %s", got, want)
	}
}

func TestOptions(t *testing.T) {
	schema := &dialect.OutputSchema{Schema: []byte(`{"type": "object"}`)}
	cases := []struct {
		name string
		o    dialect.CallOptions
		want string
	}{
		{"nothing", dialect.CallOptions{}, `{}`},
		{"a level", dialect.CallOptions{StepOptions: dialect.StepOptions{Reasoning: "max"},
			Switches: dialect.Switches{AdaptiveThinking: true}},
			`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"high","includeThoughts":true}}}`},
		{"the level minimal", dialect.CallOptions{StepOptions: dialect.StepOptions{Reasoning: "minimal"},
			Switches: dialect.Switches{AdaptiveThinking: true}},
			`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"low","includeThoughts":true}}}`},
		{"the level xhigh", dialect.CallOptions{StepOptions: dialect.StepOptions{Reasoning: "xhigh"},
			Switches: dialect.Switches{AdaptiveThinking: true}},
			`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"high","includeThoughts":true}}}`},
		{"off with levels", dialect.CallOptions{StepOptions: dialect.StepOptions{Reasoning: "off"},
			Switches: dialect.Switches{AdaptiveThinking: true}},
			`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"low"}}}`},
		{"a budget", dialect.CallOptions{StepOptions: dialect.StepOptions{Reasoning: "high"}, MaxOutput: 5000},
			`{"generationConfig":{"maxOutputTokens":5000,"thinkingConfig":` +
				`{"thinkingBudget":3976,"includeThoughts":true}}}`},
		{"off with a budget", dialect.CallOptions{StepOptions: dialect.StepOptions{Reasoning: "none"}},
			`{"generationConfig":{"thinkingConfig":{"thinkingBudget":0}}}`},
		{"a schema", dialect.CallOptions{StepOptions: dialect.StepOptions{OutputSchema: schema}},
			`{"generationConfig":{"responseMimeType":"application/json","responseJsonSchema":{"type":"object"}}}`},
	}
	for _, c := range cases {
		if got := string(bytes.Join(family.Frame(c.o, nil, dialect.Content{}), nil)); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
	err := family.CheckOptions(dialect.CallOptions{StepOptions: dialect.StepOptions{OutputSchema: schema}})
	if !errors.Is(err, gemini.ErrRequest) {
		t.Errorf("a schema for a model without one: %v", err)
	}
}

func TestNoToolsAndOwnSystemText(t *testing.T) {
	prefix, err := family.EncodePrefix(dialect.StableParts{}, []dialect.ToolDef{{Name: "read", Schema: []byte(`{}`)}},
		record())
	if err != nil {
		t.Fatal(err)
	}
	o := dialect.CallOptions{StepOptions: dialect.StepOptions{NoTools: true, ForceTool: "read"}}
	got := string(bytes.Join(family.Frame(o, []byte("Today."), family.Assemble(prefix, nil)), nil))
	want := `{"toolConfig":{"functionCallingConfig":{"mode":"NONE"}},"tools":[{"functionDeclarations":` +
		`[{"name":"read","description":"","parametersJsonSchema":{}}]}],` +
		`"systemInstruction":{"parts":[{"text":"Today."}]},"contents":[]}`
	if got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestRefusals(t *testing.T) {
	object := []byte(`{}`)
	for name, tool := range map[string]dialect.ToolDef{
		"deferred": {Name: "a", Schema: object, Deferred: true},
		"a name":   {Name: "a b", Schema: object},
		"a schema": {Name: "a", Schema: []byte(`[]`)},
	} {
		_, err := family.EncodePrefix(dialect.StableParts{}, []dialect.ToolDef{tool}, record())
		if !errors.Is(err, gemini.ErrRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, b := range map[string]dialect.Block{
		"a system block": {Kind: dialect.BlockSystem, Text: []byte("new")},
		"an image without bytes": {Kind: dialect.BlockUser,
			Content: []dialect.ContentPart{{Kind: dialect.ContentImage}}},
	} {
		if _, err := family.EncodePiece(b); !errors.Is(err, gemini.ErrRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// read feeds the chunks to a new reader and returns one line for every event.
func read(t *testing.T, chunks ...[]byte) (string, dialect.StreamReader, error) {
	t.Helper()
	var out strings.Builder
	r := family.NewReader(record())
	emit := func(e dialect.Event) {
		switch e.Kind {
		case dialect.EventTextDelta:
			fmt.Fprintf(&out, "text %q %q\n", e.Text, e.Opaque)
		case dialect.EventReasoning:
			fmt.Fprintf(&out, "reasoning %q %q\n", e.Text, e.Opaque)
		case dialect.EventToolCallStart:
			fmt.Fprintf(&out, "start %d %q %q %q\n", e.Index, e.CallID, e.Tool, e.Opaque)
		case dialect.EventToolCallArgs:
			fmt.Fprintf(&out, "args %d %q\n", e.Index, e.Text)
		case dialect.EventToolCallEnd:
			fmt.Fprintf(&out, "end %d\n", e.Index)
		case dialect.EventUsage:
			u := e.Usage
			fmt.Fprintf(&out, "usage %d %d %d %d\n", u.Input, u.CachedInput, u.Output, u.Reasoning)
		case dialect.EventStop:
			fmt.Fprintf(&out, "stop %d\n", e.Stop)
		}
	}
	for _, c := range chunks {
		if err := r.Feed(c, emit); err != nil {
			return out.String(), r, err
		}
	}
	return out.String(), r, nil
}

func TestStreamsCutAtEveryByte(t *testing.T) {
	for _, name := range []string{"tool-calls", "answer"} {
		stream, want := golden(t, name+".sse"), string(golden(t, name+".events"))
		for i := range len(stream) {
			got, r, err := read(t, stream[:i], stream[i:])
			if err != nil || got != want || !r.Complete() {
				t.Fatalf("%s cut at %d: %v, complete %v\n got %s\nwant %s", name, i, err, r.Complete(), got, want)
			}
		}
		_, r, _ := read(t, stream)
		served := dialect.ServedBy(r)
		if served.Model != "gemini-test-001" || name == "tool-calls" && served.Tier != dialect.TierStandard {
			t.Errorf("%s: served %+v", name, served)
		}
	}
}

func event(data string) []byte { return []byte("data: " + data + "\n\n") }

func TestStops(t *testing.T) {
	call := `{"functionCall":{"id":"c","name":"read","args":{}}}`
	for reason, want := range map[string]dialect.StopReason{
		"MAX_TOKENS": dialect.StopMaxOutput, "CONTINUATION": dialect.StopMaxOutput,
		"SAFETY": dialect.StopRefused, "PROHIBITED_CONTENT": dialect.StopRefused,
		"RECITATION": dialect.StopRefused, "MALFORMED_FUNCTION_CALL": dialect.StopFailed, "NEW_REASON": dialect.StopOther,
	} {
		got, _, err := read(t, event(`{"candidates":[{"content":{"parts":[`+call+`]},"finishReason":"`+reason+`"}]}`))
		// A call of an answer that did not finish is never ended.
		if err != nil || strings.Contains(got, "end ") || !strings.HasSuffix(got, fmt.Sprintf("stop %d\n", want)) {
			t.Errorf("%s: %v\n%s", reason, err, got)
		}
	}
	got, r, err := read(t, event(`{"promptFeedback":{"blockReason":"SAFETY"}}`))
	if err != nil || got != "stop 4\n" || !r.Complete() {
		t.Errorf("a blocked request: %v %q", err, got)
	}
	_, r, err = read(t, event(`{"candidates":[{"content":{"parts":[`+call+`]}}]}`))
	if err != nil || r.Complete() {
		t.Errorf("a stream without a reason to stop is complete: %v", err)
	}
}

func TestErrorsInTheStream(t *testing.T) {
	cases := []struct {
		data, detail string
		fault        dialect.Fault
	}{
		{`{"error":{"code":503,"status":"UNAVAILABLE","message":"busy"}}`, "UNAVAILABLE", dialect.FaultRetry},
		{`{"error":{"code":500,"status":"INTERNAL","message":"x"}}`, "INTERNAL", dialect.FaultRetry},
		{`{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"The input token count (9) exceeds the maximum"}}`,
			"INVALID_ARGUMENT", dialect.FaultTooLong},
		{`{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"bad"}}`, "INVALID_ARGUMENT", dialect.FaultFinal},
		{`{"broken`, "an event is not JSON", dialect.FaultRetry},
	}
	for _, c := range cases {
		_, r, err := read(t, event(c.data))
		var stream *dialect.StreamError
		if !errors.As(err, &stream) || stream.Fault != c.fault || stream.Detail != c.detail || r.Complete() {
			t.Errorf("%s: %v", c.data, err)
		}
	}
}
