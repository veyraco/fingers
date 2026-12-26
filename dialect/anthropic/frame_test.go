package anthropic

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"net"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
)

// sample is the content of a request with every section.
func sample(t *testing.T, m dialect.ModelRecord, messages ...dialect.Block) dialect.Content {
	t.Helper()
	p := prefix(t, stable(1, "rules"), []dialect.ToolDef{tool("a")}, m)
	return Family{}.Assemble(p, encodeAll(t, messages))
}

func section(c dialect.Content, name string) []byte {
	for _, s := range c.Sections {
		if s.Name == name {
			return flat(s.Data)
		}
	}
	return nil
}

func TestFrameIsFixed(t *testing.T) {
	c := sample(t, with(func(m *dialect.ModelRecord) { m.CacheMarks = false }), say(dialect.BlockUser, "hi"))
	const tools = `,"tools":[` + toolA + `}]`
	const messages = `,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`
	const head = `{"model":"claude","max_tokens":9000,"stream":true`
	o := dialect.CallOptions{Model: "claude", MaxOutput: 9000, Stream: true}

	got := string(flat(Family{}.Frame(o, nil, c)))
	if want := head + tools + `,"system":[{"type":"text","text":"rules"}]` + messages; got != want {
		t.Errorf("the body is\n%s\nwant\n%s", got, want)
	}
	lead := []byte(`Line \"1\".\n`)
	got = string(flat(Family{}.Frame(o, lead, c)))
	if want := head + tools + `,"system":[{"type":"text","text":"Line \"1\".\nrules"}]` + messages; got != want {
		t.Errorf("the body with a lead is\n%s\nwant\n%s", got, want)
	}

	bare := Family{}.Assemble(prefix(t, stable(0), nil, plain()), nil)
	got = string(flat(Family{}.Frame(o, lead, bare)))
	if want := head + `,"system":[{"type":"text","text":"Line \"1\".\n"}],"messages":[]}`; got != want {
		t.Errorf("the body with a lead and no system text is\n%s\nwant\n%s", got, want)
	}
	if got, want := string(flat(Family{}.Frame(dialect.CallOptions{}, nil, bare))), `{"model":"","messages":[]}`; got != want {
		t.Errorf("the body without options is %s, want %s", got, want)
	}
}

// TestFrameKeepsEverySection holds the framed body to the bytes of the sections, for every way they can be cut into
// buffers: a hop that read them from the network has others than the one that wrote them.
func TestFrameKeepsEverySection(t *testing.T) {
	m := with(func(m *dialect.ModelRecord) { m.Switches.EffortInMessages = true })
	c := sample(t, m, say(dialect.BlockUser, "one"), answer(said("two")), say(dialect.BlockUser, "three"))
	o := dialect.CallOptions{Model: "claude", MaxOutput: 9000, Stream: true, Switches: m.Switches}
	o.Reasoning = "medium"
	const marker = `,{"role":"system","content":[],"output_config":{"effort":"medium"}}`
	for _, lead := range []string{"", "lead "} {
		var whole []byte
		for n := 1; n < 60; n++ {
			var cutContent dialect.Content
			for _, s := range c.Sections {
				var data net.Buffers
				for rest := flat(s.Data); len(rest) > 0; {
					data, rest = append(data, rest[:min(n, len(rest))], nil), rest[min(n, len(rest)):]
				}
				cutContent.Sections = append(cutContent.Sections, dialect.Section{Name: s.Name, Data: data})
			}
			body := flat(Family{}.Frame(o, []byte(lead), cutContent))
			if whole == nil {
				whole = body
			}
			if !bytes.Equal(body, whole) {
				t.Fatalf("in buffers of %d bytes the body is\n%s\nwant\n%s", n, body, whole)
			}
		}
		if body := flat(Family{}.Frame(o, []byte(lead), c)); !bytes.Equal(body, whole) {
			t.Fatalf("the body is\n%s\nwant\n%s", body, whole)
		}
		if !json.Valid(whole) {
			t.Fatalf("the body is not JSON: %s", whole)
		}
		messages := section(c, dialect.SectionMessages)
		wants := map[string]string{
			dialect.SectionTools:    string(section(c, dialect.SectionTools)),
			dialect.SectionSystem:   systemHead + lead + strings.TrimPrefix(string(section(c, dialect.SectionSystem)), systemHead),
			dialect.SectionMessages: string(messages[:len(messages)-1]) + marker + "]",
		}
		for name, want := range wants {
			if !strings.Contains(string(whole), `,"`+name+`":`+want) {
				t.Errorf("the section %s is not in the body as it was", name)
			}
		}
	}
}

func TestOptions(t *testing.T) {
	warm, broken := float32(0.2), float32(math.NaN())
	adaptive := dialect.Switches{AdaptiveThinking: true}
	effort := dialect.Switches{AdaptiveThinking: true, EffortInMessages: true}
	options := func(maxOutput uint32, s dialect.Switches, o dialect.StepOptions) dialect.CallOptions {
		return dialect.CallOptions{StepOptions: o, Model: "m", MaxOutput: maxOutput, Switches: s}
	}
	const start = `{"model":"m","max_tokens":9000`
	schema := &dialect.OutputSchema{Schema: json.RawMessage(`{ "type": "object", "title": "a < b" }`)}
	const format = `"format":{"type":"json_schema","schema":{"type":"object","title":"a < b"}}`
	const off = `,"thinking":{"type":"disabled"}`
	tests := []struct {
		name  string
		o     dialect.CallOptions
		tools bool
		want  string
	}{
		{"nothing", options(9000, adaptive, dialect.StepOptions{}), true, start},
		{"a temperature", options(9000, dialect.Switches{}, dialect.StepOptions{Temperature: &warm}), true, start + `,"temperature":0.2`},
		{"no number", options(9000, dialect.Switches{}, dialect.StepOptions{Temperature: &broken}), true, start},
		{"no temperature there", options(9000, dialect.Switches{NoTemperature: true}, dialect.StepOptions{Temperature: &warm}), true, start},
		{"a temperature beside thinking", options(9000, adaptive, dialect.StepOptions{Temperature: &warm, Reasoning: "max"}), true,
			start + `,"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"max"}`},
		{"off", options(9000, adaptive, dialect.StepOptions{Reasoning: "off"}), true, start + off},
		{"none", options(9000, effort, dialect.StepOptions{Reasoning: "none"}), true, start + off},
		{"a word of its own", options(9000, adaptive, dialect.StepOptions{Reasoning: "deep"}), true,
			start + `,"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"high"}`},
		{"effort in messages", options(9000, effort, dialect.StepOptions{Reasoning: "max"}), true, start +
			`,"thinking":{"type":"adaptive","display":"summarized","block_binding":{"prefix_mismatch_behavior":"drop_block"}},"output_config":{"effort":"low"}`},
		{"a budget", options(9000, dialect.Switches{}, dialect.StepOptions{Reasoning: "low"}), true,
			start + `,"thinking":{"type":"enabled","budget_tokens":2048,"display":"summarized"}`},
		{"a budget that leaves room for the answer", options(9000, dialect.Switches{}, dialect.StepOptions{Reasoning: "high"}), true,
			start + `,"thinking":{"type":"enabled","budget_tokens":7976,"display":"summarized"}`},
		{"no room for a budget", options(2047, dialect.Switches{}, dialect.StepOptions{Reasoning: "high"}), true,
			`{"model":"m","max_tokens":2047` + off},
		{"just room for a budget", options(2048, dialect.Switches{}, dialect.StepOptions{Reasoning: "minimal"}), true,
			`{"model":"m","max_tokens":2048,"thinking":{"type":"enabled","budget_tokens":1024,"display":"summarized"}`},
		{"a forced tool", options(9000, adaptive, dialect.StepOptions{ForceTool: "a", Reasoning: "low"}), true,
			start + `,"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"low"},"tool_choice":{"type":"tool","name":"a"}`},
		{"a forced tool beside a budget", options(9000, dialect.Switches{}, dialect.StepOptions{ForceTool: "a", Reasoning: "low"}), true,
			start + off + `,"tool_choice":{"type":"tool","name":"a"}`},
		{"no tools", options(9000, adaptive, dialect.StepOptions{NoTools: true, ForceTool: "a"}), true, start + `,"tool_choice":{"type":"none"}`},
		{"stop sequences behind the choice of tools", options(9000, adaptive, dialect.StepOptions{NoTools: true, Stop: &dialect.StopSequences{"\nUser:", `"é"`}}), true,
			start + `,"tool_choice":{"type":"none"},"stop_sequences":["\nUser:","\"é\""]`},
		{"an empty list of stop sequences", options(9000, adaptive, dialect.StepOptions{Stop: &dialect.StopSequences{}}), true, start},
		{"an output schema", options(9000, adaptive, dialect.StepOptions{OutputSchema: schema}), true, start + `,"output_config":{` + format + `}`},
		{"an output schema beside a level", options(9000, adaptive, dialect.StepOptions{OutputSchema: schema, Reasoning: "max"}), true,
			start + `,"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"max",` + format + `}`},
		{"an output schema beside effort in messages", options(9000, effort, dialect.StepOptions{OutputSchema: schema, Reasoning: "max"}), true, start +
			`,"thinking":{"type":"adaptive","display":"summarized","block_binding":{"prefix_mismatch_behavior":"drop_block"}},` +
			`"output_config":{"effort":"low",` + format + `}`},
		{"an output schema without thinking", options(9000, adaptive, dialect.StepOptions{OutputSchema: schema, Reasoning: "off"}), true,
			start + off + `,"output_config":{` + format + `}`},
		{"an output schema beside a budget", options(9000, dialect.Switches{}, dialect.StepOptions{OutputSchema: schema, Reasoning: "low"}), true,
			start + `,"thinking":{"type":"enabled","budget_tokens":2048,"display":"summarized"},"output_config":{` + format + `}`},
		{"a schema that is no object cannot break the body",
			options(9000, adaptive, dialect.StepOptions{OutputSchema: &dialect.OutputSchema{Schema: json.RawMessage(`{}},"model":"x"`)}}), true,
			start + `,"output_config":{"format":{"type":"json_schema","schema":null}}`},
		{"a request without tools", options(9000, adaptive, dialect.StepOptions{NoTools: true}), false, start},
	}
	for _, test := range tests {
		if got := string(appendOptions(nil, test.o, thinkingFor(test.o, test.tools), test.tools)); got != test.want {
			t.Errorf("%s: the options are\n%s\nwant\n%s", test.name, got, test.want)
		}
	}
}

// TestTheHeaderOfTheSession: no recorded connection of this family has the form "openrouter" (GR642).
func TestTheHeaderOfTheSession(t *testing.T) {
	const plainForm, router = "x-session-affinity", "x-session-id"
	for _, test := range []struct {
		form  string
		takes bool // CacheKey of the record
		key   string
		want  string // the one header that holds the key, empty for none
	}{
		{"", true, "s", plainForm},
		{"openai", true, "s", plainForm},
		{"openai-nosession", true, "s", plainForm},
		{"openrouter", true, "s", router},
		{"openrouter", true, "", ""},
		{"openrouter", false, "s", ""},
		{"new", true, "s", plainForm}, // EncodePrefix refused the record before
	} {
		s := dialect.Switches{CacheKey: test.takes, SessionHeaders: test.form}
		if test.form != "new" {
			prefix(t, stable(0), nil, with(func(m *dialect.ModelRecord) { m.Switches = s }))
		}
		got := map[string]string{}
		Headers(dialect.CallOptions{StepOptions: dialect.StepOptions{CacheKey: test.key}, Switches: s}, dialect.Content{},
			func(name, value string) { got[name] = value })
		want := map[string]string{"anthropic-version": Version}
		if test.want != "" {
			want[test.want] = test.key
		}
		if !maps.Equal(got, want) {
			t.Errorf("the form %q, taken %t, the key %q: the headers are %v, want %v", test.form, test.takes, test.key, got, want)
		}
	}
}

// TestFrameForAHostThatNamesTheModelInTheAddress pins the body of ModelInPath and VersionInBody, byte for byte: the
// model leaves the body, the version enters it, and nothing else moves (NR36). Every body stays JSON, also the one that
// has no option left in front of its sections.
func TestFrameForAHostThatNamesTheModelInTheAddress(t *testing.T) {
	c := sample(t, with(func(m *dialect.ModelRecord) { m.CacheMarks = false }), say(dialect.BlockUser, "hi"))
	const sections = `,"tools":[` + toolA + `}],"system":[{"type":"text","text":"rules"}]` +
		`,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`
	const rest = `"max_tokens":9000,"stream":true`
	base := dialect.CallOptions{Model: "claude", MaxOutput: 9000, Stream: true}
	for _, test := range []struct {
		name     string
		switches dialect.Switches
		options  dialect.CallOptions
		want     string
	}{
		{"neither", dialect.Switches{}, base, `{"model":"claude",` + rest + sections},
		{"the model in the path", dialect.Switches{ModelInPath: true}, base, `{` + rest + sections},
		{"the version in the body", dialect.Switches{VersionInBody: "host-2023-10-16"}, base,
			`{"model":"claude","anthropic_version":"host-2023-10-16",` + rest + sections},
		{"both", dialect.Switches{ModelInPath: true, VersionInBody: "host-2023-10-16"}, base,
			`{"anthropic_version":"host-2023-10-16",` + rest + sections},
		{"a version that needs escapes", dialect.Switches{ModelInPath: true, VersionInBody: `a"b`}, base,
			`{"anthropic_version":"a\"b",` + rest + sections},
		{"no option at all", dialect.Switches{ModelInPath: true}, dialect.CallOptions{Model: "claude"}, `{` + sections[1:]},
		{"a switch of the other family", dialect.Switches{CostInUsage: true}, base, `{"model":"claude",` + rest + sections},
	} {
		o := test.options
		o.Switches = test.switches
		got := flat(Family{}.Frame(o, nil, c))
		if string(got) != test.want {
			t.Errorf("%s: the body is\n%s\nwant\n%s", test.name, got, test.want)
		}
		if !json.Valid(got) {
			t.Errorf("%s: the body is no JSON: %s", test.name, got)
		}
	}
}
