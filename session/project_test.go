package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
)

// The two functions below bring a recorded conversation and a projected one into the same lines:
// one for each message and one, indented, for each of its parts that says something. They share no code with the
// package, so a mistake there cannot hide here.

// sayMessages writes messages as the frozen code gives them to a model.
func sayMessages(t *testing.T, messages []map[string]any) []string {
	t.Helper()
	text := func(m map[string]any, name string) string {
		s, _ := m[name].(string)
		return s
	}
	list := func(m map[string]any, name string) []map[string]any {
		var out []map[string]any
		items, _ := m[name].([]any)
		for _, item := range items {
			out = append(out, item.(map[string]any))
		}
		return out
	}
	var out []string
	for _, m := range messages {
		switch role := text(m, "role"); role {
		case "user", "system":
			out = append(out, role)
		case "assistant":
			family := map[string]string{
				"anthropic-messages": "anthropic_messages",
				"openai-completions": "openai_chat",
			}[text(m, "api")]
			out = append(out, fmt.Sprintf("assistant %s %s %s", family, text(m, "model"), text(m, "thinkingLevel")))
		case "toolResult":
			out = append(out, fmt.Sprintf("result %s %s %v", text(m, "toolCallId"), text(m, "toolName"), m["isError"]))
		default:
			t.Fatalf("a model gets no message of the role %q", role)
		}
		if s := text(m, "content"); s != "" {
			out = append(out, " text "+s)
		}
		for _, p := range list(m, "content") {
			switch kind := text(p, "type"); kind {
			case "text":
				if s := text(p, "text") + text(p, "textSignature"); s != "" {
					out = append(out, " text "+s)
				}
			case "image":
				out = append(out, " image "+text(p, "mimeType")+" "+text(p, "data"))
			case "thinking":
				out = append(out, " thinking "+text(p, "thinking")+text(p, "thinkingSignature"))
			case "toolCall":
				args, err := json.Marshal(p["arguments"])
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, fmt.Sprintf(" call %s %s %s", text(p, "id"), text(p, "name"), args))
			default:
				t.Fatalf("the test does not know a part %q", kind)
			}
		}
		if sections, ok := m["sections"].(map[string]any); ok {
			var lines []string
			for name, value := range sections {
				lines = append(lines, fmt.Sprintf(" section %s %v", name, value))
			}
			slices.Sort(lines)
			out = append(out, lines...)
		}
		for _, tool := range list(m, "toolsAdded") {
			schema, err := json.Marshal(tool["parameters"])
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprintf(" tool %s %s %s", text(tool, "name"), text(tool, "description"), schema))
		}
		for _, tool := range list(m, "toolsRemoved") {
			out = append(out, " no tool "+text(tool, "name"))
		}
	}
	return out
}

// sayBlocks writes blocks in the same way.
func sayBlocks(t *testing.T, blocks []dialect.Block) []string {
	t.Helper()
	sorted := func(raw []byte) string {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	var out []string
	content := func(text []byte, parts []dialect.ContentPart) {
		if len(text) > 0 && len(parts) > 0 {
			t.Errorf("a block has both text %q and parts", text)
		}
		if len(text) > 0 {
			out = append(out, " text "+string(text))
		}
		for _, p := range parts {
			switch p.Kind {
			case dialect.ContentText:
				if len(p.Text) > 0 {
					out = append(out, " text "+string(p.Text))
				}
			case dialect.ContentImage:
				if p.Image.Size != uint64(len(p.Image.Data)) || p.Image.Hash != sha256.Sum256(p.Image.Data) {
					t.Errorf("the reference of an image does not fit its bytes: %+v", p.Image)
				}
				data := base64.StdEncoding.EncodeToString(p.Image.Data)
				out = append(out, " image "+p.Image.MediaType+" "+data)
			}
		}
	}
	for _, b := range blocks {
		switch b.Kind {
		case dialect.BlockUser, dialect.BlockSummary:
			out = append(out, "user")
			content(b.Text, b.Content)
		case dialect.BlockAnswer:
			out = append(out, fmt.Sprintf("assistant %s %s %s", b.Author.Family, b.Author.Model, b.Author.Reasoning))
			for _, p := range b.Parts {
				switch p.Kind {
				case dialect.AnswerText:
					if len(p.Text)+len(p.Opaque) > 0 {
						out = append(out, " text "+string(p.Text)+string(p.Opaque))
					}
				case dialect.AnswerReasoning:
					out = append(out, " thinking "+string(p.Text)+string(p.Opaque))
				case dialect.AnswerToolCall:
					out = append(out, fmt.Sprintf(" call %s %s %s", p.CallID, p.Tool, sorted(p.Arguments)))
				}
			}
		case dialect.BlockResults:
			for _, r := range b.Results {
				out = append(out, fmt.Sprintf("result %s %s %v", r.CallID, r.Tool, r.Failed))
				content(r.Body, r.Content)
			}
		case dialect.BlockSystem:
			out = append(out, "system")
			content(b.Text, nil)
			var lines []string
			for _, s := range b.System.Sections {
				value := string(s.Text)
				if s.Removed {
					value = "<nil>"
				}
				lines = append(lines, fmt.Sprintf(" section %s %s", s.Name, value))
			}
			slices.Sort(lines)
			out = append(out, lines...)
			for _, tool := range b.System.ToolsAdded {
				out = append(out, fmt.Sprintf(" tool %s %s %s", tool.Name, tool.Description, sorted(tool.Schema)))
			}
			for _, name := range b.System.ToolsRemoved {
				out = append(out, " no tool "+name)
			}
		default:
			t.Errorf("a session gives no block of kind %d", b.Kind)
		}
	}
	return out
}

// chain makes a session of message entries, each the child of the one before. Their ids are m1,
// m2 and so on.
func chain(t *testing.T, messages ...string) []Entry {
	t.Helper()
	var file strings.Builder
	file.WriteString(testHeader)
	parent := "null"
	for i, m := range messages {
		fmt.Fprintf(&file, `{"type":"message","id":"m%d","parentId":%s,"message":%s}`+"\n", i+1, parent, m)
		parent = fmt.Sprintf(`"m%d"`, i+1)
	}
	_, es := parse(t, file.String())
	return es
}

// project projects entries that must be readable, from their active leaf.
func project(t *testing.T, es []Entry) []dialect.Block {
	t.Helper()
	blocks, err := Project(es, "")
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	return blocks
}

// TestFailedTurnIsNotProjected: an answer that broke or was stopped never reaches a model
// again, and neither do the results of its calls. The turn after it is not touched.
func TestFailedTurnIsNotProjected(t *testing.T) {
	for _, stop := range []string{"error", "aborted"} {
		es := chain(t,
			`{"role":"user","content":"go"}`,
			`{"role":"assistant","content":[{"type":"text","text":"ha"},{"type":"toolCall","id":"c1","name":"read","arguments":{}}],"api":"openai-completions","model":"m","stopReason":"`+stop+`"}`,
			`{"role":"toolResult","toolCallId":"c1","toolName":"read","content":[{"type":"text","text":"lost"}],"isError":true}`,
			`{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"read","arguments":{}}],"api":"openai-completions","model":"m","stopReason":"toolUse"}`,
			`{"role":"toolResult","toolCallId":"c1","toolName":"read","content":[{"type":"text","text":"kept"}],"isError":false}`)
		want := []string{"user", " text go", "assistant openai_chat m ", " call c1 read {}", "result c1 read false", " text kept"}
		if got := sayBlocks(t, project(t, es)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %q, want %q", stop, got, want)
		}
	}
}

// TestResultsOfOneAnswerAreOneBlock: the results of parallel calls stand together, and never
// with the results of another answer.
func TestResultsOfOneAnswerAreOneBlock(t *testing.T) {
	answer := func(stop string, ids ...string) string {
		var calls []string
		for _, id := range ids {
			calls = append(calls, `{"type":"toolCall","id":"`+id+`","name":"ls","arguments":{}}`)
		}
		return `{"role":"assistant","content":[` + strings.Join(calls, ",") + `],"stopReason":"` + stop + `"}`
	}
	result := func(id string) string {
		return `{"role":"toolResult","toolCallId":"` + id + `","toolName":"ls","content":[],"isError":false}`
	}
	blocks := project(t, chain(t,
		answer("toolUse", "a", "b"), result("a"), result("b"),
		answer("toolUse", "c"), result("c"),
		answer("error"), result("d")))
	var got []string
	for _, b := range blocks {
		if b.Kind != dialect.BlockResults {
			continue
		}
		var ids []string
		for _, r := range b.Results {
			ids = append(ids, r.CallID)
		}
		got = append(got, strings.Join(ids, "+"))
	}
	if want := []string{"a+b", "c", "d"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the blocks of results are %q, want %q", got, want)
	}
}

// TestProviderBytesAreOpaque: a signature and the arguments of a call come out as they went in.
func TestProviderBytesAreOpaque(t *testing.T) {
	blocks := project(t, chain(t, `{"role":"assistant","api":"openai-responses","model":"m","thinkingLevel":"high","content":[`+
		`{"type":"thinking","thinking":"","thinkingSignature":"{\"id\":\"rs_1\",\"x\":1.0}","redacted":true},`+
		`{"type":"text","text":"t","textSignature":"sig=="},`+
		`{"type":"toolCall","id":"c|1","name":"n","namespace":"ns","arguments":{ "b":1.0, "a":"\u00e9" },"thoughtSignature":"th"},`+
		`{"type":"toolCall","id":"c2","name":"n","arguments":{},"argumentsError":"no object"}]}`))
	want := []dialect.Block{{
		Kind:   dialect.BlockAnswer,
		Author: dialect.Author{Family: "openai-responses", Model: "m", Reasoning: "high"},
		Parts: []dialect.AnswerPart{
			{Kind: dialect.AnswerReasoning, Text: []byte{}, Opaque: []byte(`{"id":"rs_1","x":1.0}`), Redacted: true},
			{Kind: dialect.AnswerText, Text: []byte("t"), Opaque: []byte("sig==")},
			{Kind: dialect.AnswerToolCall, CallID: "c|1", Tool: "n", Namespace: "ns",
				Arguments: []byte(`{ "b":1.0, "a":"\u00e9" }`), Opaque: []byte("th")},
			{Kind: dialect.AnswerToolCall, CallID: "c2", Tool: "n", Arguments: []byte(`{}`), ArgumentsError: "no object"},
		},
	}}
	if !reflect.DeepEqual(blocks, want) {
		t.Errorf("got %+v, want %+v", blocks, want)
	}
}

// TestContentParts: one text is the text of a block, and several keep their borders.
func TestContentParts(t *testing.T) {
	blocks := project(t, chain(t,
		`{"role":"user","content":[{"type":"text","text":"one"}]}`,
		`{"role":"user","content":[{"type":"text","text":"one"},{"type":"text","text":"two"}]}`))
	want := []dialect.Block{
		{Kind: dialect.BlockUser, Text: []byte("one")},
		{Kind: dialect.BlockUser, Content: []dialect.ContentPart{
			{Kind: dialect.ContentText, Text: []byte("one")},
			{Kind: dialect.ContentText, Text: []byte("two")},
		}},
	}
	if !reflect.DeepEqual(blocks, want) {
		t.Errorf("got %+v, want %+v", blocks, want)
	}
}

// TestSystemChange: sections keep the order of the file, a removed one is marked, and a tool
// that the provider must hold the model to says so.
func TestSystemChange(t *testing.T) {
	blocks := project(t, chain(t, `{"role":"system","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}],`+
		`"sections":{"z":"1","a":null,"m":"2","z":"3"},`+
		`"toolsAdded":[{"name":"t","description":"d","parameters":{"type":"object"},"constrainedSampling":{"type":"json_schema","strict":"require"}},{"name":"u","description":"","parameters":{},"constrainedSampling":false}],`+
		`"toolsRemoved":[{"name":"v"}]}`))
	want := []dialect.Block{{
		Kind: dialect.BlockSystem,
		Text: []byte("a\nb"),
		System: dialect.SystemChange{
			Sections: []dialect.PromptSection{{Name: "z", Text: []byte("3")}, {Name: "a", Removed: true}, {Name: "m", Text: []byte("2")}},
			ToolsAdded: []dialect.ToolDef{
				{Name: "t", Description: "d", Schema: []byte(`{"type":"object"}`), Strict: true},
				{Name: "u", Schema: []byte(`{}`)},
			},
			ToolsRemoved: []string{"v"},
		},
	}}
	if !reflect.DeepEqual(blocks, want) {
		t.Errorf("got %+v, want %+v", blocks, want)
	}
}

// TestProjectLeavesEntriesAlone: a projection changes no byte of the session, so it can be
// written back afterwards.
func TestProjectLeavesEntriesAlone(t *testing.T) {
	for _, name := range []string{"v3-system-messages", "v3-context-edits", "v3-custom-messages", "v3-compaction-system-message"} {
		file := string(readFile(t, corpus, name, "opened.jsonl"))
		h, es := parse(t, file)
		blocks := project(t, es)
		for i := range blocks { // the first append of a caller must not reach into the file
			blocks[i].Text = append(blocks[i].Text, "more"...)
		}
		if written(t, h, es) != file {
			t.Errorf("%s: the session changed", name)
		}
	}
}

// TestProjectRefuses: a tree that has no root ends with an error and not with a loop, an image
// that is none is not sent to a model, and an entry that a caller made of broken text is an error
// and not a crash.
func TestProjectRefuses(t *testing.T) {
	_, circle := parse(t, testHeader+
		`{"type":"message","id":"a","parentId":"b","message":{"role":"user","content":"1"}}`+"\n"+
		`{"type":"message","id":"b","parentId":"a","message":{"role":"user","content":"2"}}`+"\n")
	image := chain(t, `{"role":"user","content":[{"type":"image","data":"*","mimeType":"image/png"}]}`)
	for name, es := range map[string][]Entry{
		"circle":      circle,
		"image":       image,
		"half a line": {{Type: "message", ID: "a", Raw: []byte(`{"message":`)}},
		"no object":   {{Type: "message", ID: "a", Raw: []byte(`["message"]`)}},
		"no text":     {{Type: "message", ID: "a"}},
	} {
		if _, err := Project(es, ""); !errors.Is(err, ErrBadSession) {
			t.Errorf("%s: got %v, want ErrBadSession", name, err)
		}
	}
}

// TestTexts compares the texts of this package with the files that fix them.
func TestTexts(t *testing.T) {
	const texts = "../conformance/texts"
	for name, got := range map[string]string{
		"compaction/summary_prefix.txt":        summaryPrefix,
		"compaction/summary_suffix.txt":        summarySuffix,
		"compaction/branch_summary_prefix.txt": branchSummaryPrefix,
		"compaction/branch_summary_suffix.txt": branchSummarySuffix,
		"session/bash_ran.txt":                 bashRanBefore + "{{command}}" + bashRanAfter,
		"session/bash_output.txt":              bashOutputBefore + "{{output}}" + bashOutputAfter,
		"session/bash_no_output.txt":           bashNoOutput,
		"session/bash_cancelled.txt":           bashCancelled,
		"session/bash_exit_code.txt":           bashExitCodeBefore + "{{exit_code}}",
		"session/bash_truncated.txt":           bashTruncatedBefore + "{{full_output_path}}" + bashTruncatedAfter,
	} {
		if want := string(readFile(t, texts, name)); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}
