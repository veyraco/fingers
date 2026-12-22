package anthropic

import (
	"bytes"
	"encoding/json"
	"math"
	"net"
	"path/filepath"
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
		{"a request without tools", options(9000, adaptive, dialect.StepOptions{NoTools: true}), false, start},
	}
	for _, test := range tests {
		if got := string(appendOptions(nil, test.o, thinkingFor(test.o, test.tools), test.tools)); got != test.want {
			t.Errorf("%s: the options are\n%s\nwant\n%s", test.name, got, test.want)
		}
	}
}

func TestLimitOutput(t *testing.T) {
	record := func(window, largest uint32) dialect.ModelRecord {
		return dialect.ModelRecord{Window: window, MaxOutput: largest}
	}
	tests := []struct {
		name   string
		m      dialect.ModelRecord
		input  uint64
		want   uint32
		result uint32
	}{
		{"much room", record(200_000, 64_000), 1000, 32_000, 32_000},
		{"nothing asked", record(200_000, 64_000), 1000, 0, 64_000},
		{"more than the model has", record(200_000, 64_000), 1000, 100_000, 64_000},
		{"the fixed margin", record(100_000, 100_000), 10_000, 0, 85_904},
		{"the share of the input", record(200_000, 200_000), 100_000, 0, 85_000},
		{"the share is rounded up", record(200_000, 200_000), 100_001, 0, 84_998},
		{"no share when little is left", record(200_000, 64_000), 150_000, 0, 32_768},
		{"less than that", record(200_000, 64_000), 180_000, 0, 15_904},
		{"no room", record(200_000, 64_000), 197_000, 0, 1},
		{"more input than window", record(200_000, 64_000), math.MaxUint64, 0, 1},
		{"no window known", record(0, 64_000), 1_000_000, 0, 64_000},
		{"nothing known", record(0, 0), 5, 0, 0},
		{"nothing known but the wish", record(0, 0), 5, 7, 7},
	}
	for _, test := range tests {
		if got := LimitOutput(test.m, test.input, test.want); got != test.result {
			t.Errorf("%s: the limit is %d, want %d", test.name, got, test.result)
		}
	}
}

func TestClassifyEqualsTheTable(t *testing.T) {
	var table struct {
		Texts []struct{ Text, Class, Provider string }
	}
	read(t, filepath.Join(corpus, "errors.json"), &table)
	if len(table.Texts) == 0 {
		t.Fatal("the table is empty")
	}
	classes := map[string]dialect.Fault{"overflow": dialect.FaultTooLong, "retry": dialect.FaultRetry, "final": dialect.FaultFinal}
	for _, entry := range table.Texts {
		if entry.Provider != "" {
			continue // a rule for one provider that does not speak this format
		}
		want, ok := classes[entry.Class]
		if !ok {
			t.Fatalf("the table has a class %q", entry.Class)
		}
		if got := Classify(entry.Text); got != want {
			t.Errorf("%q is %d, want %d", entry.Text, got, want)
		}
	}
}
