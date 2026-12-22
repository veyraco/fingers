package anthropic

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/dialect"
)

// plain is the record of a model with cache marks and nothing else.
func plain() dialect.ModelRecord {
	return dialect.ModelRecord{
		Family: dialect.AnthropicMessages, Model: "m", Window: 200_000, MaxOutput: 64_000, CacheMarks: true,
		CacheDefault: 5 * time.Minute, CacheLong: time.Hour,
	}
}

func with(change func(*dialect.ModelRecord)) dialect.ModelRecord {
	m := plain()
	change(&m)
	return m
}

// stable makes stable parts of which the first are shared.
func stable(shared int, all ...string) dialect.StableParts {
	p := dialect.StableParts{Shared: shared}
	for _, text := range all {
		p.Parts = append(p.Parts, dialect.StablePart{Kind: dialect.StableRules, Text: []byte(text)})
	}
	return p
}

func tool(name string) dialect.ToolDef {
	return dialect.ToolDef{Name: name, Description: "d", Schema: []byte(`{"type":"object","properties":{},"required":[]}`)}
}

func deferred(name string) dialect.ToolDef {
	t := tool(name)
	t.Deferred = true
	return t
}

const toolA = `{"name":"a","description":"d","input_schema":{"type":"object","properties":{},"required":[]}`

func say(kind dialect.BlockKind, text string) dialect.Block {
	return dialect.Block{Kind: kind, Text: []byte(text)}
}

func answer(parts ...dialect.AnswerPart) dialect.Block {
	return dialect.Block{Kind: dialect.BlockAnswer, Author: dialect.Author{Family: dialect.AnthropicMessages, Model: "m"}, Parts: parts}
}

func said(text string) dialect.AnswerPart {
	return dialect.AnswerPart{Kind: dialect.AnswerText, Text: []byte(text)}
}

func encode(t *testing.T, b dialect.Block) string {
	t.Helper()
	piece, err := Family{}.EncodePiece(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(piece) > 0 && !json.Valid([]byte("["+string(piece)+"]")) {
		t.Fatalf("the piece is not JSON: %s", piece)
	}
	return string(piece)
}

func prefix(t *testing.T, parts dialect.StableParts, tools []dialect.ToolDef, m dialect.ModelRecord) dialect.Prefix {
	t.Helper()
	p, err := Family{}.EncodePrefix(parts, tools, m)
	if err != nil {
		t.Fatal(err)
	}
	if p.Hash != sha256.Sum256(p.Bytes) {
		t.Error("the hash is not that of the bytes")
	}
	return p
}

func TestPrefix(t *testing.T) {
	const mark = `,"cache_control":{"type":"ephemeral"}`
	const long = `,"cache_control":{"type":"ephemeral","ttl":"1h"}`
	const placeholder = `,{"name":"__pi_deferred_placeholder__","description":"Reserved placeholder. Never available. ` +
		`Never call this.","input_schema":{"type":"object","properties":{},"required":[]},"defer_loading":true}`
	hour := stable(1, "x", "y")
	hour.MarkLife = time.Hour
	tests := []struct {
		name   string
		parts  dialect.StableParts
		tools  []dialect.ToolDef
		model  dialect.ModelRecord
		want   string // "|" where a section begins, "^" at Prefix.Mark
		noMark bool   // Prefix.Mark is -1
	}{
		{"nothing", stable(0), nil, plain(), `||[`, true},
		{"all shared", stable(2, "x", "y"), []dialect.ToolDef{tool("a")}, plain(),
			`[` + toolA + mark + `}]|[{"type":"text","text":"x\n\ny"` + mark + `}^]|[`, false},
		{"one shared", stable(1, "x", "y", "z"), []dialect.ToolDef{tool("a")}, plain(),
			`[` + toolA + `}]|[{"type":"text","text":"x"` + mark + `}^,{"type":"text","text":"\n\ny\n\nz"}]|[`, false},
		{"none shared", stable(0, "x"), []dialect.ToolDef{tool("a")}, plain(),
			`[` + toolA + mark + `}]|[{"type":"text","text":"x"` + mark + `}]|[`, true},
		{"long marks", hour, nil, plain(),
			`|[{"type":"text","text":"x"` + long + `}^,{"type":"text","text":"\n\ny"}]|[`, false},
		{"no long lifetime there", hour, nil, with(func(m *dialect.ModelRecord) { m.CacheLong = 0 }),
			`|[{"type":"text","text":"x"` + mark + `}^,{"type":"text","text":"\n\ny"}]|[`, false},
		{"no marks", stable(1, "x", "y"), []dialect.ToolDef{tool("a")}, with(func(m *dialect.ModelRecord) { m.CacheMarks = false }),
			`[` + toolA + `}]|[{"type":"text","text":"x\n\ny"}]|[`, true},
		{"a lead", stable(1, "x"), []dialect.ToolDef{tool("a")}, with(func(m *dialect.ModelRecord) { m.Lead = true }),
			`[` + toolA + `}]|[{"type":"text","text":"x"` + mark + `}^]|[`, false},
		{"no marks on tools", stable(1, "x"), []dialect.ToolDef{tool("a")},
			with(func(m *dialect.ModelRecord) { m.Switches.NoMarksOnTools = true }),
			`[` + toolA + `}]|[{"type":"text","text":"x"` + mark + `}^]|[`, false},
		{"a deferred tool takes no mark", stable(0), []dialect.ToolDef{tool("a"), deferred("a")},
			with(func(m *dialect.ModelRecord) { m.DeferredTools = true }),
			`[` + toolA + mark + `},` + toolA + `,"defer_loading":true}]||[`, true},
		{"tool changes in messages", stable(0), []dialect.ToolDef{tool("a")},
			with(func(m *dialect.ModelRecord) { m.Switches.SystemInMessages, m.Switches.ToolsInMessages = true, true }),
			`[` + toolA + mark + `}` + placeholder + `]||[`, true},
		{"tool changes in messages without a tool", stable(0), nil,
			with(func(m *dialect.ModelRecord) { m.Switches.SystemInMessages, m.Switches.ToolsInMessages = true, true }),
			`||[`, true},
		{"effort in messages", stable(1, "x"), nil, with(func(m *dialect.ModelRecord) { m.Switches.EffortInMessages = true }),
			`|[{"type":"text","text":"x"` + mark + `}^]|[` + "\n", false},
		{"blank parts", stable(2, " \n", "x", "\ufeff"), nil, plain(), `|[{"type":"text","text":"x"` + mark + `}^]|[`, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := prefix(t, test.parts, test.tools, test.model)
			var got strings.Builder
			for i, c := range p.Bytes {
				if i == p.Mark {
					got.WriteByte('^')
				}
				for _, offset := range p.Offsets[1:] {
					if offset == i {
						got.WriteByte('|')
					}
				}
				got.WriteByte(c)
			}
			if got.String() != test.want {
				t.Errorf("the prefix is\n%s\nwant\n%s", got.String(), test.want)
			}
			if (p.Mark == -1) != test.noMark {
				t.Errorf("the mark is at %d", p.Mark)
			}
			if p.Family != dialect.AnthropicMessages || p.Offsets[0] != 0 || p.MovingMark != test.model.CacheMarks {
				t.Errorf("the prefix says %q, %v, %t", p.Family, p.Offsets, p.MovingMark)
			}
		})
	}
}

func TestEqualPartsGiveEqualBytes(t *testing.T) {
	m := with(func(m *dialect.ModelRecord) { m.Switches.StrictTools = true })
	build := func(organization string) dialect.Prefix {
		tools := []dialect.ToolDef{tool("a"), tool("b")}
		tools[0].Strict = true
		return prefix(t, stable(2, "rules", "persona", organization), tools, m)
	}
	one, again, two := build("one"), build("one"), build("two")
	if !bytes.Equal(one.Bytes, again.Bytes) || one.Hash != again.Hash || one.Mark != again.Mark {
		t.Error("the same parts give other bytes")
	}
	if one.Mark != two.Mark || !bytes.Equal(one.Bytes[:one.Mark], two.Bytes[:two.Mark]) {
		t.Error("two organizations do not share the bytes before the mark")
	}
	if bytes.Contains(one.Bytes[:one.Mark], []byte("one")) {
		t.Error("the text of an organization stands before the mark")
	}
}

func TestPrefixRefuses(t *testing.T) {
	two := []dialect.ToolDef{tool("a"), tool("b")}
	late := []dialect.ToolDef{tool("a"), deferred("b"), deferred("c")}
	takes := func(change func(*dialect.ModelRecord)) dialect.ModelRecord {
		return with(func(m *dialect.ModelRecord) { m.DeferredTools = true; change(m) })
	}
	schema := func(s string) []dialect.ToolDef { return []dialect.ToolDef{{Name: "a", Schema: []byte(s)}} }
	tests := map[string]struct {
		parts dialect.StableParts
		tools []dialect.ToolDef
		model dialect.ModelRecord
	}{
		"another family":       {stable(0), nil, with(func(m *dialect.ModelRecord) { m.Family = dialect.OpenAIChat })},
		"too many shared":      {stable(2, "x"), nil, plain()},
		"a negative number":    {stable(-1, "x"), nil, plain()},
		"too many tools":       {stable(0), two, with(func(m *dialect.ModelRecord) { m.ToolsPerRequest = 1 })},
		"no deferred tools":    {stable(0), late, plain()},
		"too many deferred":    {stable(0), late, takes(func(m *dialect.ModelRecord) { m.DeferredMaxTools = 1 })},
		"too large deferred":   {stable(0), late, takes(func(m *dialect.ModelRecord) { m.DeferredMaxBytes = 50 })},
		"only deferred":        {stable(0), late[1:], takes(func(*dialect.ModelRecord) {})},
		"a tool without name":  {stable(0), []dialect.ToolDef{tool("")}, plain()},
		"no schema":            {stable(0), schema(""), plain()},
		"a schema of no kind":  {stable(0), schema("true"), plain()},
		"a schema that breaks": {stable(0), schema(`{"type":`), plain()},
	}
	for name, test := range tests {
		if _, err := (Family{}).EncodePrefix(test.parts, test.tools, test.model); !errors.Is(err, ErrRequest) {
			t.Errorf("%s: the error is %v", name, err)
		}
	}
	// Deferred tools do not count against the tools in the context.
	m := takes(func(m *dialect.ModelRecord) { m.ToolsPerRequest, m.DeferredMaxTools, m.DeferredMaxBytes = 1, 2, 200 })
	prefix(t, stable(0), late, m)
}

func TestSchemas(t *testing.T) {
	tests := []struct{ name, schema, strict, loose string }{
		{"optional may be null", `{ "type": "object", "properties": {"a": {"type": "string"}, "b": {"type": "number"}}, "required": ["a"] }`,
			`{"type":"object","properties":{"a":{"type":"string"},"b":{"anyOf":[{"type":"number"},{"type":"null"}]}},"required":["a","b"],"additionalProperties":false}`,
			`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"number"}},"required":["a"]}`},
		{"null is allowed already", `{"type":"object","properties":{"a":{"type":["string","null"]},"b":{"enum":["x",null]},"c":{"anyOf":[{"type":"string"},{"type":"null"}]},"d":{"type":"null","const":null}}}`,
			`{"type":"object","properties":{"a":{"type":["string","null"]},"b":{"enum":["x",null]},"c":{"anyOf":[{"type":"string"},{"type":"null"}]},"d":{"type":"null","const":null}},"required":["a","b","c","d"],"additionalProperties":false}`,
			`{"type":"object","properties":{"a":{"type":["string","null"]},"b":{"enum":["x",null]},"c":{"anyOf":[{"type":"string"},{"type":"null"}]},"d":{"type":"null","const":null}},"required":[]}`},
		{"nested objects are closed too", `{"type":"object","properties":{"l":{"type":"array","minItems":1,"items":{"type":"object","properties":{"x":{"type":"string","format":"date"}},"required":["x"]}}},"required":["l"],"additionalProperties":false}`,
			`{"type":"object","properties":{"l":{"type":"array","minItems":1,"items":{"type":"object","properties":{"x":{"type":"string","format":"date"}},"required":["x"],"additionalProperties":false}}},"required":["l"],"additionalProperties":false}`,
			`{"type":"object","properties":{"l":{"type":"array","minItems":1,"items":{"type":"object","properties":{"x":{"type":"string","format":"date"}},"required":["x"]}}},"required":["l"],"additionalProperties":false}`},
		{"no properties", `{"type":"object"}`,
			`{"type":"object","required":[],"additionalProperties":false,"properties":{}}`,
			`{"type":"object","properties":{},"required":[]}`},
		{"definitions stay, other keywords of the root go", `{"title":"t","type":"object","properties":{"a":{"$ref":"#/$defs/A"}},"$defs":{"A":{"type":"string"}},"anyOf":[{"required":["a"]}]}`,
			"", `{"type":"object","properties":{"a":{"$ref":"#/$defs/A"}},"required":[],"$defs":{"A":{"type":"string"}}}`},
		{"a keyword without a strict form", `{"type":"object","properties":{"a":{"type":"integer","minimum":1}},"required":["a"]}`,
			"", `{"type":"object","properties":{"a":{"type":"integer","minimum":1}},"required":["a"]}`},
		{"more items than one", `{"type":"object","properties":{"a":{"type":"array","minItems":2,"items":{"type":"string"}}}}`, "", ""},
		{"an unknown format", `{"type":"object","properties":{"a":{"type":"string","format":"regex"}}}`, "", ""},
		{"an open object", `{"type":"object","properties":{},"additionalProperties":true}`, "", ""},
		{"a property without a type", `{"type":"object","properties":{"a":{"description":"x"}}}`, "", ""},
		{"a boolean schema", `{"type":"object","properties":{"a":true}}`, "", ""},
		{"a tuple", `{"type":"object","properties":{"a":{"type":"array","items":[{"type":"string"}]}}}`, "", ""},
		{"a union of objects", `{"type":"object","properties":{"a":{"anyOf":[{"type":"object"},{"type":"null"}]}}}`, "", ""},
		{"an empty union", `{"type":"object","properties":{"a":{"anyOf":[]}}}`, "", ""},
		{"properties without type object", `{"type":"object","properties":{"a":{"type":"string","properties":{}}}}`, "", ""},
		{"an unknown name is required", `{"type":"object","properties":{},"required":["a"]}`, "", ""},
		{"no type at the root", `{"properties":{"a":{"type":"string"}}}`, "", `{"type":"object","properties":{"a":{"type":"string"}},"required":[]}`},
	}
	for _, test := range tests {
		def := dialect.ToolDef{Name: "a", Description: "d", Schema: []byte(test.schema), Strict: true}
		strict, err := appendDefinition(nil, def, false, true)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		loose, err := appendDefinition(nil, def, false, false)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		const head = `{"name":"a","description":"d"`
		if test.loose != "" && string(loose) != head+`,"input_schema":`+test.loose {
			t.Errorf("%s: the schema is\n%s\nwant\n%s", test.name, loose, test.loose)
		}
		switch {
		case test.strict == "" && !bytes.Equal(strict, loose):
			t.Errorf("%s: a schema without a strict form is sent as\n%s", test.name, strict)
		case test.strict != "" && string(strict) != head+`,"strict":true,"input_schema":`+test.strict:
			t.Errorf("%s: the strict schema is\n%s\nwant\n%s", test.name, strict, test.strict)
		}
	}
}

func TestPieces(t *testing.T) {
	picture := dialect.ContentPart{Kind: dialect.ContentImage, Image: dialect.ImageRef{MediaType: "image/png", Data: []byte("png")}}
	words := func(s string) dialect.ContentPart {
		return dialect.ContentPart{Kind: dialect.ContentText, Text: []byte(s)}
	}
	const image = `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"cG5n"}}`
	const user = `{"role":"user","content":[{"type":"text","text":"hi"}]}`
	reasoning := func(text, opaque string, redacted bool) dialect.AnswerPart {
		return dialect.AnswerPart{Kind: dialect.AnswerReasoning, Text: []byte(text), Opaque: []byte(opaque), Redacted: redacted}
	}
	call := func(arguments, problem string) dialect.Block {
		return answer(dialect.AnswerPart{
			Kind: dialect.AnswerToolCall, CallID: "c.1", Tool: "bash", Arguments: []byte(arguments), ArgumentsError: problem,
		})
	}
	use := func(input string) string {
		return `{"role":"assistant","content":[{"type":"tool_use","id":"c_1","name":"bash","input":` + input + `}]}`
	}
	result := func(failed bool, parts ...dialect.ContentPart) dialect.CallResult {
		return dialect.CallResult{CallID: "c.1", Tool: "bash", Failed: failed, Content: parts}
	}
	results := func(r ...dialect.CallResult) dialect.Block {
		return dialect.Block{Kind: dialect.BlockResults, Results: r}
	}
	withMark := func(b dialect.Block, life time.Duration) dialect.Block {
		b.Mark, b.MarkLife = true, life
		return b
	}
	withEffort := func(b dialect.Block, family, level string) dialect.Block {
		b.Author.Family, b.Author.Reasoning = family, level
		return b
	}
	const spoken = `{"role":"assistant","content":[{"type":"text","text":"hi"}]}`

	tests := []struct {
		name  string
		block dialect.Block
		want  string
	}{
		{"memory", say(dialect.BlockMemory, "hi"), user},
		{"order", say(dialect.BlockOrder, "hi"), user},
		{"steer", say(dialect.BlockSteer, "hi"), user},
		{"notice", say(dialect.BlockNotice, "hi"), user},
		{"summary", say(dialect.BlockSummary, "hi"), user},
		{"user", say(dialect.BlockUser, "hi"), user},
		{"a blank text", say(dialect.BlockUser, " \n\ufeff"), ""},
		{"text and image", dialect.Block{Kind: dialect.BlockUser, Content: []dialect.ContentPart{words("a"), words(" "), picture}},
			`{"role":"user","content":[{"type":"text","text":"a"},` + image + `]}`},
		{"a mark", withMark(say(dialect.BlockMemory, "hi"), 0),
			`{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}`},
		{"a long mark", withMark(say(dialect.BlockMemory, "hi"), time.Hour),
			`{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral","ttl":"1h"}}]}`},
		{"no mark on an answer", withMark(answer(said("hi")), 0), spoken},

		{"answer", answer(said("hi"), said("\n")), spoken},
		{"an empty answer", answer(said(""), reasoning(" ", "", false), reasoning("", "", true)), ""},
		{"signed reasoning", answer(reasoning("hm", "S+/=", false)),
			`{"role":"assistant","content":[{"type":"thinking","thinking":"hm","signature":"S+/="}]}`},
		{"signed reasoning without a text", answer(reasoning("", "S", false)),
			`{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"S"}]}`},
		{"sealed reasoning", answer(reasoning("", "D", true)),
			`{"role":"assistant","content":[{"type":"redacted_thinking","data":"D"}]}`},
		{"reasoning without a signature", answer(reasoning("hi", " ", false)), spoken},
		{"effort", withEffort(answer(said("hi")), dialect.AnthropicMessages, "xhigh"),
			`{"role":"system","content":[],"output_config":{"effort":"xhigh"}},` + spoken},
		{"the least effort", withEffort(answer(said("hi")), dialect.AnthropicMessages, "minimal"),
			`{"role":"system","content":[],"output_config":{"effort":"low"}},` + spoken},
		{"no effort", withEffort(answer(said("hi")), dialect.AnthropicMessages, "off"), spoken},
		{"the effort of another family", withEffort(answer(said("hi")), dialect.OpenAIChat, "high"), spoken},

		{"a call", call(`{"command": "ls"}`, ""), use(`{"command": "ls"}`)},
		{"a call without arguments", call("", ""), use(`{}`)},
		{"arguments that are no object", call(`["ls"]`, ""), use(`{}`)},
		{"arguments that break off", call(`{"command":"l`, ""), use(`{}`)},
		{"arguments with an error", call(`{"command":"ls"}`, "too large"), use(`{}`)},
		{"arguments to repair", call("{\"path\":\"A:\\H\\\\\",\"text\":\"a\tb\\n\\u12\"}", ""),
			use(`{"path":"A:\\H\\","text":"a\u0009b\n\\u12"}`)},

		{"a result", results(dialect.CallResult{CallID: "c.1", Body: []byte("out")}),
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"c_1","content":"out","is_error":false}]}`},
		{"an empty result", results(result(true)),
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"c_1","content":"","is_error":true}]}`},
		{"two texts", results(result(false, words("a"), words(""), words("b"))),
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"c_1","content":"a\n\nb","is_error":false}]}`},
		{"an image alone", results(result(false, words(" "), picture)),
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"c_1","content":[{"type":"text","text":"(see attached image)"},` + image + `],"is_error":false}]}`},
		{"an image with a text", results(result(false, picture, words("a"))),
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"c_1","content":[` + image + `,{"type":"text","text":"a"}],"is_error":false}]}`},
		{"images of failed calls follow all results", results(result(true, words("a"), picture, picture, words("b"), picture), result(false, words("c"))),
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"c_1","content":"a\n(image attached after the tool results)\nb\n(image attached after the tool results)","is_error":true},` +
				`{"type":"tool_result","tool_use_id":"c_1","content":"c","is_error":false},` +
				`{"type":"text","text":"Images from the error result of tool call c_1 (bash):"},` + image + `,` + image + `,` + image + `]}`},
		{"no results", results(), ""},

		{"a system change", dialect.Block{Kind: dialect.BlockSystem, Text: []byte("New."), System: dialect.SystemChange{
			Sections: []dialect.PromptSection{{Name: "memory", Text: []byte("{{name}}")}, {Name: "skills", Removed: true}},
		}}, `{"role":"system","content":[{"type":"text","text":"New.\n\nUpdated system prompt section \"memory\":\n\n{{name}}\n\nRemoved system prompt section \"skills\"."}]}`},
		{"tools", withMark(dialect.Block{Kind: dialect.BlockSystem, System: dialect.SystemChange{
			ToolsAdded: []dialect.ToolDef{tool("a")}, ToolsRemoved: []string{"a", "b"},
		}}, 0), `{"role":"system","content":[{"type":"tool_removal","tool":{"type":"tool_reference","name":"b"}},` +
			`{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"name":"a","description":"d","eager_input_streaming":true,` +
			`"input_schema":{"type":"object","properties":{},"required":[]}}},"cache_control":{"type":"ephemeral"}}]}`},
		{"no change", dialect.Block{Kind: dialect.BlockSystem}, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := encode(t, test.block)
			if got != test.want {
				t.Errorf("the piece is\n%s\nwant\n%s", got, test.want)
			}
			if again := encode(t, test.block); again != got {
				t.Error("the same block gives other bytes")
			}
		})
	}

	bad := map[string]dialect.Block{
		"an unknown kind":        {Kind: 99, Text: []byte("x")},
		"an image without bytes": {Kind: dialect.BlockUser, Content: []dialect.ContentPart{{Kind: dialect.ContentImage, Image: dialect.ImageRef{MediaType: "image/png"}}}},
		"unknown content":        {Kind: dialect.BlockUser, Content: []dialect.ContentPart{{Kind: 9}}},
		"an unknown part":        answer(dialect.AnswerPart{Kind: 9}),
		"a failed image":         results(result(true, dialect.ContentPart{Kind: dialect.ContentImage})),
		"a tool without schema":  {Kind: dialect.BlockSystem, System: dialect.SystemChange{ToolsAdded: []dialect.ToolDef{{Name: "a"}}}},
	}
	for name, b := range bad {
		if _, err := (Family{}).EncodePiece(b); !errors.Is(err, ErrRequest) {
			t.Errorf("%s: the error is %v", name, err)
		}
	}
}

// TestStripLoneSurrogates is the table that both families hold their function to.
func TestStripLoneSurrogates(t *testing.T) {
	const high, low = "\xed\xa0\xbd", "\xed\xb9\x88" // the halves of U+1F648
	tests := []struct{ in, want string }{
		{"", ""},
		{"plain", "plain"},
		{"\U0001F648 é \uD7FF \uE000", "\U0001F648 é \uD7FF \uE000"},
		{high, ""},
		{low, ""},
		{"a" + high + "b", "ab"},
		{"a" + low + "b", "ab"},
		{high + low, high + low},
		{low + high, ""},
		{high + high + low, high + low},
		{high + low + low, high + low},
		{high + "x" + low, "x"},
		{high + "\U0001F648", "\U0001F648"},
		{"\xed", "\xed"},
		{"\xed\xa0", "\xed\xa0"},
	}
	for _, test := range tests {
		if got := string(stripLoneSurrogates([]byte(test.in))); got != test.want {
			t.Errorf("%q gives %q, want %q", test.in, got, test.want)
		}
	}
}

func TestCallID(t *testing.T) {
	long := strings.Repeat("a", 70)
	tests := []struct{ in, want string }{
		{"toolu_01-A", "toolu_01-A"},
		{"call.with:odd/characters", "call_with_odd_characters"},
		{"é", "_"},
		{"\U0001F648", "__"},
		{"\xed\xa0\xbd", "_"},
		{long, long[:64]},
		{long[:63] + "\U0001F648", long[:63] + "_"},
		{"", ""},
	}
	for _, test := range tests {
		if got := callID(test.in); got != test.want {
			t.Errorf("%q gives %q, want %q", test.in, got, test.want)
		}
	}
}

func TestSectionTextsEqualTheirSource(t *testing.T) {
	for name, text := range map[string]string{"section_updated.txt": sectionUpdated, "section_removed.txt": sectionRemoved} {
		want, err := os.ReadFile("../../conformance/texts/prompt/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if text != string(want) {
			t.Errorf("%s is %q here, the source has %q", name, text, want)
		}
	}
}

func TestAssemble(t *testing.T) {
	const mark = `"cache_control":{"type":"ephemeral"}`
	user, answered := encode(t, say(dialect.BlockUser, "u")), encode(t, answer(said("a")))
	system := encode(t, say(dialect.BlockSystem, "s"))
	b := answer(said("a"))
	b.Author.Reasoning = "low"
	levelled := encode(t, b)
	memory := say(dialect.BlockMemory, "m")
	memory.Mark, memory.MarkLife = true, time.Hour
	core := encode(t, memory)
	marked := func(piece string) string { return strings.TrimSuffix(piece, "}]}") + "," + mark + "}]}" }

	one := prefix(t, stable(1, "x"), []dialect.ToolDef{tool("a")}, plain()) // two marks
	split := prefix(t, stable(1, "x", "y"), []dialect.ToolDef{tool("a")}, plain())
	bare := prefix(t, stable(0), nil, plain())
	unmarked := prefix(t, stable(1, "x"), nil, with(func(m *dialect.ModelRecord) { m.CacheMarks = false }))
	effort := prefix(t, stable(0), nil, with(func(m *dialect.ModelRecord) { m.Switches.EffortInMessages = true }))
	tests := []struct {
		name   string
		prefix dialect.Prefix
		pieces []string
		want   []string
	}{
		{"nothing", bare, nil, nil},
		{"the newest", bare, []string{user}, []string{marked(user)}},
		{"the newest and the turn before", one, []string{user, user, answered, user, answered, user},
			[]string{user, user, answered, marked(user), answered, marked(user)}},
		{"an answer at the end", one, []string{user, answered}, []string{marked(user), answered}},
		{"no marks", unmarked, []string{user, answered, user}, []string{user, answered, user}},
		{"the memory core takes a mark", one, []string{core, user, answered, user}, []string{core, user, answered, marked(user)}},
		{"there is room beside the memory core", split, []string{core, user, answered, user},
			[]string{core, marked(user), answered, marked(user)}},
		{"the memory core alone", split, []string{core}, []string{core}},
		{"the memory core is the turn before", split, []string{core, answered, user}, []string{core, answered, marked(user)}},
		{"a system message waits for the answer", bare, []string{system, user, answered, system, system, user, "", answered, user},
			[]string{user, system, answered, marked(user), system, system, answered, marked(user)}},
		{"a system message at the end", bare, []string{user, answered, system, user}, []string{marked(user), answered, user, marked(system)}},
		{"effort", effort, []string{user, levelled, user}, []string{marked(user), levelled, marked(user)}},
		{"a model without effort messages", bare, []string{user, levelled, user}, []string{marked(user), answered, marked(user)}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var pieces [][]byte
			for _, p := range test.pieces {
				pieces = append(pieces, []byte(p))
			}
			c := Family{}.Assemble(test.prefix, pieces)
			var names, prefixed []string
			for _, s := range c.Sections {
				names = append(names, s.Name)
				if s.Name != dialect.SectionMessages {
					prefixed = append(prefixed, string(flat(s.Data)))
				}
			}
			start := test.prefix.Offsets[2]
			if got := strings.Join(prefixed, ""); got != string(test.prefix.Bytes[:start]) {
				t.Errorf("the sections before the messages are\n%s", got)
			}
			if len(names) == 0 || names[len(names)-1] != dialect.SectionMessages {
				t.Fatalf("the sections are %q", names)
			}
			got := string(flat(c.Sections[len(names)-1].Data))
			want := string(test.prefix.Bytes[start:]) + strings.Join(test.want, ",") + "]"
			if got != want {
				t.Errorf("the messages are\n%s\nwant\n%s", got, want)
			}
			total := 0
			for _, s := range c.Sections {
				total += bytes.Count(flat(s.Data), []byte(mark[:len(mark)-1]))
			}
			if total > maxMarks {
				t.Errorf("the content holds %d marks", total)
			}
			for i, p := range test.pieces {
				if string(pieces[i]) != p {
					t.Errorf("piece %d was changed", i)
				}
			}
		})
	}
	if c := (Family{}).Assemble(dialect.Prefix{Family: dialect.OpenAIChat, Offsets: []int{0}}, nil); len(c.Sections) != 0 {
		t.Error("a prefix of another family is assembled")
	}
}

// TestAssembleCopiesNothing finds every piece and the prefix in the buffers by their address.
func TestAssembleCopiesNothing(t *testing.T) {
	p := prefix(t, stable(1, "x"), []dialect.ToolDef{tool("a")}, plain())
	pieces := [][]byte{
		[]byte(encode(t, say(dialect.BlockUser, "u"))), []byte(encode(t, answer(said("a")))), []byte(encode(t, say(dialect.BlockUser, "v"))),
	}
	var buffers []*byte
	for _, s := range (Family{}).Assemble(p, pieces).Sections {
		for _, b := range s.Data {
			buffers = append(buffers, &b[0])
		}
	}
	for i, start := range []*byte{&p.Bytes[0], &p.Bytes[p.Offsets[1]], &p.Bytes[p.Offsets[2]], &pieces[0][0], &pieces[1][0], &pieces[2][0]} {
		if !slices.Contains(buffers, start) {
			t.Errorf("part %d was copied", i)
		}
	}
}
