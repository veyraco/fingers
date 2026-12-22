package openaichat

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/texts"
)

// corpus is the folder of the recorded requests and streams.
const corpus = "../../conformance/dialect/"

// jsonText is the text of a JSON string that may hold halves of surrogate pairs, which encoding/json would replace.
type jsonText []byte

func (s *jsonText) UnmarshalJSON(raw []byte) error {
	if raw[0] == '"' {
		*s = appendUnescaped([]byte{}, raw[1:len(raw)-1])
	}
	return nil
}

func load(t testing.TB, path string, v any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// connection is one recorded connection as a catalogue record and the choices that its legacy flags made elsewhere.
type connection struct {
	record   dialect.ModelRecord
	model    string             // the provider's own name
	levels   map[string]*string // thinking_levels of the corpus
	thinks   bool
	keyLong  bool   // the cache key goes out with a long lifetime only
	noLong   bool   // there is no long lifetime
	affinity string // the form of the session headers
}

// connections holds the switches of each openai_chat connection. The model facts come from connections.json.
func connections(t testing.TB) map[string]connection {
	t.Helper()
	out := map[string]connection{
		"openai": {
			record: dialect.ModelRecord{Switches: dialect.Switches{StrictTools: true, CacheKey: true}},
		},
		"openrouter": {
			record: dialect.ModelRecord{Switches: dialect.Switches{
				ThinkingFormat: "openrouter", NoDeveloperRole: true, CacheKey: true,
			}},
			keyLong: true, affinity: AffinityOpenRouter,
		},
		"openrouter-claude": {
			record: dialect.ModelRecord{
				CacheMarks: true, CacheDefault: 5 * time.Minute, CacheLong: time.Hour,
				Switches: dialect.Switches{
					ThinkingFormat: "openrouter", NoDeveloperRole: true, CacheKey: true, StrictTools: true,
				},
			},
			keyLong: true, affinity: AffinityOpenRouter,
		},
		"qwen-effort": {
			record: dialect.ModelRecord{Switches: dialect.Switches{
				ThinkingFormat: "openai", NoDeveloperRole: true, NoStore: true, MaxTokensField: "max_tokens", CacheKey: true,
			}},
			noLong: true, affinity: AffinityNoSession,
		},
		"qwen-enable-thinking": {
			record: dialect.ModelRecord{Switches: dialect.Switches{
				ThinkingFormat: "qwen", NoDeveloperRole: true, NoStore: true, MaxTokensField: "max_tokens", StrictTools: true,
			}},
		},
		"qwen-chat-template": {
			record: dialect.ModelRecord{Switches: dialect.Switches{
				ThinkingFormat: "qwen-chat-template", NoDeveloperRole: true, NoStore: true, MaxTokensField: "max_tokens",
				CacheKey: true,
			}},
			noLong: true, affinity: AffinityOpenAI,
		},
		"compatible": {
			record:  dialect.ModelRecord{Switches: dialect.Switches{NoDeveloperRole: true, CacheKey: true}},
			keyLong: true,
		},
	}
	var file struct {
		Connections []struct {
			Name, Family string
			Model        struct {
				ID             string
				Reasoning      bool
				Input          []string
				ContextWindow  uint32             `json:"context_window"`
				MaxOutput      uint32             `json:"max_output"`
				ThinkingLevels map[string]*string `json:"thinking_levels"`
			}
		}
	}
	load(t, corpus+"connections.json", &file)
	found := 0
	for _, c := range file.Connections {
		if c.Family != dialect.OpenAIChat {
			continue
		}
		own, ok := out[c.Name]
		if !ok {
			t.Fatalf("the corpus has a new connection %q", c.Name)
		}
		found++
		own.model, own.levels, own.thinks = c.Model.ID, c.Model.ThinkingLevels, c.Model.Reasoning
		own.record.Family, own.record.Model = c.Family, c.Name
		own.record.Window, own.record.MaxOutput = c.Model.ContextWindow, c.Model.MaxOutput
		own.record.Images = slices.Contains(c.Model.Input, "image")
		out[c.Name] = own
	}
	if found != len(out) {
		t.Fatalf("the corpus has %d connections of this family, want %d", found, len(out))
	}
	return out
}

// effort maps a thinking level as the catalogue of the caller does: a level that the model does not have becomes the
// next higher one, else the next lower one.
func (c connection) effort(level string) string {
	if !c.thinks {
		return ""
	}
	has := func(level string) (string, bool) {
		if mapped, known := c.levels[level]; known {
			if mapped == nil {
				return "", false
			}
			return *mapped, true
		}
		return level, level != "xhigh"
	}
	if level == "" || level == "off" {
		if mapped, ok := has("off"); ok && mapped != "off" {
			return mapped
		}
		return noReasoning
	}
	order := []string{"minimal", "low", "medium", "high", "xhigh"}
	at := slices.Index(order, level)
	for _, l := range order[at:] {
		if mapped, ok := has(l); ok {
			return mapped
		}
	}
	for at--; at >= 0; at-- {
		if mapped, ok := has(order[at]); ok {
			return mapped
		}
	}
	return noReasoning
}

type corpusTool struct {
	Name, Description   string
	Parameters          json.RawMessage
	ConstrainedSampling json.RawMessage
}

func (c corpusTool) def() dialect.ToolDef {
	return dialect.ToolDef{
		Name: c.Name, Description: c.Description, Schema: c.Parameters, Strict: c.ConstrainedSampling != nil,
	}
}

type corpusPart struct {
	Type      string
	Text      jsonText
	Thinking  jsonText
	Redacted  bool
	Signature map[string]jsonText
	ID, Name  string
	Arguments json.RawMessage
	Data      []byte
	MimeType  string
}

type corpusMessage struct {
	Role, StopReason, From string
	Content                json.RawMessage
	ToolCallID, ToolName   string
	IsError                bool
	Sections               json.RawMessage
	ToolsAdded             []corpusTool
	ToolsRemoved           []struct{ Name string }
}

// parts reads the content of a message: a string gives one text part.
func (m corpusMessage) parts(t testing.TB) []corpusPart {
	t.Helper()
	if m.Content[0] == '"' {
		var text jsonText
		if err := json.Unmarshal(m.Content, &text); err != nil {
			t.Fatal(err)
		}
		return []corpusPart{{Type: "text", Text: text}}
	}
	var parts []corpusPart
	if err := json.Unmarshal(m.Content, &parts); err != nil {
		t.Fatal(err)
	}
	return parts
}

type requestFile struct {
	Name         string
	Conversation struct {
		System   jsonText
		Tools    []corpusTool
		Messages []corpusMessage
		Options  struct {
			Session, Cache, Reasoning string
			MaxOutput                 uint32 `json:"max_output"`
			Temperature               *float32
			ToolChoice                string `json:"tool_choice"`
		}
	}
	Requests map[string]struct {
		Path    string
		Headers map[string]string
		Body    json.RawMessage
	}
}

func content(parts []corpusPart) []dialect.ContentPart {
	var out []dialect.ContentPart
	for _, p := range parts {
		if p.Type == "image" {
			out = append(out, dialect.ContentPart{
				Kind: dialect.ContentImage, Image: dialect.ImageRef{MediaType: p.MimeType, Data: p.Data},
			})
			continue
		}
		out = append(out, dialect.ContentPart{Kind: dialect.ContentText, Text: p.Text})
	}
	return out
}

// neutral turns a recorded conversation into what the engine hands to a family. Later changes of the system text and
// of the tools are folded into the stable parts, as a prefix that is built again holds them. The answers that broke are
// left out, as the session leaves them out.
func (f *requestFile) neutral(t testing.TB, m dialect.ModelRecord) (dialect.StableParts, []dialect.ToolDef, []dialect.Block) {
	t.Helper()
	var system [][]byte
	var names []string
	sections := map[string]jsonText{}
	tools := slices.Clone(f.Conversation.Tools)
	var blocks []dialect.Block
	if len(f.Conversation.System) > 0 {
		system = append(system, f.Conversation.System)
	}
	for _, message := range f.Conversation.Messages {
		parts := message.parts(t)
		switch message.Role {
		case "system":
			if len(parts[0].Text) > 0 {
				system = append(system, parts[0].Text)
			}
			for name, value := range members(message.Sections) {
				key := string(name)
				if string(value) == "null" {
					delete(sections, key)
					continue
				}
				if _, known := sections[key]; !known && !slices.Contains(names, key) {
					names = append(names, key)
				}
				sections[key] = appendUnescaped(nil, value[1:len(value)-1])
			}
			for _, removed := range message.ToolsRemoved {
				tools = slices.DeleteFunc(tools, func(have corpusTool) bool { return have.Name == removed.Name })
			}
			for _, added := range message.ToolsAdded {
				at := slices.IndexFunc(tools, func(have corpusTool) bool { return have.Name == added.Name })
				if at < 0 {
					tools = append(tools, added)
				} else {
					tools[at] = added
				}
			}
		case "user":
			b := dialect.Block{Kind: dialect.BlockUser}
			if message.Content[0] == '"' {
				b.Text = parts[0].Text
			} else {
				b.Content = content(parts)
			}
			blocks = append(blocks, b)
		case "assistant":
			if message.StopReason == "error" || message.StopReason == "aborted" {
				continue
			}
			b := dialect.Block{Kind: dialect.BlockAnswer, Author: dialect.Author{Family: m.Family, Model: m.Model}}
			if message.From != "" {
				b.Author.Model = message.From
			}
			for _, p := range parts {
				part := dialect.AnswerPart{Opaque: p.Signature[dialect.OpenAIChat]}
				switch p.Type {
				case "text":
					part.Kind, part.Text = dialect.AnswerText, p.Text
				case "thinking":
					part.Kind, part.Text, part.Redacted = dialect.AnswerReasoning, p.Thinking, p.Redacted
				case "toolCall":
					part.Kind, part.CallID, part.Tool, part.Arguments = dialect.AnswerToolCall, p.ID, p.Name, p.Arguments
				default:
					t.Fatalf("a part of the type %q", p.Type)
				}
				b.Parts = append(b.Parts, part)
			}
			blocks = append(blocks, b)
		case "toolResult":
			r := dialect.CallResult{CallID: message.ToolCallID, Tool: message.ToolName, Failed: message.IsError}
			if len(parts) == 1 && parts[0].Type == "text" {
				r.Body = parts[0].Text
			} else {
				r.Content = content(parts)
			}
			if n := len(blocks); n > 0 && blocks[n-1].Kind == dialect.BlockResults {
				blocks[n-1].Results = append(blocks[n-1].Results, r)
			} else {
				blocks = append(blocks, dialect.Block{Kind: dialect.BlockResults, Results: []dialect.CallResult{r}})
			}
		default:
			t.Fatalf("a message of the role %q", message.Role)
		}
	}
	for _, name := range names {
		if text, ok := sections[name]; ok {
			system = append(system, text)
		}
	}
	var stable dialect.StableParts
	for _, text := range system {
		stable.Parts = append(stable.Parts, dialect.StablePart{Text: text})
	}
	stable.Shared = len(stable.Parts)
	var defs []dialect.ToolDef
	for _, tool := range tools {
		defs = append(defs, tool.def())
	}
	return stable, defs, dialect.Fit(blocks, m, dialect.FitTexts{
		NoResult:         texts.Get("no_result.txt"),
		ImageOmittedUser: texts.Get("image_omitted_user.txt"),
		ImageOmittedTool: texts.Get("image_omitted_tool.txt"),
	})
}

// request encodes, assembles and frames a request.
func request(
	t testing.TB, stable dialect.StableParts, tools []dialect.ToolDef, blocks []dialect.Block, m dialect.ModelRecord,
	o dialect.CallOptions, lead string,
) []byte {
	t.Helper()
	p, pieces := encode(t, stable, tools, blocks, m)
	o.Switches = m.Switches
	return flat(Family{}.Frame(o, []byte(lead), Family{}.Assemble(p, pieces)))
}

func encode(
	t testing.TB, stable dialect.StableParts, tools []dialect.ToolDef, blocks []dialect.Block, m dialect.ModelRecord,
) (dialect.Prefix, [][]byte) {
	t.Helper()
	p, err := Family{}.EncodePrefix(stable, tools, m)
	if err != nil {
		t.Fatal(err)
	}
	var pieces [][]byte
	for _, b := range blocks {
		piece, err := Family{}.EncodePiece(b)
		if err != nil {
			t.Fatal(err)
		}
		pieces = append(pieces, piece)
	}
	return p, pieces
}

func flat(buffers [][]byte) []byte { return bytes.Join(buffers, nil) }

// decoded reads a body as JSON values. The numbers keep their digits.
func decoded(t testing.TB, body []byte) map[string]any {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var v map[string]any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("%v in %s", err, body)
	}
	return v
}

// withoutLongMoving takes the long lifetime from the marks behind the system text. The engine has it only on the marks of
// the prefix and on a block that asked for it (DV-31, docs/notes/proposal-FX-13-3.md).
func withoutLongMoving(body map[string]any) {
	for _, m := range body["messages"].([]any) {
		message := m.(map[string]any)
		if message["role"] == "system" || message["role"] == "developer" {
			continue
		}
		parts, _ := message["content"].([]any)
		for _, p := range parts {
			if mark, ok := p.(map[string]any)["cache_control"].(map[string]any); ok {
				delete(mark, "ttl")
			}
		}
	}
}

func TestRequestsOfTheCorpus(t *testing.T) {
	all := connections(t)
	files, err := filepath.Glob(corpus + "requests/*.json")
	if err != nil || len(files) == 0 {
		t.Fatal("no requests", err)
	}
	compared := 0
	for _, path := range files {
		var f requestFile
		load(t, path, &f)
		for name, want := range f.Requests {
			c, ok := all[name]
			if !ok {
				continue
			}
			compared++
			t.Run(f.Name+"/"+name, func(t *testing.T) {
				o := f.Conversation.Options
				m := c.record
				stable, tools, blocks := f.neutral(t, m)
				long := o.Cache == "long"
				if long {
					stable.MarkLife = time.Hour
				}
				options := dialect.CallOptions{Model: c.model, Stream: true}
				options.Reasoning = c.effort(o.Reasoning)
				options.Temperature = o.Temperature
				options.NoTools = o.ToolChoice == "none"
				options.MaxOutput = LimitOutput(m, 1000, o.MaxOutput)
				options.LongCache = long && !c.noLong
				if o.Cache != "none" && (long || !c.keyLong) {
					options.CacheKey = o.Session
				}
				if o.Cache == "none" {
					m.CacheMarks = false
				}

				got := decoded(t, request(t, stable, tools, blocks, m, options, ""))
				recorded := decoded(t, want.Body)
				if long {
					withoutLongMoving(recorded)
				}
				for _, transport := range []string{"stream", "stream_options"} {
					delete(got, transport)
					delete(recorded, transport)
				}
				if !reflect.DeepEqual(got, recorded) {
					g, _ := json.MarshalIndent(got, "", " ")
					w, _ := json.MarshalIndent(recorded, "", " ")
					t.Errorf("the body differs\n got %s\nwant %s", g, w)
				}

				headers := map[string]string{}
				if o.Cache != "none" {
					set := func(name, value string) { headers[name] = value }
					if err := AffinityHeaders(c.affinity, o.Session, set); err != nil {
						t.Fatal(err)
					}
				}
				if !maps.Equal(headers, want.Headers) {
					t.Errorf("the headers are %v, want %v", headers, want.Headers)
				}
			})
		}
	}
	if compared < 200 {
		t.Errorf("only %d requests were compared", compared)
	}
}

func TestErrorTextsOfTheCorpus(t *testing.T) {
	var file struct {
		Texts []struct{ Text, Provider, Class string }
	}
	load(t, corpus+"errors.json", &file)
	classes := map[string]dialect.Fault{
		"overflow": dialect.FaultTooLong, "retry": dialect.FaultRetry, "final": dialect.FaultFinal,
	}
	if len(file.Texts) < 100 {
		t.Fatalf("only %d texts", len(file.Texts))
	}
	for _, e := range file.Texts {
		want := classes[e.Class]
		if e.Provider == "cerebras" && strings.HasPrefix(e.Text, "400 ") {
			// DV-32 (docs/notes/proposal-FX-13-3.md): the legacy code knows by the provider's name that this empty answer
			// means a long conversation. The family has no such branch: without a text the error is final.
			want = dialect.FaultFinal
		}
		if got := Classify(e.Text); got != want {
			t.Errorf("%q is %d, want %d (%s)", e.Text, got, want, e.Class)
		}
	}
}

func TestStripLoneSurrogates(t *testing.T) {
	var file struct {
		Cases []struct{ Input, Output jsonText }
	}
	load(t, "../../conformance/json/surrogates.json", &file)
	if len(file.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range file.Cases {
		in := bytes.Clone(c.Input)
		if got := stripLoneSurrogates(c.Input); !bytes.Equal(got, c.Output) {
			t.Errorf("%q gives %q, want %q", c.Input, got, c.Output)
		}
		if !bytes.Equal(in, c.Input) {
			t.Errorf("%q was changed", in)
		}
	}
	// A Korean syllable begins with the same byte as a half and stays.
	if text := []byte("\uD55C\uAE00"); string(stripLoneSurrogates(text)) != "\uD55C\uAE00" {
		t.Error("a syllable was taken for a half")
	}
	// Two halves that stand together are a pair, however they came together.
	if text := "\xED\xA0\xBD\xED\xB9\x88"; string(stripLoneSurrogates([]byte(text))) != text {
		t.Error("a pair was taken apart")
	}
}

// streamPaths returns the recorded streams of the family. A stream that the engine reads in another way than the legacy
// code has a file in engine/, which counts (GR621).
func streamPaths(t testing.TB) []string {
	t.Helper()
	paths, err := filepath.Glob(corpus + "streams/openai-*.json")
	if err != nil || len(paths) < 20 {
		t.Fatal("too few streams", len(paths), err)
	}
	for i, path := range paths {
		own := corpus + "engine/" + filepath.Base(path)
		if _, err := os.Stat(own); err == nil {
			paths[i] = own
		}
	}
	return paths
}
