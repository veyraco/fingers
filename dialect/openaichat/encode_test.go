package openaichat

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/dialect"
)

const lead = `You are \"Lead\".\n\n`

func text(s string) dialect.ContentPart {
	return dialect.ContentPart{Kind: dialect.ContentText, Text: []byte(s)}
}

func image() dialect.ContentPart {
	return dialect.ContentPart{
		Kind: dialect.ContentImage, Image: dialect.ImageRef{MediaType: "image/png", Data: []byte("png bytes?")},
	}
}

func say(kind dialect.BlockKind, s string) dialect.Block {
	return dialect.Block{Kind: kind, Text: []byte(s)}
}

func answer(parts ...dialect.AnswerPart) dialect.Block {
	return dialect.Block{Kind: dialect.BlockAnswer, Parts: parts}
}

func said(s string) dialect.AnswerPart {
	return dialect.AnswerPart{Kind: dialect.AnswerText, Text: []byte(s)}
}

func thought(s, opaque string) dialect.AnswerPart {
	return dialect.AnswerPart{Kind: dialect.AnswerReasoning, Text: []byte(s), Opaque: []byte(opaque)}
}

func called(id, arguments string) dialect.AnswerPart {
	return dialect.AnswerPart{Kind: dialect.AnswerToolCall, CallID: id, Tool: "read", Arguments: []byte(arguments)}
}

func results(r ...dialect.CallResult) dialect.Block {
	return dialect.Block{Kind: dialect.BlockResults, Results: r}
}

func result(id, body string) dialect.CallResult {
	return dialect.CallResult{CallID: id, Tool: "read", Body: []byte(body)}
}

// plainRecord is a provider of the format's plain form, markRecord one that takes cache marks.
func plainRecord() dialect.ModelRecord {
	return dialect.ModelRecord{
		Family: dialect.OpenAIChat, Images: true, Switches: dialect.Switches{StrictTools: true, CacheKey: true},
	}
}

func markRecord() dialect.ModelRecord {
	return dialect.ModelRecord{
		Family: dialect.OpenAIChat, Images: true,
		CacheMarks: true, CacheDefault: 5 * time.Minute, CacheLong: time.Hour,
		Switches: dialect.Switches{StrictTools: true, NoDeveloperRole: true, ThinkingFormat: "openrouter"},
	}
}

func stableParts() dialect.StableParts {
	return dialect.StableParts{
		Parts: []dialect.StablePart{
			{Kind: dialect.StableRules, Text: []byte("You are careful.")},
			{Kind: dialect.StableSkillIndex, Text: []byte("Skills: none.")},
			{Kind: dialect.StableOrganization},
			{Kind: dialect.StableAgent, Text: []byte(`Call the person "Ada" — always.`)},
		},
		Shared: 2,
	}
}

func tools() []dialect.ToolDef {
	return []dialect.ToolDef{
		{
			Name: "read", Description: "Read a file.", Strict: true,
			Schema: []byte(`{"type": "object", "properties": {"path": {"type": "string"}, "limit": {"type": "integer"}}, "required": ["path"]}`),
		},
		{
			Name: "bash", Description: "Run <a> command & wait.",
			Schema: []byte(`{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}`),
		},
	}
}

func conversation() []dialect.Block {
	memory := say(dialect.BlockMemory, "Memory: likes tea.")
	memory.Mark = true
	return []dialect.Block{
		memory,
		say(dialect.BlockOrder, "Compare a.txt and the picture.\nThen stop."),
		answer(
			thought("Two reads.", "reasoning_content"), said("Both at once."),
			called("call_1", `{ "path": "a.txt", "limit": 10 }`), called("call_2", `{"path":"b.png"}`),
		),
		results(result("call_1", "alpha"), dialect.CallResult{CallID: "call_2", Content: []dialect.ContentPart{image()}}),
		say(dialect.BlockSteer, "Shorter, please."),
	}
}

func options() dialect.CallOptions {
	temperature := float32(0.2)
	return dialect.CallOptions{
		StepOptions: dialect.StepOptions{Reasoning: "high", Temperature: &temperature, CacheKey: "run-1"},
		Model:       "model-1", MaxOutput: 32000, Stream: true,
	}
}

// The golden files pin every byte and the order of the keys. They were not written by this package.
func TestGoldenBodies(t *testing.T) {
	routed := options()
	routed.Temperature = nil
	long := stableParts()
	long.MarkLife = time.Hour
	kept := conversation()
	kept[0].MarkLife = time.Hour
	led := markRecord()
	led.Lead = true
	for name, body := range map[string][]byte{
		"plain-answer": request(t, stableParts(), nil, []dialect.Block{say(dialect.BlockUser, "Say hello.")}, plainRecord(),
			dialect.CallOptions{Model: "model-1", MaxOutput: 1000, Stream: true}, ""),
		"parallel-calls":  request(t, stableParts(), tools(), conversation(), plainRecord(), options(), ""),
		"lead":            request(t, stableParts(), tools(), conversation(), plainRecord(), options(), lead),
		"marks":           request(t, stableParts(), tools(), conversation(), markRecord(), routed, ""),
		"marks-long-lead": request(t, long, tools(), kept, led, routed, lead),
	} {
		want, err := os.ReadFile("testdata/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		if want = bytes.TrimSuffix(want, []byte("\n")); !bytes.Equal(body, want) {
			t.Errorf("%s:\n got %s\nwant %s", name, body, want)
		}
	}
}

// No hop changes a section: its bytes stand in the body as Assemble gave them, and a lead goes in at one place.
func TestTheSectionsStandInTheBodyAsTheyAre(t *testing.T) {
	for _, m := range []dialect.ModelRecord{plainRecord(), markRecord()} {
		p, pieces := encode(t, stableParts(), tools(), conversation(), m)
		c := Family{}.Assemble(p, pieces)
		o := options()
		o.Switches = m.Switches
		body := flat(Family{}.Frame(o, nil, c))
		rest := body
		for i, s := range c.Sections {
			if want := []string{dialect.SectionTools, dialect.SectionMessages}[i]; s.Name != want {
				t.Fatalf("section %d is %q, want %q", i, s.Name, want)
			}
			_, after, found := bytes.Cut(rest, slices.Concat([]byte(`,"`+s.Name+`":`), flat(s.Data)))
			if !found {
				t.Fatalf("the section %q is not in the body %s", s.Name, body)
			}
			rest = after
		}
		if string(rest) != "}" {
			t.Errorf("behind the sections stands %q", rest)
		}

		// A wire cuts the sections anywhere: into single bytes here.
		var cut dialect.Content
		for _, s := range c.Sections {
			var single net.Buffers
			for _, b := range flat(s.Data) {
				single = append(single, []byte{b}, nil)
			}
			cut.Sections = append(cut.Sections, dialect.Section{Name: s.Name, Data: single})
		}
		if got := flat(Family{}.Frame(o, nil, cut)); !bytes.Equal(got, body) {
			t.Errorf("other buffers give another body: %s", got)
		}
		led := flat(Family{}.Frame(o, []byte(lead), c))
		if got := flat(Family{}.Frame(o, []byte(lead), cut)); !bytes.Equal(got, led) {
			t.Errorf("other buffers give another place for the lead: %s", got)
		}
		if bytes.Equal(led, body) || !bytes.Equal(bytes.Replace(led, []byte(lead), nil, 1), body) {
			t.Errorf("the lead changed more than its place: %s", led)
		}
	}
}

func TestALeadWithoutASystemTextGetsAMessageOfItsOwn(t *testing.T) {
	for _, c := range []struct {
		noDeveloper bool
		blocks      []dialect.Block
		want        string
	}{
		{false, []dialect.Block{say(dialect.BlockUser, "Hi")}, `[{"role":"developer","content":"L"},{"role":"user","content":"Hi"}]`},
		{true, nil, `[{"role":"system","content":"L"}]`},
	} {
		m := plainRecord()
		m.Switches.NoDeveloperRole = c.noDeveloper
		body := request(t, dialect.StableParts{}, nil, c.blocks, m, dialect.CallOptions{Model: "m"}, "L")
		if want := `{"model":"m","store":false,"messages":` + c.want + `}`; string(body) != want {
			t.Errorf("got %s, want %s", body, want)
		}
	}
}

func TestFrameWritesTheOptions(t *testing.T) {
	half := float32(0.5)
	long := strings.Repeat("é", 70)
	for name, c := range map[string]struct {
		o    dialect.CallOptions
		want string
	}{
		"nothing": {dialect.CallOptions{}, `"store":false`},
		"a provider that sends its usage without being asked": {
			dialect.CallOptions{Stream: true, Switches: dialect.Switches{UsageInStream: dialect.UsageLastChunk, NoStore: true}},
			`"stream":true`,
		},
		"max_tokens": {
			dialect.CallOptions{MaxOutput: 5, Switches: dialect.Switches{NoStore: true, MaxTokensField: "max_tokens"}},
			`"max_tokens":5`,
		},
		"no temperature": {
			dialect.CallOptions{
				StepOptions: dialect.StepOptions{Temperature: &half}, Switches: dialect.Switches{NoTemperature: true},
			}, `"store":false`,
		},
		"a forced tool": {
			dialect.CallOptions{StepOptions: dialect.StepOptions{ForceTool: "read"}, Switches: dialect.Switches{NoStore: true}},
			`"tool_choice":{"type":"function","function":{"name":"read"}}`,
		},
		"no tool wins over a forced one": {
			dialect.CallOptions{
				StepOptions: dialect.StepOptions{ForceTool: "read", NoTools: true}, Switches: dialect.Switches{NoStore: true},
			}, `"tool_choice":"none"`,
		},
		"thinking off": {
			dialect.CallOptions{
				StepOptions: dialect.StepOptions{Reasoning: "none"},
				Switches:    dialect.Switches{NoStore: true, ThinkingFormat: "qwen"},
			}, `"enable_thinking":false`,
		},
		"thinking on in a template": {
			dialect.CallOptions{
				StepOptions: dialect.StepOptions{Reasoning: "low"},
				Switches:    dialect.Switches{NoStore: true, ThinkingFormat: "qwen-chat-template"},
			}, `"chat_template_kwargs":{"enable_thinking":true,"preserve_thinking":true}`,
		},
		"a long cache key": {
			dialect.CallOptions{
				StepOptions: dialect.StepOptions{CacheKey: long, LongCache: true},
				Switches:    dialect.Switches{NoStore: true, CacheKey: true},
			}, `"prompt_cache_key":"` + strings.Repeat("é", 64) + `","prompt_cache_retention":"24h"`,
		},
		"a provider without a cache key": {
			dialect.CallOptions{StepOptions: dialect.StepOptions{CacheKey: "k"}}, `"store":false`,
		},
		"stop sequences": {
			dialect.CallOptions{
				StepOptions: dialect.StepOptions{Stop: &dialect.StopSequences{"\nUser:", `"é"`}}, Switches: dialect.Switches{NoStore: true},
			}, `"stop":["\nUser:","\"é\""]`,
		},
		"an empty list of stop sequences": {
			dialect.CallOptions{StepOptions: dialect.StepOptions{Stop: &dialect.StopSequences{}}}, `"store":false`,
		},
		"an output schema behind the other options": {
			dialect.CallOptions{
				StepOptions: dialect.StepOptions{
					LongCache: true, Stop: &dialect.StopSequences{"END"},
					OutputSchema: &dialect.OutputSchema{Schema: json.RawMessage(`{ "type": "object", "title": "a < b" }`)},
				},
				Switches: dialect.Switches{NoStore: true, OutputSchema: true},
			}, `"prompt_cache_retention":"24h","stop":["END"],"response_format":{"type":"json_schema","json_schema":{"name":"answer",` +
				`"strict":true,"schema":{"type":"object","title":"a < b"}}}`,
		},
		"a schema that is no object cannot break the body": {
			dialect.CallOptions{
				StepOptions: dialect.StepOptions{OutputSchema: &dialect.OutputSchema{Schema: json.RawMessage(`{}},"model":"x"`)}},
				Switches:    dialect.Switches{NoStore: true},
			}, `"response_format":{"type":"json_schema","json_schema":{"name":"answer","strict":true,"schema":null}}`,
		},
	} {
		c.o.Model = "m"
		content := dialect.Content{Sections: []dialect.Section{{Name: dialect.SectionTools, Data: net.Buffers{[]byte("[]")}}}}
		want := `{"model":"m",` + c.want + `,"tools":[]}`
		if got := string(flat(Family{}.Frame(c.o, nil, content))); got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
	// Providers refuse a choice when a request has no tools.
	o := dialect.CallOptions{Model: "m", StepOptions: dialect.StepOptions{NoTools: true}, Switches: dialect.Switches{NoStore: true}}
	if got := string(flat(Family{}.Frame(o, nil, dialect.Content{}))); got != `{"model":"m"}` {
		t.Errorf("without tools: %s", got)
	}
}

func TestEncodePrefix(t *testing.T) {
	for _, m := range []dialect.ModelRecord{plainRecord(), markRecord()} {
		p, err := Family{}.EncodePrefix(stableParts(), tools(), m)
		if err != nil {
			t.Fatal(err)
		}
		again, _ := Family{}.EncodePrefix(stableParts(), tools(), m)
		if !reflect.DeepEqual(p, again) {
			t.Error("equal parts give another prefix")
		}
		if p.Family != dialect.OpenAIChat || p.Hash != sha256.Sum256(p.Bytes) || p.MovingMark != m.CacheMarks {
			t.Errorf("the prefix says %q, %x, %t", p.Family, p.Hash, p.MovingMark)
		}
		if len(p.Offsets) != 2 || p.Offsets[0] != 0 || !json.Valid(p.Bytes[:p.Offsets[1]]) || p.Bytes[p.Offsets[1]] != '[' {
			t.Errorf("the sections begin at %v of %s", p.Offsets, p.Bytes)
		}
		if !m.CacheMarks {
			if p.Mark != -1 || bytes.Contains(p.Bytes, []byte("cache_control")) {
				t.Errorf("a mark at %d of %s", p.Mark, p.Bytes)
			}
			continue
		}
		// Other organizations share the bytes up to the mark, so nothing of one organization stands before it.
		other := stableParts()
		other.Parts[3].Text = []byte("Another agent.")
		q, err := Family{}.EncodePrefix(other, tools(), m)
		if err != nil {
			t.Fatal(err)
		}
		if p.Mark != q.Mark || !bytes.Equal(p.Bytes[:p.Mark], q.Bytes[:q.Mark]) || bytes.Contains(p.Bytes[:p.Mark], []byte("Ada")) {
			t.Errorf("the shared text ends at %d and %d: %s", p.Mark, q.Mark, p.Bytes[:p.Mark])
		}
		if !bytes.HasSuffix(p.Bytes[:p.Mark], []byte(`"cache_control":{"type":"ephemeral"}}`)) {
			t.Errorf("no mark ends at %d: %s", p.Mark, p.Bytes[:p.Mark])
		}
	}
}

func TestTheMarksOfAPrefix(t *testing.T) {
	const short, long = `"cache_control":{"type":"ephemeral"}`, `"cache_control":{"type":"ephemeral","ttl":"1h"}`
	for name, c := range map[string]struct {
		change      func(*dialect.StableParts, *dialect.ModelRecord)
		short, long int
		noOffset    bool
	}{
		"the default":           {func(*dialect.StableParts, *dialect.ModelRecord) {}, 2, 0, false},
		"a lead":                {func(_ *dialect.StableParts, m *dialect.ModelRecord) { m.Lead = true }, 1, 0, false},
		"no marks on tools":     {func(_ *dialect.StableParts, m *dialect.ModelRecord) { m.Switches.NoMarksOnTools = true }, 1, 0, false},
		"the long lifetime":     {func(s *dialect.StableParts, _ *dialect.ModelRecord) { s.MarkLife = time.Hour }, 0, 2, false},
		"the default asked for": {func(s *dialect.StableParts, _ *dialect.ModelRecord) { s.MarkLife = 5 * time.Minute }, 2, 0, false},
		"no long lifetime": {func(s *dialect.StableParts, m *dialect.ModelRecord) {
			s.MarkLife, m.CacheLong = time.Hour, 0
		}, 2, 0, false},
		"nothing is shared": {func(s *dialect.StableParts, _ *dialect.ModelRecord) { s.Shared = 0 }, 2, 0, true},
	} {
		parts, m := stableParts(), markRecord()
		c.change(&parts, &m)
		p, err := Family{}.EncodePrefix(parts, tools(), m)
		if err != nil {
			t.Fatal(err)
		}
		all := string(p.Bytes)
		if strings.Count(all, short) != c.short || strings.Count(all, long) != c.long || (p.Mark == -1) != c.noOffset {
			t.Errorf("%s: the mark is at %d of %s", name, p.Mark, all)
		}
	}
}

func TestEncodePrefixRefuses(t *testing.T) {
	for name, change := range map[string]func(*dialect.StableParts, *[]dialect.ToolDef, *dialect.ModelRecord){
		"another family": func(_ *dialect.StableParts, _ *[]dialect.ToolDef, m *dialect.ModelRecord) {
			m.Family = dialect.AnthropicMessages
		},
		"a thinking format": func(_ *dialect.StableParts, _ *[]dialect.ToolDef, m *dialect.ModelRecord) {
			m.Switches.ThinkingFormat = "new"
		},
		"a field for the largest output": func(_ *dialect.StableParts, _ *[]dialect.ToolDef, m *dialect.ModelRecord) {
			m.Switches.MaxTokensField = "new"
		},
		"a reasoning field": func(_ *dialect.StableParts, _ *[]dialect.ToolDef, m *dialect.ModelRecord) {
			m.Switches.ReasoningField = "new"
		},
		"a place for the usage": func(_ *dialect.StableParts, _ *[]dialect.ToolDef, m *dialect.ModelRecord) {
			m.Switches.UsageInStream = "new"
		},
		"a form of the session headers": func(_ *dialect.StableParts, _ *[]dialect.ToolDef, m *dialect.ModelRecord) {
			m.Switches.SessionHeaders = "new"
		},
		"too many tools": func(_ *dialect.StableParts, _ *[]dialect.ToolDef, m *dialect.ModelRecord) {
			m.ToolsPerRequest = 1
		},
		"a deferred tool": func(_ *dialect.StableParts, t *[]dialect.ToolDef, _ *dialect.ModelRecord) {
			(*t)[0].Deferred = true
		},
		"a tool without a name": func(_ *dialect.StableParts, t *[]dialect.ToolDef, _ *dialect.ModelRecord) {
			(*t)[0].Name = ""
		},
		"a schema that is cut": func(_ *dialect.StableParts, t *[]dialect.ToolDef, _ *dialect.ModelRecord) {
			(*t)[0].Schema = []byte(`{"type":"object"`)
		},
		"a schema that is no object": func(_ *dialect.StableParts, t *[]dialect.ToolDef, _ *dialect.ModelRecord) {
			(*t)[0].Schema = []byte(`true`)
		},
		"more shared parts than parts": func(s *dialect.StableParts, _ *[]dialect.ToolDef, _ *dialect.ModelRecord) {
			s.Shared = 9
		},
	} {
		s, defs, m := stableParts(), tools(), plainRecord()
		change(&s, &defs, &m)
		if _, err := (Family{}).EncodePrefix(s, defs, m); !errors.Is(err, ErrRequest) {
			t.Errorf("%s: the error is %v", name, err)
		}
	}
	m := plainRecord()
	m.ToolsPerRequest = 2
	if _, err := (Family{}).EncodePrefix(stableParts(), tools(), m); err != nil {
		t.Errorf("as many tools as allowed: %v", err)
	}
}

func TestStrictSchemas(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`{"type":"object"}`, `{"type":"object","required":[],"additionalProperties":false}`},
		{
			`{"additionalProperties":false,"required":[],"type":"object","properties":{"a":{"type":["string","null"]},"b":{"enum":[1,null]},"c":{"type":"array","items":{"type":"object","properties":{"d":{"const":1,"type":"number"}}}}}}`,
			`{"additionalProperties":false,"required":["a","b","c"],"type":"object","properties":{"a":{"type":["string","null"]},"b":{"enum":[1,null]},"c":{"anyOf":[{"type":"array","items":{"type":"object","properties":{"d":{"anyOf":[{"const":1,"type":"number"},{"type":"null"}]}},"required":["d"],"additionalProperties":false}},{"type":"null"}]}}}`,
		},
		{`{"type":"object","properties":{"a":{"anyOf":[{"type":"string"},{"type":"object"}]}}}`, ""},
		{`{"type":"object","properties":{"a":{"anyOf":[]}}}`, ""},
		{`{"type":"object","properties":{"a":{"$ref":"#/b"}}}`, ""},
		{`{"type":"object","properties":{"a":{}}}`, ""},
		{`{"type":"object","properties":{"a":true}}`, ""},
		{`{"type":"object","properties":{"a":{"type":"array","items":[{"type":"string"}]}}}`, ""},
		{`{"type":"object","additionalProperties":{"type":"string"}}`, ""},
		{`{"type":"object","required":["b"],"properties":{"a":{"type":"string"}}}`, ""},
	} {
		got, ok := appendStrict(nil, []byte(c.in))
		if ok != (c.want != "") || ok && string(got) != c.want {
			t.Errorf("%s gives %t\n got %s\nwant %s", c.in, ok, got, c.want)
		}
	}
}

func TestEncodePiece(t *testing.T) {
	const seal = `{"type":"reasoning.encrypted","id":"rs_1","data":"x+/="}`
	for name, c := range map[string]struct {
		block dialect.Block
		want  string
	}{
		"memory":       {say(dialect.BlockMemory, "m"), `{"role":"user","content":"m"}`},
		"order":        {say(dialect.BlockOrder, "o\n\"é\""), `{"role":"user","content":"o\n\"é\""}`},
		"steer":        {say(dialect.BlockSteer, "s"), `{"role":"user","content":"s"}`},
		"notice":       {say(dialect.BlockNotice, "n"), `{"role":"user","content":"n"}`},
		"summary":      {say(dialect.BlockSummary, "y"), `{"role":"user","content":"y"}`},
		"user":         {say(dialect.BlockUser, "u"), `{"role":"user","content":"u"}`},
		"system":       {say(dialect.BlockSystem, "x"), `{"role":"system","content":"x"}`},
		"empty user":   {say(dialect.BlockUser, ""), `{"role":"user","content":""}`},
		"empty system": {say(dialect.BlockSystem, ""), ``},
		"text and image": {
			dialect.Block{Kind: dialect.BlockUser, Content: []dialect.ContentPart{text("a"), text(""), image()}},
			`{"role":"user","content":[{"type":"text","text":"a"},{"type":"image_url","image_url":{"url":"data:image/png;base64,cG5nIGJ5dGVzPw=="}}]}`,
		},
		"only empty text":                {dialect.Block{Kind: dialect.BlockUser, Content: []dialect.ContentPart{text("")}}, ``},
		"an answer":                      {answer(said(" "), said("a"), said("b")), `{"role":"assistant","content":"ab"}`},
		"only reasoning":                 {answer(thought("t", "reasoning")), ``},
		"a call alone":                   {answer(called("c", `{}`)), `{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"read","arguments":"{}"}}]}`},
		"reasoning parts":                {answer(thought("t", "reasoning_text"), thought(" ", ""), thought("u", ""), said("a")), `{"role":"assistant","content":"a","reasoning_text":"t\nu"}`},
		"empty reasoning":                {answer(thought("", "reasoning"), said("a")), `{"role":"assistant","content":"a"}`},
		"unknown reasoning":              {answer(thought("t", "sig/+="), said("a")), `{"role":"assistant","content":"a"}`},
		"reasoning details":              {answer(thought("t", `[ `+seal+` ]`), said("a")), `{"role":"assistant","content":"a","reasoning_details":[` + seal + `]}`},
		"a signature without its text":   {answer(thought("t", `[{"type":"reasoning.text","signature":"s"}]`), said("a")), `{"role":"assistant","content":"a"}`},
		"details of a kind nobody knows": {answer(thought("t", `[{"type":"new"}]`), said("a")), `{"role":"assistant","content":"a"}`},
		"sealed calls": {
			answer(dialect.AnswerPart{
				Kind: dialect.AnswerToolCall, CallID: "c", Tool: "read", Arguments: []byte(`{"b":1, "a":[ 2 ]}`), Opaque: []byte(seal),
			}),
			`{"role":"assistant","content":null,"reasoning_details":[` + seal + `],"tool_calls":[{"id":"c","type":"function","function":{"name":"read","arguments":"{\"b\":1,\"a\":[2]}"}}]}`,
		},
		"arguments that are no object": {
			answer(called("c", `{"a":`), called("d", `[1]`)),
			`{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"read","arguments":"{}"}},{"id":"d","type":"function","function":{"name":"read","arguments":"{}"}}]}`,
		},
		"results": {
			results(result("c", "x"), result("d", " \n")),
			`{"role":"tool","tool_call_id":"c","content":"x"},` + "\n" + `{"role":"tool","tool_call_id":"d","content":"(no tool output)"}`,
		},
		"a failed result with an image": {
			results(dialect.CallResult{CallID: "c", Failed: true, Content: []dialect.ContentPart{text("a"), image(), text("b")}}, result("d", "e")),
			`{"role":"tool","tool_call_id":"c","content":"a\nb"},` + "\n" + `{"role":"tool","tool_call_id":"d","content":"e"},` + "\n" +
				`{"role":"user","content":[{"type":"text","text":"Attached image(s) from tool result:"},{"type":"image_url","image_url":{"url":"data:image/png;base64,cG5nIGJ5dGVzPw=="}}]}`,
		},
	} {
		got, err := Family{}.EncodePiece(c.block)
		if err != nil || string(got) != c.want {
			t.Errorf("%s: %v\n got %s\nwant %s", name, err, got, c.want)
		}
		if len(got) > 0 && !json.Valid(slices.Concat([]byte("["), got, []byte("]"))) {
			t.Errorf("%s: not JSON: %s", name, got)
		}
	}
}

func TestEncodePieceRefuses(t *testing.T) {
	bare := image()
	bare.Image.Data = nil
	for name, b := range map[string]dialect.Block{
		"no kind":                  {},
		"an image without bytes":   {Kind: dialect.BlockUser, Content: []dialect.ContentPart{bare}},
		"a result image, the same": results(dialect.CallResult{CallID: "c", Content: []dialect.ContentPart{bare}}),
		"a content part":           {Kind: dialect.BlockUser, Content: []dialect.ContentPart{{}}},
		"an answer part":           answer(dialect.AnswerPart{}),
		"sections":                 {Kind: dialect.BlockSystem, System: dialect.SystemChange{Sections: []dialect.PromptSection{{Name: "a"}}}},
		"tools":                    {Kind: dialect.BlockSystem, System: dialect.SystemChange{ToolsRemoved: []string{"a"}}},
	} {
		if _, err := (Family{}).EncodePiece(b); !errors.Is(err, ErrRequest) {
			t.Errorf("%s: the error is %v", name, err)
		}
	}
}

func TestCallIDs(t *testing.T) {
	long := strings.Repeat("x", 41)
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"call.with:odd/characters", "call.with:odd/characters"},
		{strings.Repeat("x", 40), strings.Repeat("x", 40)},
		{"a.b|c/d", "a_b_c_d"},
		{"a|", "a"},
		{"call_abc|fc_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "call_abc_1nss4rl1"},
	} {
		if got := callID(c.in); got != c.want {
			t.Errorf("%q gives %q, want %q", c.in, got, c.want)
		}
	}
	first, second := callID(long+"1"), callID(long+"2")
	if first == second || len(first) != 40 || len(second) != 40 {
		t.Errorf("long ids give %q and %q", first, second)
	}
}

// randomBlocks makes a conversation of blocks as the engine writes them.
func randomBlocks(random *rand.Rand) []dialect.Block {
	word := func() string {
		return []string{"a", "", " ", `"q" \ `, "line\nline", "Şu 🙈", `{"cache_control":`, "[{", "\xED\xA0\xBD"}[random.IntN(9)]
	}
	// asking makes a block that may ask for a mark. The text of one that asks for the long lifetime begins with "keep".
	asking := func(kind dialect.BlockKind) dialect.Block {
		b := say(kind, word())
		switch random.IntN(4) {
		case 0:
			b.Mark = true
		case 1:
			b.Mark, b.MarkLife, b.Text = true, time.Hour, append([]byte("keep "), b.Text...)
		}
		return b
	}
	blocks := []dialect.Block{asking(dialect.BlockMemory)}
	for range random.IntN(8) {
		switch random.IntN(4) {
		case 0:
			blocks = append(blocks, asking(dialect.BlockSteer))
		case 1:
			blocks = append(blocks, dialect.Block{Kind: dialect.BlockUser, Content: []dialect.ContentPart{text(word()), image(), text(word())}})
		case 2:
			blocks = append(blocks, answer(thought(word(), "reasoning"), said(word())))
		case 3:
			a, r := answer(said(word())), results()
			for i := range 1 + random.IntN(3) {
				id := fmt.Sprintf("call|%d", i)
				a.Parts = append(a.Parts, called(id, `{"a": "}\""}`))
				if random.IntN(3) == 0 {
					r.Results = append(r.Results, dialect.CallResult{CallID: id, Content: []dialect.ContentPart{image()}})
				} else {
					r.Results = append(r.Results, result(id, word()))
				}
			}
			blocks = append(blocks, a, r)
		}
	}
	return blocks
}

// The rules of every request: it is JSON; it has four marks at most; long marks stand only in the prefix and on a block
// that asked for one, and never behind a mark with the default lifetime; and the request of the next step is this one
// with more at its end once the marks are taken out.
func TestAConversationOnlyGrows(t *testing.T) {
	const short, long = `,"cache_control":{"type":"ephemeral"}`, `,"cache_control":{"type":"ephemeral","ttl":"1h"}`
	const asked = `"text":"keep ` // see randomBlocks
	unmark := strings.NewReplacer(short+"}", "}", long+"}", "}")
	kept := 0
	random := rand.New(rand.NewPCG(13, 2))
	for range 3000 {
		m := markRecord()
		if random.IntN(3) == 0 {
			m = plainRecord()
		}
		m.Lead = random.IntN(2) == 0
		parts := stableParts()
		if random.IntN(2) == 0 {
			parts.MarkLife = time.Hour
		}
		parts.Shared = random.IntN(5)
		if random.IntN(5) == 0 {
			parts = dialect.StableParts{}
		}
		var defs []dialect.ToolDef
		if random.IntN(4) > 0 && len(parts.Parts) > 0 {
			defs = tools()
		}
		blocks := randomBlocks(random)
		p, pieces := encode(t, parts, defs, blocks, m)
		stable := bytes.Contains(p.Bytes, []byte(long)) // the prefix has long marks
		copies := make([][]byte, len(pieces))
		for i := range pieces {
			copies[i] = bytes.Clone(pieces[i])
		}
		before := ""
		for n := range len(pieces) + 1 {
			var o dialect.CallOptions
			o.Switches = m.Switches
			body := flat(Family{}.Frame(o, nil, Family{}.Assemble(p, pieces[:n])))
			if !json.Valid(body) {
				t.Fatalf("not JSON: %s", body)
			}
			sent := string(body)
			all := strings.Count(sent, `,"cache_control":{"type"`)
			if all > maxMarks || all != strings.Count(sent, short+"}")+strings.Count(sent, long+"}") {
				t.Fatalf("%d marks: %s", all, body)
			}
			if first := strings.Index(sent, short); first >= 0 && strings.LastIndex(sent, long) > first {
				t.Fatalf("a long mark behind one with the default lifetime: %s", body)
			}
			for i, message := range strings.Split(sent, `{"role":`)[1:] {
				if !strings.Contains(message, long) || strings.HasPrefix(message, `"system"`) {
					continue
				}
				if !stable || !strings.Contains(message, asked) {
					t.Fatalf("message %d has a long mark and may not: %s", i, body)
				}
				kept++
			}
			// No mark stands between the prefix and the memory core, so it always gets the lifetime it asked for.
			if n > 0 && stable && blocks[0].MarkLife > 0 {
				_, core, _ := strings.Cut(sent, asked)
				if core, _, _ = strings.Cut(core, `{"role":`); !strings.Contains(core, long) {
					t.Fatalf("the memory core has no long mark: %s", body)
				}
			}
			if !m.CacheMarks && all > 0 {
				t.Fatalf("a mark for a provider without marks: %s", body)
			}
			now := strings.TrimSuffix(unmark.Replace(sent), "]}")
			if !strings.HasPrefix(now, before) {
				t.Fatalf("a request changed an earlier one:\n now %s\nthen %s", now, before)
			}
			before = now
		}
		for i := range pieces {
			if !bytes.Equal(copies[i], pieces[i]) {
				t.Fatalf("Assemble wrote into piece %d", i)
			}
		}
	}
	if kept == 0 {
		t.Error("no block got a long mark")
	}
}

func TestAssembleCopiesNothing(t *testing.T) {
	p, pieces := encode(t, stableParts(), tools(), conversation(), plainRecord())
	c := Family{}.Assemble(p, pieces)
	buffers := c.Sections[1].Data
	if &c.Sections[0].Data[0][0] != &p.Bytes[0] || &buffers[0][0] != &p.Bytes[p.Offsets[1]] {
		t.Error("the prefix was copied")
	}
	for i, piece := range pieces {
		body, _, _ := unwrap(piece)
		if !slices.ContainsFunc(buffers, func(b []byte) bool { return &b[0] == &body[0] && len(b) == len(body) }) {
			t.Errorf("piece %d is not one of the buffers", i)
		}
	}
	// One list of buffers and one of sections, however long the conversation is.
	many := slices.Repeat(pieces, 50)
	few := testing.AllocsPerRun(20, func() { Family{}.Assemble(p, pieces) })
	if more := testing.AllocsPerRun(20, func() { Family{}.Assemble(p, many) }); more > few {
		t.Errorf("%v allocations for %d pieces, %v for %d", more, len(many), few, len(pieces))
	}
}

func TestAffinityHeaders(t *testing.T) {
	for _, c := range []struct {
		form, session string
		want          []string
	}{
		{"", "s", nil},
		{AffinityOpenAI, "", nil},
		{AffinityOpenAI, "s", []string{"session_id", "x-client-request-id", "x-session-affinity"}},
		{AffinityNoSession, "s", []string{"x-client-request-id", "x-session-affinity"}},
		{AffinityOpenRouter, "s", []string{"x-session-id"}},
	} {
		m := plainRecord()
		m.Switches.SessionHeaders = c.form
		if _, err := (Family{}).EncodePrefix(stableParts(), nil, m); err != nil {
			t.Errorf("the form %q is refused: %v", c.form, err)
		}
		var names []string
		err := AffinityHeaders(c.form, c.session, func(name, value string) {
			if names = append(names, name); value != c.session {
				t.Errorf("the form %q: the header %q is %q", c.form, name, value)
			}
		})
		if err != nil || !slices.Equal(names, c.want) {
			t.Errorf("the form %q with the session %q gives %q, %v, want %q", c.form, c.session, names, err, c.want)
		}
	}
	none := func(name, _ string) { t.Errorf("the header %q", name) }
	if err := AffinityHeaders("new", "s", none); !errors.Is(err, ErrRequest) {
		t.Errorf("the error is %v", err)
	}
}
