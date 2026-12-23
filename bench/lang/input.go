package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openaichat"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
)

// The events of the recorded answer, by what they carry. With the five single ones (the
// role, the start of the call, the reason to stop, the usage, the end) they are 500.
const (
	reasoningEvents = 120
	textEvents      = 250
	argumentEvents  = 125
	streamEvents    = reasoningEvents + textEvents + argumentEvents + 5
)

// The other sizes of the input, in bytes.
const (
	bodyBytes   = 6 << 10 // the plain journal body
	resultBytes = 6 << 10 // the text of a tool result
	orderBytes  = 1 << 10
	sharedBytes = 6 << 10 // the system text that all organizations share
	agentBytes  = 2 << 10 // the system text of one agent
	toolCount   = 8
	toolBytes   = 300 // the description of a tool
)

// The files of an input folder, in the order in which its hash takes them. They hold
// finished bytes: the twin encodes nothing.
const (
	streamFile  = "stream.sse"      // the recorded answer
	toolsFile   = "prefix-tools"    // the section "tools" of the prefix
	startFile   = "prefix-messages" // the start of the section "messages"
	orderFile   = "piece-order"     // the first piece of every run
	answerFile  = "piece-answer"    // the piece of an answer
	resultsFile = "piece-results"   // the piece of its tool results
	bodyFile    = "journal-body"    // the plain body of a journal entry
	filesInAll  = 7
)

// The names in the recorded answer.
const (
	reasoningField = "reasoning_content" // the field that carries reasoning
	callID         = "call_1"
	callTool       = "write"
	callPath       = "notes/the-river.txt"
)

// inputFiles returns the names of the files in their order.
func inputFiles() [filesInAll]string {
	return [...]string{streamFile, toolsFile, startFile, orderFile, answerFile, resultsFile, bodyFile}
}

// input is the recorded input of both programs.
type input struct {
	events [][]byte // the stream, one chunk for each event
	prefix dialect.Prefix
	// The pieces of a run: one order, then answers and results in turn.
	order, answer, results []byte
	body                   []byte
	hash                   string // SHA-256 over the files
}

// readInput reads a folder that writeInput wrote.
func readInput(dir string) (*input, error) {
	var files [filesInAll][]byte
	hash := sha256.New()
	for i, name := range inputFiles() {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		files[i] = data
		hash.Write(binary.LittleEndian.AppendUint64(nil, uint64(len(data))))
		hash.Write(data)
	}
	stream, tools, start := files[0], files[1], files[2]
	in := &input{
		prefix: dialect.Prefix{
			Family:  dialect.OpenAIChat,
			Bytes:   append(tools[:len(tools):len(tools)], start...),
			Mark:    -1,
			Offsets: []int{0, len(tools)},
		},
		order:   files[3],
		answer:  files[4],
		results: files[5],
		body:    files[6],
		hash:    hex.EncodeToString(hash.Sum(nil)),
	}
	for len(stream) > 0 {
		n := bytes.Index(stream, []byte("\n\n"))
		if n < 0 {
			return nil, fmt.Errorf("%s ends inside an event", streamFile)
		}
		in.events = append(in.events, stream[:n+2:n+2])
		stream = stream[n+2:]
	}
	if len(in.events) != streamEvents || len(in.body) != bodyBytes {
		return nil, fmt.Errorf("the input has %d events and a body of %d bytes, not %d and %d",
			len(in.events), len(in.body), streamEvents, bodyBytes)
	}
	return in, nil
}

// record is the catalogue record of the model: a server of one's own that takes no cache
// marks and sends its reasoning in a field of its own.
func record() dialect.ModelRecord {
	return dialect.ModelRecord{
		Family:   dialect.OpenAIChat,
		Model:    "model-1",
		Switches: dialect.Switches{ReasoningField: reasoningField, NoDeveloperRole: true},
	}
}

// writeInput makes the input and writes it into dir. All text is invented: words in a
// random order that is the same in every run of the program. The chunks of the stream
// have the form of conformance/dialect/streams/openai-thinking-text-tool.json, and the
// pieces, the prefix and the body come from the encoders of the engine.
func writeInput(dir string) error {
	random := rand.New(rand.NewPCG(35, 22))
	said := saying{
		reasoning: prose(random, 5*reasoningEvents),
		text:      prose(random, 5*textEvents),
	}
	said.arguments = `{"path":` + quote(callPath) + `,"content":` + quote(prose(random, 5*argumentEvents)) + `}`

	var family openaichat.Family
	parts := dialect.StableParts{
		Parts: []dialect.StablePart{
			{Kind: dialect.StableRules, Text: []byte(prose(random, sharedBytes))},
			{Kind: dialect.StableAgent, Text: []byte(prose(random, agentBytes))},
		},
		Shared: 1,
	}
	tools := make([]dialect.ToolDef, toolCount)
	for i := range tools {
		tools[i] = dialect.ToolDef{
			Name:        fmt.Sprintf("tool_%d", i+1),
			Description: prose(random, toolBytes),
			Schema: []byte(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},` +
				`"required":["path"]}`),
		}
	}
	prefix, err := family.EncodePrefix(parts, tools, record())
	if err != nil {
		return err
	}
	if len(prefix.Offsets) != 2 || prefix.MovingMark {
		return fmt.Errorf("the prefix has %d sections and moving marks: %t", len(prefix.Offsets), prefix.MovingMark)
	}

	order, err := family.EncodePiece(dialect.Block{Kind: dialect.BlockOrder, Text: []byte(prose(random, orderBytes))})
	if err != nil {
		return err
	}
	answer, err := family.EncodePiece(dialect.Block{Kind: dialect.BlockAnswer, Parts: []dialect.AnswerPart{
		{Kind: dialect.AnswerReasoning, Text: []byte(said.reasoning), Opaque: []byte(reasoningField)},
		{Kind: dialect.AnswerText, Text: []byte(said.text)},
		{Kind: dialect.AnswerToolCall, CallID: callID, Tool: callTool, Arguments: []byte(said.arguments)},
	}})
	if err != nil {
		return err
	}
	results, err := family.EncodePiece(dialect.Block{Kind: dialect.BlockResults, Results: []dialect.CallResult{
		{CallID: callID, Tool: callTool, Body: []byte(prose(random, resultBytes))},
	}})
	if err != nil {
		return err
	}
	body, err := makeBody(said, prose(random, bodyBytes))
	if err != nil {
		return err
	}

	files := [filesInAll][]byte{
		said.stream(), prefix.Bytes[:prefix.Offsets[1]], prefix.Bytes[prefix.Offsets[1]:], order, answer, results, body,
	}
	for i, name := range inputFiles() {
		if err := os.WriteFile(filepath.Join(dir, name), files[i], 0o600); err != nil {
			return err
		}
	}
	return nil
}

// saying is what the model says in the recorded answer.
type saying struct{ reasoning, text, arguments string }

// stream returns the answer as the server-sent events of the format.
func (s saying) stream() []byte {
	var out []byte
	chunk := func(choices, more string) {
		out = append(out, `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1763600000,`+
			`"model":"model-1","choices":`+choices+more+"}\n\n"...)
	}
	delta := func(members, reason string) {
		chunk(`[{"index":0,"delta":{`+members+`},"finish_reason":`+reason+`}]`, "")
	}
	delta(`"role":"assistant","content":""`, "null")
	for _, piece := range cut(s.reasoning, reasoningEvents) {
		delta(`"`+reasoningField+`":`+quote(piece), "null")
	}
	for _, piece := range cut(s.text, textEvents) {
		delta(`"content":`+quote(piece), "null")
	}
	delta(`"tool_calls":[{"index":0,"id":"`+callID+`","type":"function","function":{"name":"`+callTool+`","arguments":""}}]`,
		"null")
	for _, piece := range cut(s.arguments, argumentEvents) {
		delta(`"tool_calls":[{"index":0,"function":{"arguments":`+quote(piece)+`}}]`, "null")
	}
	delta("", `"tool_calls"`)
	chunk("[]", `,"usage":{"prompt_tokens":52216,"prompt_tokens_details":{"cached_tokens":49152},"completion_tokens":495,`+
		`"completion_tokens_details":{"reasoning_tokens":120},"total_tokens":52711}`)
	return append(out, "data: [DONE]\n\n"...)
}

// makeBody returns the body of the journal entry of an answer, filled up with text to
// exactly bodyBytes.
func makeBody(said saying, fill string) ([]byte, error) {
	for size := len(fill); size > 0; {
		body, err := journal.EncodeBody(journal.KindAnswer, &journalv1.Answer{
			Turn:         7,
			CallId:       bytes.Repeat([]byte{1}, 16),
			ConnectionId: bytes.Repeat([]byte{2}, 16),
			Model:        "model-1",
			Family:       dialect.OpenAIChat,
			StopReason:   uint32(dialect.StopToolCalls),
			Usage:        &journalv1.Usage{Input: 3064, CachedInput: 49152, Output: 495, Reasoning: 120},
			Parts: []*journalv1.AnswerPart{
				{Part: &journalv1.AnswerPart_Reasoning{Reasoning: &journalv1.Reasoning{
					Text: []byte(said.reasoning), Opaque: []byte(reasoningField),
				}}},
				{Part: &journalv1.AnswerPart_Text{Text: []byte(said.text)}},
				{Part: &journalv1.AnswerPart_ToolCall{ToolCall: &journalv1.ToolCall{
					Number: 1, ProviderId: callID, Tool: callTool, Arguments: []byte(said.arguments),
				}}},
				{Part: &journalv1.AnswerPart_Text{Text: []byte(fill[:size])}},
			},
		})
		if err != nil {
			return nil, err
		}
		if len(body) == bodyBytes {
			return body, nil
		}
		size -= len(body) - bodyBytes
		if size > len(fill) {
			break
		}
	}
	return nil, fmt.Errorf("no text makes a journal body of %d bytes", bodyBytes)
}

// quote returns text as a JSON string.
func quote(text string) string { return string(dialect.AppendJSONString(nil, text)) }

// cut cuts text into n pieces of about the same length, never inside a character.
func cut(text string, n int) []string {
	pieces := make([]string, 0, n)
	for left := n; left > 0; left-- {
		end := len(text) / left
		for end < len(text) && !utf8.RuneStart(text[end]) {
			end++
		}
		pieces = append(pieces, text[:end])
		text = text[end:]
	}
	return pieces
}

// prose returns n bytes of invented text. Some words need an escape in JSON, and some
// have characters of two and three bytes.
func prose(random *rand.Rand, n int) string {
	words := [...]string{
		"river", "stone", "a", "the", "under", "window", "seven", "lamp", "walks", "slowly", "green", "paper", "and",
		"winter", "of", "bridge", "listens", "to", "copper", "north", "field", "with", "small", "engine", "turns",
		"before", "morning", "is", "blue", "harbour", "keeps", "count", "every", "letter", "in", "order", "wooden",
		"clock", "from", "valley", "opens", "quiet", "music", "for", "eleven", "travellers", "silver", "rain",
		`"quoted"`, `back\slash`, "çay", "naïve", "日本語", "x = 41;", "path/to/file.txt", "#42", "[ok]", "{}",
	}
	text := make([]byte, 0, n+32)
	for len(text) < n {
		text = append(text, words[random.IntN(len(words))]...)
		switch random.IntN(16) {
		case 0:
			text = append(text, ".\n"...)
		case 1:
			text = append(text, ", "...)
		default:
			text = append(text, ' ')
		}
	}
	end := n
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	text = text[:end]
	for len(text) < n {
		text = append(text, '.')
	}
	return string(text)
}
