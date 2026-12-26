package openairesponses_test

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openairesponses"
)

// request is one golden request: what goes in, and the file that holds the bytes that come out.
type request struct {
	record  dialect.Switches
	parts   []string // the first one is shared
	tools   []dialect.ToolDef
	blocks  []dialect.Block
	options dialect.StepOptions
	lead    string
	whole   bool // no stream
}

func record(s dialect.Switches) dialect.ModelRecord {
	return dialect.ModelRecord{Family: openairesponses.Name, Model: "alias", MaxOutput: 4096, Switches: s}
}

func body(t *testing.T, r request) []byte {
	t.Helper()
	f := openairesponses.Family{}
	stable := dialect.StableParts{}
	for _, text := range r.parts {
		stable.Parts = append(stable.Parts, dialect.StablePart{Kind: dialect.StableRules, Text: []byte(text)})
		stable.Shared = 1
	}
	prefix, err := f.EncodePrefix(stable, r.tools, record(r.record))
	if err != nil {
		t.Fatal(err)
	}
	var pieces [][]byte
	for _, b := range r.blocks {
		piece, err := f.EncodePiece(b)
		if err != nil {
			t.Fatal(err)
		}
		pieces = append(pieces, piece)
	}
	o := dialect.CallOptions{StepOptions: r.options, Model: "m-1", Stream: !r.whole, Switches: r.record}
	if !r.whole {
		o.MaxOutput = 4096
	}
	return bytes.Join(f.Frame(o, []byte(r.lead), f.Assemble(prefix, pieces)), nil)
}

func order(text string) dialect.Block {
	return dialect.Block{Kind: dialect.BlockOrder, Text: []byte(text)}
}

func image() dialect.ContentPart {
	return dialect.ContentPart{Kind: dialect.ContentImage, Image: dialect.ImageRef{MediaType: "image/png", Data: []byte("PNG")}}
}

func textPart(text string) dialect.ContentPart {
	return dialect.ContentPart{Kind: dialect.ContentText, Text: []byte(text)}
}

func thought(id string) dialect.AnswerPart {
	return dialect.AnswerPart{
		Kind:   dialect.AnswerReasoning,
		Text:   []byte("summary that is not sent as text"),
		Opaque: []byte(`{"id": "` + id + `", "type": "reasoning", "summary": [], "encrypted_content": "gAAA-` + id + `=="}`),
	}
}

func said(text string) dialect.AnswerPart {
	return dialect.AnswerPart{Kind: dialect.AnswerText, Text: []byte(text)}
}

func called(id, tool, arguments string) dialect.AnswerPart {
	return dialect.AnswerPart{Kind: dialect.AnswerToolCall, CallID: id, Tool: tool, Arguments: []byte(arguments)}
}

func answer(parts ...dialect.AnswerPart) dialect.Block {
	return dialect.Block{Kind: dialect.BlockAnswer, Parts: parts}
}

func tools() []dialect.ToolDef {
	return []dialect.ToolDef{
		{Name: "read", Description: "Reads a file.", Strict: true, Schema: []byte(
			`{"type": "object", "properties": {"path": {"type": "string"}, "limit": {"type": "integer"}}, "required": ["path"]}`)},
		{Name: "list", Description: "Lists.", Schema: []byte(`{"type": "object", "properties": {}}`)},
		{Name: "ref", Description: "Refers.", Strict: true, Schema: []byte(`{"type": "object", "$defs": {}}`)},
	}
}

func requests() map[string]request {
	return map[string]request{
		"plain": {parts: []string{"Rules.", "Agent."}, blocks: []dialect.Block{order("Say <hi> & \"bye\"")}},
		"tools_strict": {
			record: dialect.Switches{StrictTools: true}, tools: tools(), blocks: []dialect.Block{order("go")},
			options: dialect.StepOptions{ForceTool: "read"},
		},
		"tools_loose": {tools: tools(), blocks: []dialect.Block{order("go")}, options: dialect.StepOptions{NoTools: true}},
		"switches": {
			// NoStore, ThinkingFormat and MaxTokensField say nothing to this family.
			record: dialect.Switches{
				CacheKey: true, NoTemperature: true, OutputSchema: true, NoStore: true, ThinkingFormat: "qwen", MaxTokensField: "max_tokens",
			},
			blocks: []dialect.Block{order("go")},
			options: dialect.StepOptions{
				Reasoning: "high", Temperature: new(float32), CacheKey: strings.Repeat("k", 70), LongCache: true,
				OutputSchema: &dialect.OutputSchema{Schema: []byte(`{"type": "object", "additionalProperties": false}`)},
			},
		},
		"whole": {whole: true, blocks: []dialect.Block{order("go")}, options: dialect.StepOptions{Temperature: new(float32)}},
		"history": {
			parts: []string{"Rules."},
			blocks: []dialect.Block{
				{Kind: dialect.BlockOrder, Content: []dialect.ContentPart{textPart("look"), image()}},
				answer(thought("rs_1"), said("I will read."), thought("rs_2"), called("call_a", "read", `{"path": "a"}`),
					called("call_b", "read", `{"path`)),
				{Kind: dialect.BlockResults, Results: []dialect.CallResult{
					{CallID: "call_a", Content: []dialect.ContentPart{textPart("one"), textPart("two"), image()}},
					{CallID: "call_b", Body: []byte("bad arguments"), Failed: true},
					{CallID: "call_c"},
				}},
				{Kind: dialect.BlockNotice, Text: []byte("A limit is near.")},
				{Kind: dialect.BlockSystem, Text: []byte("Changed.")},
				answer(thought("rs_3")),
				answer(said("done"), thought("rs_4")),
			},
		},
		"no_developer_role": {
			record: dialect.Switches{NoDeveloperRole: true}, parts: []string{"Rules."},
			blocks: []dialect.Block{{Kind: dialect.BlockSystem, Text: []byte("Changed.")}},
		},
		"foreign_reasoning": {blocks: []dialect.Block{answer(
			dialect.AnswerPart{Kind: dialect.AnswerReasoning, Text: []byte("t"), Opaque: []byte("a-signature-of-another-family")},
			dialect.AnswerPart{Kind: dialect.AnswerReasoning, Opaque: []byte(`{"type":"reasoning","id":"rs_9","summary":[]}`)},
			said("ok"),
		)}},
		"lead":           {parts: []string{"Rules."}, lead: `Lead.\n`, blocks: []dialect.Block{order("go")}},
		"lead_no_system": {lead: `Lead.\n`, blocks: []dialect.Block{order("go")}},
	}
}

// The request bytes of dialect v0.6.0, one file for each case.
func TestTheRequestsOfTheFamily(t *testing.T) {
	for name, r := range requests() {
		t.Run(name, func(t *testing.T) {
			want, err := os.ReadFile("testdata/v0.6.0/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			got := body(t, r)
			if !json.Valid(got) {
				t.Errorf("the body is not JSON: %s", got)
			}
			if !bytes.Equal(got, bytes.TrimSuffix(want, []byte("\n"))) {
				t.Errorf("got\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// The journal is the state: the provider keeps nothing, whatever the switches say.
func TestNothingIsStoredAtTheProvider(t *testing.T) {
	for _, s := range []dialect.Switches{{}, {NoStore: true}} {
		got := body(t, request{record: s, blocks: []dialect.Block{order("go")}})
		if !bytes.Contains(got, []byte(`"store":false`)) || bytes.Contains(got, []byte("previous_response_id")) {
			t.Errorf("body: %s", got)
		}
	}
}

// The lead stands at the start of the system message, which is the first item of the input, however the bytes of the
// input are cut: they can come from a wire. Without a system text the lead gets a message of its own.
func TestTheLeadInDataThatIsCut(t *testing.T) {
	f := openairesponses.Family{}
	for name, c := range map[string]struct {
		record dialect.Switches
		parts  []dialect.StablePart
		blocks []dialect.Block
		want   string
	}{
		"developer": {
			parts:  []dialect.StablePart{{Kind: dialect.StableRules, Text: []byte("Rules.")}},
			blocks: []dialect.Block{order("go")},
			want:   `"input":[{"type":"message","role":"developer","content":"Lead.\nRules."},`,
		},
		"system": {
			record: dialect.Switches{NoDeveloperRole: true},
			parts:  []dialect.StablePart{{Kind: dialect.StableRules, Text: []byte("Rules.")}},
			want:   `"input":[{"type":"message","role":"system","content":"Lead.\nRules."}]`,
		},
		"a message of its own": {
			blocks: []dialect.Block{order("go")},
			want:   `"input":[{"type":"message","role":"developer","content":"Lead.\n"},{"type":"message","role":"user",`,
		},
		"no message at all": {
			record: dialect.Switches{NoDeveloperRole: true},
			want:   `"input":[{"type":"message","role":"system","content":"Lead.\n"}]`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			prefix, err := f.EncodePrefix(dialect.StableParts{Parts: c.parts}, nil, record(c.record))
			if err != nil {
				t.Fatal(err)
			}
			var pieces [][]byte
			for _, b := range c.blocks {
				piece, err := f.EncodePiece(b)
				if err != nil {
					t.Fatal(err)
				}
				pieces = append(pieces, piece)
			}
			content := f.Assemble(prefix, pieces)
			if len(content.Sections) != 1 || content.Sections[0].Name != dialect.SectionMessages {
				t.Fatalf("sections: %v", content.Sections)
			}
			input := bytes.Join(content.Sections[0].Data, nil)
			framed := func(data ...[]byte) []byte {
				cut := dialect.Content{Sections: []dialect.Section{{Name: dialect.SectionMessages, Data: data}}}
				o := dialect.CallOptions{Model: "m-1", Switches: c.record}
				return bytes.Join(f.Frame(o, []byte(`Lead.\n`), cut), nil)
			}
			whole := framed(input)
			if !json.Valid(whole) || !bytes.Contains(whole, []byte(c.want)) {
				t.Fatalf("body: %s", whole)
			}
			bytewise := make([][]byte, len(input))
			for at := range input {
				bytewise[at] = input[at : at+1]
				if got := framed(input[:at], input[at:]); !bytes.Equal(got, whole) {
					t.Errorf("cut at %d: %s", at, got)
				}
			}
			if got := framed(bytewise...); !bytes.Equal(got, whole) {
				t.Errorf("byte by byte: %s", got)
			}
		})
	}
}

// Half of a surrogate pair does not reach the provider from a tool's description either.
func TestHalfASurrogateInAToolDescription(t *testing.T) {
	half := string([]byte{0xed, 0xa0, 0x80})
	got := body(t, request{
		tools:  []dialect.ToolDef{{Name: "read", Description: "Reads" + half + " a file.", Schema: []byte(`{"type": "object"}`)}},
		blocks: []dialect.Block{order("go")},
	})
	if !bytes.Contains(got, []byte(`"description":"Reads a file."`)) {
		t.Errorf("body: %s", got)
	}
}

// An id that the format does not take is replaced, for the call and for its result alike.
func TestALongCallIDStaysOnePair(t *testing.T) {
	long, other := strings.Repeat("a", 90)+"1", strings.Repeat("a", 90)+"2"
	got := body(t, request{blocks: []dialect.Block{
		answer(called(long, "read", `{}`), called(other, "read", `{}`)),
		{Kind: dialect.BlockResults, Results: []dialect.CallResult{{CallID: long, Body: []byte("x")}, {CallID: other, Body: []byte("y")}}},
	}})
	var wire struct {
		Input []struct {
			CallID string `json:"call_id"`
		} `json:"input"`
	}
	if err := json.Unmarshal(got, &wire); err != nil || len(wire.Input) != 4 {
		t.Fatalf("%v: %s", err, got)
	}
	a, b := wire.Input[0].CallID, wire.Input[1].CallID
	if len(a) > 64 || a == b || wire.Input[2].CallID != a || wire.Input[3].CallID != b {
		t.Errorf("ids %q %q %q %q", a, b, wire.Input[2].CallID, wire.Input[3].CallID)
	}
}

// A later request of a run is the earlier one with more at its end, so the provider's cache holds.
func TestTheRequestOnlyGrows(t *testing.T) {
	blocks := []dialect.Block{order("go"), answer(thought("rs_1"), said("a")), order("more")}
	one := body(t, request{parts: []string{"Rules."}, blocks: blocks[:1]})
	all := body(t, request{parts: []string{"Rules."}, blocks: blocks})
	if !bytes.HasPrefix(all, bytes.TrimSuffix(one, []byte("]}"))) || len(all) <= len(one) {
		t.Errorf("%s\n%s", one, all)
	}
}

func TestWhatTheFamilyRefuses(t *testing.T) {
	f := openairesponses.Family{}
	other := record(dialect.Switches{})
	other.Family = dialect.OpenAIChat
	capped := record(dialect.Switches{})
	capped.ToolsPerRequest = 1
	object := []byte(`{}`)
	for name, c := range map[string]struct {
		tools []dialect.ToolDef
		m     dialect.ModelRecord
	}{
		"another family":    {nil, other},
		"a deferred tool":   {[]dialect.ToolDef{{Name: "a", Schema: object, Deferred: true}}, record(dialect.Switches{})},
		"a tool, no name":   {[]dialect.ToolDef{{Schema: object}}, record(dialect.Switches{})},
		"a schema, no JSON": {[]dialect.ToolDef{{Name: "a", Schema: []byte(`{`)}}, record(dialect.Switches{})},
		"too many tools":    {[]dialect.ToolDef{{Name: "a", Schema: object}, {Name: "b", Schema: object}}, capped},
	} {
		if _, err := f.EncodePrefix(dialect.StableParts{}, c.tools, c.m); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	// The format has no stop sequences; a schema needs the switch.
	stop := dialect.StopSequences{"x"}
	schema := &dialect.OutputSchema{Schema: object}
	for name, o := range map[string]dialect.CallOptions{
		"stop":   {StepOptions: dialect.StepOptions{Stop: &stop}},
		"schema": {StepOptions: dialect.StepOptions{OutputSchema: schema}},
	} {
		if err := dialect.CheckOptions(f, o); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	fine := dialect.CallOptions{StepOptions: dialect.StepOptions{OutputSchema: schema}, Switches: dialect.Switches{OutputSchema: true}}
	if err := dialect.CheckOptions(f, fine); err != nil {
		t.Error(err)
	}
	if _, err := f.EncodePiece(dialect.Block{Kind: dialect.BlockSystem, System: dialect.SystemChange{ToolsRemoved: []string{"a"}}}); err == nil {
		t.Error("a change of tools was taken")
	}
}
