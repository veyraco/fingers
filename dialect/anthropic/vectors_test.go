package anthropic

import (
	"bytes"
	"encoding/json"
	"net"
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

const corpus = "../../conformance/dialect"

// jsText is a string of a corpus file. It keeps halves of surrogate pairs, which encoding/json replaces.
type jsText string

func (s *jsText) UnmarshalJSON(raw []byte) error {
	if text, ok := inside(raw); ok {
		*s = jsText(appendUnescaped(nil, text))
	}
	return nil
}

type requestFile struct {
	Name         string
	Conversation conversation
	Requests     map[string]struct {
		Path    string
		Headers map[string]string
		Body    json.RawMessage
	}
}

type conversation struct {
	System   jsText
	Tools    []corpusTool
	Messages []corpusMessage
	Options  struct {
		Session     string
		Cache       string
		Reasoning   string
		MaxOutput   uint32 `json:"max_output"`
		Temperature *float32
		ToolChoice  string `json:"tool_choice"`
	}
}

type corpusTool struct {
	Name                string
	Description         string
	Parameters          json.RawMessage
	ConstrainedSampling *struct{ Strict string }
}

func (c corpusTool) def() dialect.ToolDef {
	return dialect.ToolDef{Name: c.Name, Description: c.Description, Schema: c.Parameters, Strict: c.ConstrainedSampling != nil}
}

type corpusMessage struct {
	Role         string
	Content      json.RawMessage
	From         string
	Effort       string
	StopReason   string
	ToolCallID   string
	ToolName     string
	IsError      bool
	Sections     json.RawMessage
	ToolsAdded   []corpusTool
	ToolsRemoved []struct{ Name string }
}

type corpusPart struct {
	Type      string
	Text      jsText
	Data      []byte // an image in base64
	MimeType  string
	Thinking  jsText
	Signature map[string]string
	Redacted  bool
	ID        string
	Name      string
	Arguments json.RawMessage
}

// parts returns the content of a message. A plain string is one text.
func (m corpusMessage) parts(t *testing.T) []corpusPart {
	t.Helper()
	if text, ok := inside(m.Content); ok {
		return []corpusPart{{Type: "text", Text: jsText(appendUnescaped(nil, text))}}
	}
	var parts []corpusPart
	if err := json.Unmarshal(m.Content, &parts); err != nil {
		t.Fatal(err)
	}
	return parts
}

func contentOf(t *testing.T, m corpusMessage) (content []dialect.ContentPart) {
	t.Helper()
	for _, p := range m.parts(t) {
		if p.Type == "image" {
			image := dialect.ImageRef{MediaType: p.MimeType, Size: uint64(len(p.Data)), Data: p.Data}
			content = append(content, dialect.ContentPart{Kind: dialect.ContentImage, Image: image})
		} else {
			content = append(content, dialect.ContentPart{Kind: dialect.ContentText, Text: []byte(p.Text)})
		}
	}
	return content
}

// textOnly returns the text of content that is one text.
func textOnly(content []dialect.ContentPart) (text []byte, ok bool) {
	if len(content) == 1 && content[0].Kind == dialect.ContentText {
		return content[0].Text, true
	}
	return nil, false
}

func connections(t *testing.T) map[string]dialect.ModelRecord {
	t.Helper()
	var file struct {
		Connections []struct {
			Name   string
			Family string
			Model  struct {
				ID            string
				ContextWindow uint32 `json:"context_window"`
				MaxOutput     uint32 `json:"max_output"`
			}
		}
	}
	read(t, filepath.Join(corpus, "connections.json"), &file)
	all := dialect.Switches{
		AdaptiveThinking: true, NoTemperature: true, StrictTools: true, SystemInMessages: true, ToolsInMessages: true,
		EagerToolInput: true,
	}
	effort := all
	effort.EffortInMessages = true
	switches := map[string]dialect.Switches{
		"anthropic-adaptive":   all,
		"anthropic-budget":     {StrictTools: true, EagerToolInput: true},
		"anthropic-effort":     effort,
		"anthropic-compatible": {NoMarksOnTools: true, CacheKey: true},
	}
	records := map[string]dialect.ModelRecord{}
	for _, c := range file.Connections {
		if c.Family != dialect.AnthropicMessages {
			continue
		}
		s, ok := switches[c.Name]
		if !ok {
			t.Fatalf("no switches for the connection %s", c.Name)
		}
		m := dialect.ModelRecord{
			Family: c.Family, Model: c.Model.ID, Window: c.Model.ContextWindow, MaxOutput: c.Model.MaxOutput, Images: true,
			CacheMarks: true, CacheDefault: 5 * time.Minute, CacheLong: time.Hour, Switches: s,
		}
		if c.Name == "anthropic-compatible" {
			m.CacheLong = 0
		}
		records[c.Name] = m
	}
	if len(records) != len(switches) {
		t.Fatalf("the corpus has %d connections of the family, want %d", len(records), len(switches))
	}
	return records
}

func read(t *testing.T, name string, into any) {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// caller does for a conversation of the corpus what the prompt builder and the engine do for a run: it folds later
// system messages into the prefix where the model does not take them, and repairs the history.
type caller struct {
	parts  dialect.StableParts
	tools  []dialect.ToolDef
	blocks []dialect.Block
}

// sections keeps the named sections of a system text in the order of their first appearance.
type sections []dialect.PromptSection

func (s *sections) change(changes []dialect.PromptSection) {
	for _, c := range changes {
		at := slices.IndexFunc(*s, func(o dialect.PromptSection) bool { return o.Name == c.Name })
		switch {
		case c.Removed && at >= 0:
			*s = slices.Delete(*s, at, at+1)
		case at >= 0:
			(*s)[at] = c
		case !c.Removed:
			*s = append(*s, c)
		}
	}
}

func changeTools(tools []dialect.ToolDef, c dialect.SystemChange) []dialect.ToolDef {
	for _, name := range c.ToolsRemoved {
		tools = slices.DeleteFunc(tools, func(t dialect.ToolDef) bool { return t.Name == name })
	}
	for _, added := range c.ToolsAdded {
		if at := slices.IndexFunc(tools, func(t dialect.ToolDef) bool { return t.Name == added.Name }); at >= 0 {
			tools[at] = added
		} else {
			tools = append(tools, added)
		}
	}
	return tools
}

func call(t *testing.T, c conversation, m dialect.ModelRecord) caller {
	t.Helper()
	var out caller
	var system [][]byte
	var named sections
	if c.System != "" {
		system = append(system, []byte(c.System))
	}
	for _, tool := range c.Tools {
		out.tools = append(out.tools, tool.def())
	}
	inMessages := m.Switches.SystemInMessages
	for i, msg := range c.Messages {
		switch msg.Role {
		case "user":
			b := dialect.Block{Kind: dialect.BlockUser, Content: contentOf(t, msg)}
			if text, ok := textOnly(b.Content); ok {
				b.Text, b.Content = text, nil
			}
			out.blocks = append(out.blocks, b)
		case "assistant":
			if msg.StopReason != "" && msg.StopReason != "length" {
				continue // a failed answer: the session projection leaves it out
			}
			out.blocks = append(out.blocks, answerOf(t, msg, m))
		case "toolResult":
			r := dialect.CallResult{CallID: msg.ToolCallID, Tool: msg.ToolName, Failed: msg.IsError, Content: contentOf(t, msg)}
			if text, ok := textOnly(r.Content); ok {
				r.Body, r.Content = text, nil
			}
			if last := len(out.blocks) - 1; last >= 0 && out.blocks[last].Kind == dialect.BlockResults {
				out.blocks[last].Results = append(out.blocks[last].Results, r)
			} else {
				out.blocks = append(out.blocks, dialect.Block{Kind: dialect.BlockResults, Results: []dialect.CallResult{r}})
			}
		case "system":
			b := systemOf(t, msg)
			if i > 0 && inMessages {
				if !m.Switches.ToolsInMessages || len(c.Tools) == 0 {
					t.Log("the tools of this change go to the prefix")
					out.tools = changeTools(out.tools, b.System)
					b.System.ToolsAdded, b.System.ToolsRemoved = nil, nil
				}
				out.blocks = append(out.blocks, b)
				continue
			}
			if len(b.Text) > 0 {
				system = append(system, b.Text)
			}
			named.change(b.System.Sections)
			out.tools = changeTools(out.tools, b.System)
		default:
			t.Fatalf("message %d has the role %q", i, msg.Role)
		}
	}
	for _, s := range named {
		system = append(system, s.Text)
	}
	for _, text := range system {
		out.parts.Parts = append(out.parts.Parts, dialect.StablePart{Kind: dialect.StableRules, Text: text})
	}
	out.parts.Shared = len(out.parts.Parts)
	out.blocks = dialect.Fit(out.blocks, m, dialect.FitTexts{
		NoResult: texts.Get("no_result.txt"), ImageOmittedUser: texts.Get("image_omitted_user.txt"),
		ImageOmittedTool: texts.Get("image_omitted_tool.txt"),
	})
	return out
}

func answerOf(t *testing.T, msg corpusMessage, m dialect.ModelRecord) dialect.Block {
	t.Helper()
	b := dialect.Block{Kind: dialect.BlockAnswer, Author: dialect.Author{Family: m.Family, Model: m.Model, Reasoning: msg.Effort}}
	if msg.From != "" {
		b.Author.Model = msg.From
	}
	for _, p := range msg.parts(t) {
		switch p.Type {
		case "text":
			b.Parts = append(b.Parts, dialect.AnswerPart{Kind: dialect.AnswerText, Text: []byte(p.Text)})
		case "thinking":
			b.Parts = append(b.Parts, dialect.AnswerPart{
				Kind: dialect.AnswerReasoning, Text: []byte(p.Thinking), Opaque: []byte(p.Signature[m.Family]), Redacted: p.Redacted,
			})
		case "toolCall":
			b.Parts = append(b.Parts, dialect.AnswerPart{
				Kind: dialect.AnswerToolCall, CallID: p.ID, Tool: p.Name, Arguments: p.Arguments,
			})
		default:
			t.Fatalf("an answer has a part %q", p.Type)
		}
	}
	return b
}

func systemOf(t *testing.T, msg corpusMessage) dialect.Block {
	t.Helper()
	b := dialect.Block{Kind: dialect.BlockSystem}
	for _, p := range msg.parts(t) {
		b.Text = append(b.Text, p.Text...)
	}
	o := members(msg.Sections)
	for name, value, ok := o.next(); ok; name, value, ok = o.next() {
		text, isText := inside(value)
		b.System.Sections = append(b.System.Sections, dialect.PromptSection{
			Name: string(name), Text: appendUnescaped(nil, text), Removed: !isText,
		})
	}
	for _, tool := range msg.ToolsAdded {
		b.System.ToolsAdded = append(b.System.ToolsAdded, tool.def())
	}
	for _, tool := range msg.ToolsRemoved {
		b.System.ToolsRemoved = append(b.System.ToolsRemoved, tool.Name)
	}
	return b
}

func encodeAll(t *testing.T, blocks []dialect.Block) [][]byte {
	t.Helper()
	pieces := make([][]byte, 0, len(blocks))
	for _, b := range blocks {
		piece, err := Family{}.EncodePiece(b)
		if err != nil {
			t.Fatal(err)
		}
		pieces = append(pieces, piece)
	}
	return pieces
}

func flat(data net.Buffers) []byte { return bytes.Join(data, nil) }

func decoded(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("the body is not JSON: %v\n%s", err, raw)
	}
	return body
}

// asBlocks writes the plain string of a user message as one text block. The legacy code sends a string when the cache is
// off; the engine always sends blocks (docs/notes/proposal-FX-14-1.md, DV-35).
func asBlocks(body map[string]any) {
	for _, m := range body["messages"].([]any) {
		message := m.(map[string]any)
		if text, ok := message["content"].(string); ok {
			message["content"] = []any{map[string]any{"type": "text", "text": text}}
		}
	}
}

// withoutLongMoving takes the long lifetime from the marks inside the messages. The engine asks for it only on the marks
// of the stable part (docs/notes/proposal-FX-14-1.md, DV-34).
func withoutLongMoving(body map[string]any) {
	for _, m := range body["messages"].([]any) {
		blocks, _ := m.(map[string]any)["content"].([]any)
		for _, b := range blocks {
			if mark, ok := b.(map[string]any)["cache_control"].(map[string]any); ok {
				delete(mark, "ttl")
			}
		}
	}
}

func TestRequestBodiesEqualTheRecordedOnes(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(corpus, "requests", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no request files: %v", err)
	}
	records := connections(t)
	compared := map[string]int{}
	for _, name := range files {
		var file requestFile
		read(t, name, &file)
		for connection, m := range records {
			want, ok := file.Requests[connection]
			if !ok {
				continue
			}
			compared[connection]++
			t.Run(file.Name+"/"+connection, func(t *testing.T) { compareRequest(t, file.Conversation, m, want.Body, want.Headers) })
		}
	}
	for connection := range records {
		if compared[connection] == 0 {
			t.Errorf("no recorded request for %s", connection)
		}
	}
	t.Logf("compared %v", compared)
}

func compareRequest(t *testing.T, c conversation, m dialect.ModelRecord, recorded []byte, headers map[string]string) {
	want := decoded(t, recorded)
	o := dialect.CallOptions{Model: m.Model, MaxOutput: uint32(want["max_tokens"].(float64)), Stream: true, Switches: m.Switches}
	o.Temperature = c.Options.Temperature
	o.NoTools = c.Options.ToolChoice == "none"
	if o.Reasoning = c.Options.Reasoning; o.Reasoning == "" {
		o.Reasoning = "off"
	}
	if c.Options.Cache == "none" {
		m.CacheMarks = false
		asBlocks(want)
	} else {
		o.CacheKey = c.Options.Session
	}

	made := call(t, c, m)
	if c.Options.Cache == "long" {
		made.parts.MarkLife = time.Hour
		withoutLongMoving(want)
	}
	p, err := Family{}.EncodePrefix(made.parts, made.tools, m)
	if err != nil {
		t.Fatal(err)
	}
	content := Family{}.Assemble(p, encodeAll(t, made.blocks))
	body := flat(Family{}.Frame(o, nil, content))

	got := decoded(t, body)
	if got["stream"] != true {
		t.Error("the body does not ask for a stream")
	}
	for _, field := range []string{"stream", "stream_options"} {
		delete(got, field)
		delete(want, field)
	}
	if !reflect.DeepEqual(got, want) {
		text, _ := json.Marshal(want)
		t.Errorf("the body is\n%s\nwant, in any order of keys,\n%s", body, text)
	}
	if n := bytes.Count(body, []byte(markHead)); n > maxMarks {
		t.Errorf("the body holds %d cache marks", n)
	}
	compareSchemas(t, body, recorded)

	set := map[string]string{}
	Headers(o, content, func(name, value string) { set[name] = value })
	if !reflect.DeepEqual(set, headers) {
		t.Errorf("the headers are %v, want %v", set, headers)
	}
}

// compareSchemas holds the schemas of the tools to the recorded bytes, the order of their keys included (GR620).
func compareSchemas(t *testing.T, got, want []byte) {
	t.Helper()
	schemas := func(body []byte) (out []string) {
		var b struct {
			Tools []struct {
				InputSchema json.RawMessage `json:"input_schema"`
			}
		}
		if err := json.Unmarshal(body, &b); err != nil {
			t.Fatal(err)
		}
		for _, tool := range b.Tools {
			var packed bytes.Buffer
			if err := json.Compact(&packed, tool.InputSchema); err != nil {
				t.Fatal(err)
			}
			out = append(out, packed.String())
		}
		return out
	}
	if g, w := schemas(got), schemas(want); !slices.Equal(g, w) {
		t.Errorf("the schemas are\n%s\nwant\n%s", strings.Join(g, "\n"), strings.Join(w, "\n"))
	}
}
