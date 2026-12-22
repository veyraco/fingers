package policy

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/port"
)

// loadVectors reads the vectors of one file of conformance/context.
func loadVectors[T any](t *testing.T, name string) []T {
	t.Helper()
	data, err := os.ReadFile("../../../conformance/context/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var file struct{ Vectors []T }
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(file.Vectors) == 0 {
		t.Fatalf("%s holds no vector", name)
	}
	return file.Vectors
}

// corpusText is a text of the corpus, written out or as {"$text": [...]}.
type corpusText string

func (t *corpusText) UnmarshalJSON(data []byte) error {
	if data[0] != '{' {
		return json.Unmarshal(data, (*string)(t))
	}
	var long struct {
		Parts []json.RawMessage `json:"$text"`
	}
	if err := json.Unmarshal(data, &long); err != nil {
		return err
	}
	var b strings.Builder
	for _, raw := range long.Parts {
		if raw[0] == '"' {
			var s string
			if err := json.Unmarshal(raw, &s); err != nil {
				return err
			}
			b.WriteString(s)
			continue
		}
		var part struct {
			Repeat          string
			Times, From, To int
			Count           string
		}
		if err := json.Unmarshal(raw, &part); err != nil {
			return err
		}
		if part.Repeat == "" && part.Count == "" {
			return fmt.Errorf("unknown part of a text: %s", raw)
		}
		b.WriteString(strings.Repeat(part.Repeat, part.Times))
		for n := part.From; part.Count != "" && n <= part.To; n++ {
			b.WriteString(strings.ReplaceAll(part.Count, "{n}", strconv.Itoa(n)))
		}
	}
	*t = corpusText(b.String())
	return nil
}

// corpusContent is the content of a message: one text, or parts.
type corpusContent struct {
	Text  corpusText
	Parts []corpusPart
}

type corpusPart struct {
	Type, Name     string
	Text, Thinking corpusText
	Arguments      json.RawMessage
}

func (c *corpusContent) UnmarshalJSON(data []byte) error {
	if data[0] == '[' {
		return json.Unmarshal(data, &c.Parts)
	}
	return json.Unmarshal(data, &c.Text)
}

// content returns the text and the parts as a block holds them.
func (c *corpusContent) content() (text []byte, parts []dialect.ContentPart) {
	for _, p := range c.Parts {
		if p.Type == "image" {
			parts = append(parts, dialect.ContentPart{Kind: dialect.ContentImage})
		} else {
			parts = append(parts, dialect.ContentPart{Kind: dialect.ContentText, Text: []byte(p.Text)})
		}
	}
	return []byte(c.Text), parts
}

// corpusMessage is a message of an old session.
type corpusMessage struct {
	Role       string
	Content    corpusContent
	Sections   map[string]*string
	ToolsAdded []struct {
		Name, Description string
		Parameters        json.RawMessage
	}
	StopReason         string
	Usage              struct{ Input, Output, CacheRead, CacheWrite uint64 }
	ToolName           string
	IsError            bool
	Command, Output    corpusText
	ExitCode           int
	Truncated          bool
	FullOutputPath     string
	ExcludeFromContext bool
	Summary            corpusText
}

// corpusPiece is a message as the run knows it.
type corpusPiece struct {
	block dialect.Block
	info  compact.PieceInfo
}

// piece turns a message into a block and the facts about it. The old code counts a command of a
// person and a summary without the text around them; a run has no such messages, so their
// tokens are counted here.
func (m *corpusMessage) piece(t *testing.T) corpusPiece {
	t.Helper()
	var b dialect.Block
	counted := ""
	switch m.Role {
	case "user", "custom":
		b.Kind = dialect.BlockUser
		b.Text, b.Content = m.Content.content()
	case "assistant":
		b.Kind = dialect.BlockAnswer
		for _, p := range m.Content.Parts {
			switch p.Type {
			case "text":
				b.Parts = append(b.Parts, dialect.AnswerPart{Kind: dialect.AnswerText, Text: []byte(p.Text)})
			case "thinking":
				b.Parts = append(b.Parts, dialect.AnswerPart{Kind: dialect.AnswerReasoning, Text: []byte(p.Thinking)})
			case "toolCall":
				b.Parts = append(b.Parts, dialect.AnswerPart{Kind: dialect.AnswerToolCall, Tool: p.Name, Arguments: p.Arguments})
			}
		}
	case "toolResult":
		b.Kind = dialect.BlockResults
		r := dialect.CallResult{Tool: m.ToolName, Failed: m.IsError}
		r.Body, r.Content = m.Content.content()
		b.Results = []dialect.CallResult{r}
	case "system":
		b.Kind = dialect.BlockSystem
		b.Text = []byte(m.Content.Text)
		for name, text := range m.Sections {
			s := dialect.PromptSection{Name: name, Removed: text == nil}
			if text != nil {
				s.Text = []byte(*text)
			}
			b.System.Sections = append(b.System.Sections, s)
		}
		for _, tool := range m.ToolsAdded {
			b.System.ToolsAdded = append(b.System.ToolsAdded,
				dialect.ToolDef{Name: tool.Name, Description: tool.Description, Schema: tool.Parameters})
		}
	case "bashExecution":
		b.Kind = dialect.BlockUser
		text := "Ran `" + string(m.Command) + "`\n```\n" + string(m.Output) + "\n```"
		if m.ExitCode != 0 {
			text += "\n\nCommand exited with code " + strconv.Itoa(m.ExitCode)
		}
		if m.Truncated {
			text += "\n\n[Output truncated. Full output: " + m.FullOutputPath + "]"
		}
		b.Text = []byte(text)
		counted = string(m.Command + m.Output)
	case "branchSummary":
		b.Kind = dialect.BlockUser
		b.Text = []byte("The following is a summary of a branch that this conversation came back from:\n\n<summary>\n" +
			string(m.Summary) + "</summary>")
		counted = string(m.Summary)
	case "compactionSummary":
		b.Kind = dialect.BlockSummary
		b.Text = []byte(m.Summary)
	default:
		t.Fatalf("unknown role %q", m.Role)
	}
	tokens := EstimateBlock(utf16Counter{}, "", &b, corpusImageTokens)
	if counted != "" {
		tokens = Estimate(utf16Counter{}, "", []byte(counted))
	}
	return corpusPiece{b, compact.PieceInfo{Kind: b.Kind, Tokens: tokens, ToolResult: b.Kind == dialect.BlockResults}}
}

// usage returns the usage of an answer that counts.
func (m *corpusMessage) usage() (port.Usage, bool) {
	u := port.Usage{Input: m.Usage.Input, CachedInput: m.Usage.CacheRead, CacheWrite: m.Usage.CacheWrite, Output: m.Usage.Output}
	return u, m.Role == "assistant" && m.StopReason != "error" && m.StopReason != "aborted"
}

// corpusEntry is an entry of an old session.
type corpusEntry struct {
	Type, ID         string
	Message          corpusMessage
	Content          corpusContent // custom_message
	Summary          corpusText    // branch_summary, compaction
	FirstKeptEntryID string
	Details          *struct{ ReadFiles, ModifiedFiles []string }
	FromHook         bool
	TargetID         string
	Replacement      *struct{ Content corpusContent }
}

// message returns the message the entry shows the model, or false when it shows none.
func (e *corpusEntry) message() (corpusMessage, bool) {
	switch e.Type {
	case "message":
		return e.Message, !e.Message.ExcludeFromContext
	case "custom_message":
		return corpusMessage{Role: "custom", Content: e.Content}, true
	case "branch_summary":
		return corpusMessage{Role: "branchSummary", Summary: e.Summary}, true
	case "compaction":
		return corpusMessage{Role: "compactionSummary", Summary: e.Summary}, true
	}
	return corpusMessage{}, false
}

// transcript is what the model sees of a session, as a run holds it.
type transcript struct {
	ids      []string // the entry of each piece
	blocks   []dialect.Block
	pieces   []compact.PieceInfo
	previous string // the summary of the last compaction
	files    Files  // and its files
}

// projected returns the transcript of the entries, with edits and compactions applied. Package
// session does this for real sessions; engine code may not import it, and its tests cover it.
func projected(t *testing.T, entries []corpusEntry) transcript {
	t.Helper()
	var out transcript
	edits := make(map[string]*corpusEntry)
	last := -1
	for i := range entries {
		switch entries[i].Type {
		case "context_edit":
			edits[entries[i].TargetID] = &entries[i]
		case "compaction":
			last = i
		}
	}
	shown := entries
	if last >= 0 {
		c := entries[last]
		out.previous = string(c.Summary)
		if c.Details != nil && !c.FromHook {
			out.files = Files{Read: c.Details.ReadFiles, Modified: c.Details.ModifiedFiles}
		}
		shown = []corpusEntry{c}
		for i := range entries[:last] {
			if entries[i].ID == c.FirstKeptEntryID {
				shown = append(shown, entries[i:last]...)
			}
		}
		shown = append(shown, entries[last+1:]...)
	}
	for i := range shown {
		m, ok := shown[i].message()
		if edit := edits[shown[i].ID]; edit != nil {
			if edit.Replacement == nil {
				ok = false
			} else {
				m.Content = edit.Replacement.Content
			}
		}
		if !ok || shown[i].Type == "compaction" && i > 0 {
			continue
		}
		p := m.piece(t)
		p.info.Index = len(out.pieces)
		out.ids = append(out.ids, shown[i].ID)
		out.blocks = append(out.blocks, p.block)
		out.pieces = append(out.pieces, p.info)
	}
	return out
}

// corpusImageTokens is what the old code counts for an image: 4,800 characters.
const corpusImageTokens = 1200

// utf16Counter counts as the old code did, a token for every four UTF-16 code units (GR608,
// DV-19): with it the structure of an estimate can be compared with the corpus.
type utf16Counter struct{}

func (utf16Counter) Count(_ string, text []byte) int {
	return (len(utf16.Encode([]rune(string(text)))) + 3) / 4
}
