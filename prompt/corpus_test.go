package prompt

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"weak"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
	"github.com/veyraco/fingers/dialect/openaichat"
)

// corpusMessage is a message of a conversation in conformance/dialect. Its README has the form.
type corpusMessage struct {
	Role, From, StopReason, Effort string
	ToolCallID, ToolName           string
	IsError                        bool
	Content                        json.RawMessage // a text, or parts
	Sections                       map[string]*string
	ToolsAdded                     []struct {
		Name, Description string
		Parameters        json.RawMessage
	}
	ToolsRemoved []struct{ Name string }
}

type corpusPart struct {
	Type, Text, Thinking, ID, Name, MimeType string
	Data                                     []byte
	Signature                                map[string]string
	Redacted                                 bool
	Arguments                                json.RawMessage
}

// conversations returns every conversation of the corpus as a model would have it in its transcript, by name.
func conversations(t *testing.T, m dialect.ModelRecord) map[string][]dialect.Block {
	t.Helper()
	files, err := filepath.Glob("../conformance/dialect/requests/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no conversations: %v", err)
	}
	out := map[string][]dialect.Block{}
	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		var file struct {
			Conversation struct{ Messages []corpusMessage }
		}
		if err := json.Unmarshal(raw, &file); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var blocks []dialect.Block
		for _, msg := range file.Conversation.Messages {
			if msg.StopReason != "error" && msg.StopReason != "aborted" { // the engine throws a failed answer away
				blocks = append(blocks, blockOf(t, msg, m))
			}
		}
		out[filepath.Base(name)] = blocks
	}
	return out
}

func blockOf(t *testing.T, msg corpusMessage, m dialect.ModelRecord) dialect.Block {
	t.Helper()
	var parts []corpusPart
	var text string
	if json.Unmarshal(msg.Content, &text) == nil {
		parts = []corpusPart{{Type: "text", Text: text}}
	} else if err := json.Unmarshal(msg.Content, &parts); err != nil {
		t.Fatal(err)
	}
	b := dialect.Block{Kind: dialect.BlockUser}
	for _, p := range parts {
		switch p.Type {
		case "text":
			b.Content = append(b.Content, dialect.ContentPart{Kind: dialect.ContentText, Text: []byte(p.Text)})
			b.Parts = append(b.Parts, dialect.AnswerPart{Kind: dialect.AnswerText, Text: []byte(p.Text)})
			b.Text = append(b.Text, p.Text...)
		case "image":
			b.Content = append(b.Content, dialect.ContentPart{Kind: dialect.ContentImage, Image: dialect.ImageRef{
				MediaType: p.MimeType, Size: uint64(len(p.Data)), Data: p.Data,
			}})
		case "thinking":
			b.Parts = append(b.Parts, dialect.AnswerPart{
				Kind: dialect.AnswerReasoning, Text: []byte(p.Thinking), Opaque: []byte(p.Signature[m.Family]), Redacted: p.Redacted,
			})
		case "toolCall":
			b.Parts = append(b.Parts, dialect.AnswerPart{
				Kind: dialect.AnswerToolCall, CallID: p.ID, Tool: p.Name, Arguments: p.Arguments,
			})
		default:
			t.Fatalf("a message has a part %q", p.Type)
		}
	}
	switch msg.Role {
	case "user":
		return dialect.Block{Kind: dialect.BlockUser, Content: b.Content}
	case "assistant":
		author := dialect.Author{Family: m.Family, Model: m.Model, Reasoning: msg.Effort}
		if msg.From != "" {
			author.Model = msg.From
		}
		return dialect.Block{Kind: dialect.BlockAnswer, Author: author, Parts: b.Parts}
	case "toolResult":
		return dialect.Block{Kind: dialect.BlockResults, Results: []dialect.CallResult{
			{CallID: msg.ToolCallID, Tool: msg.ToolName, Content: b.Content, Failed: msg.IsError},
		}}
	case "system":
		change := dialect.SystemChange{}
		for _, name := range slices.Sorted(maps.Keys(msg.Sections)) {
			section := dialect.PromptSection{Name: name, Removed: msg.Sections[name] == nil}
			if !section.Removed {
				section.Text = []byte(*msg.Sections[name])
			}
			change.Sections = append(change.Sections, section)
		}
		for _, d := range msg.ToolsAdded {
			change.ToolsAdded = append(change.ToolsAdded, dialect.ToolDef{Name: d.Name, Description: d.Description, Schema: d.Parameters})
		}
		for _, d := range msg.ToolsRemoved {
			change.ToolsRemoved = append(change.ToolsRemoved, d.Name)
		}
		return dialect.Block{Kind: dialect.BlockSystem, Text: b.Text, System: change}
	}
	t.Fatalf("a message has the role %q", msg.Role)
	return dialect.Block{}
}

// FX-22-3: Pieces drops the blocks that are encoded, and no request shows it. Each conversation is added block by block, and
// then all of them one after the other as one long transcript. Whenever no call waits, the bytes are those of Reset with all
// blocks so far, which encodes the whole transcript at once.
func TestBlockByBlockGivesTheBytesOfTheWhole(t *testing.T) {
	both := dialect.Switches{SystemInMessages: true, ToolsInMessages: true} // openai_chat has no change of tools there
	for name, model := range map[string]dialect.ModelRecord{
		"anthropic with everything": {Family: dialect.AnthropicMessages, Images: true, CacheMarks: true, Switches: both},
		"anthropic, plain":          {Family: dialect.AnthropicMessages},
		"openai with everything":    {Family: dialect.OpenAIChat, Images: true, Switches: dialect.Switches{SystemInMessages: true}},
		"openai, plain":             {Family: dialect.OpenAIChat},
	} {
		t.Run(name, func(t *testing.T) {
			model.Model = "the model"
			family := map[string]dialect.Family{
				dialect.AnthropicMessages: anthropic.Family{}, dialect.OpenAIChat: openaichat.Family{},
			}[model.Family]
			prefix := &Prefix{Family: family, model: model}
			all := conversations(t, model)
			var long []dialect.Block
			for _, conversation := range slices.Sorted(maps.Keys(all)) {
				equalToTheWhole(t, conversation, prefix, all[conversation])
				long = append(long, all[conversation]...)
			}
			// An answer that holds nothing for this model is left out of the request.
			long = append(long, dialect.Block{
				Kind: dialect.BlockAnswer, Author: dialect.Author{Family: model.Family, Model: "another"},
				Parts: []dialect.AnswerPart{{Kind: dialect.AnswerReasoning, Text: []byte("thought")}},
			}, say(dialect.BlockSteer, "go on"), say(dialect.BlockNotice, "notice"))
			equalToTheWhole(t, "all of them", prefix, long)
		})
	}
}

func equalToTheWhole(t *testing.T, name string, prefix *Prefix, blocks []dialect.Block) {
	t.Helper()
	added, compared := NewPieces(prefix, []byte("memory core")), 0
	for i, b := range blocks {
		if err := added.Add(b); err != nil {
			t.Errorf("%s: block %d: %v", name, i, err)
			return
		}
		if len(added.Waiting()) > 0 {
			continue
		}
		whole := NewPieces(prefix, []byte("memory core"))
		if err := whole.Reset(blocks[:i+1]); err != nil {
			t.Errorf("%s: Reset with %d blocks: %v", name, i+1, err)
			return
		}
		compared++
		if !slices.EqualFunc(added.log.pieces, whole.log.pieces, bytes.Equal) {
			t.Errorf("%s: after %d blocks the pieces are\n%s\nand those of the whole transcript\n%s", name, i+1,
				bytes.Join(added.log.pieces, []byte("\n")), bytes.Join(whole.log.pieces, []byte("\n")))
			return
		}
		if a, w := pictures(added), pictures(whole); a != w || added.Bytes() != whole.Bytes() {
			t.Errorf("%s: after %d blocks there are %s in %d bytes, want %s in %d", name, i+1, a, added.Bytes(), w, whole.Bytes())
			return
		}
	}
	if compared == 0 && len(blocks) > 0 {
		t.Errorf("%s: nothing was compared", name)
	}
}

func pictures(ps *Pieces) string {
	all, ofResults, size := ps.Pictures()
	return fmt.Sprintf("%d pictures, %d of results, %d bytes", all, ofResults, size)
}

// FX-22-3: a conversation is held once. After 200 turns only the last answer and its results are there as blocks, and nothing
// else keeps an older one in memory.
func TestNoDecodedBlockInFrontOfTheLastAnswer(t *testing.T) {
	const turns, size = 200, 1 << 10
	ps, _ := newRun(t)
	var texts []weak.Pointer[byte] // of the results, the oldest first
	add(t, ps, say(dialect.BlockOrder, "order"))
	for i := range turns {
		id := fmt.Sprintf("c%d", i)
		done := results(id)
		done.Results[0].Body = bytes.Repeat([]byte("r"), size)
		texts = append(texts, weak.Make(&done.Results[0].Body[0]))
		add(t, ps, calls(id), done)
	}
	if n := len(ps.log.blocks); n != 2 || ps.log.blocks[0].Kind != dialect.BlockAnswer ||
		ps.log.blocks[0].Parts[0].CallID != fmt.Sprintf("c%d", turns-1) {
		t.Errorf("%d blocks are held, want the last answer and its results", n)
	}
	runtime.GC()
	held := 0
	for _, text := range texts[:turns-1] {
		if text.Value() != nil {
			held++
		}
	}
	if held > 0 {
		t.Errorf("%d results of older turns are still in memory", held)
	}
	runtime.KeepAlive(ps)
}
