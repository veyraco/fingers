package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/veyraco/fingers/dialect"
)

// ErrBadSession is wrapped by the errors of Project: the entries cannot be a conversation.
var ErrBadSession = errors.New("session: not a readable conversation")

// The names of the request families in session files.
const (
	apiOpenAIChat        = "openai-completions"
	apiAnthropicMessages = "anthropic-messages"
)

// Project returns the conversation that ends at the entry leaf, as neutral blocks. An empty
// leaf means the active one, and so does an id that no entry has, as in the frozen code.
//
// The rules, in the order in which they apply:
//
//   - The conversation is the way from the root to the leaf. An entry whose parent is not in
//     the file is a root. Parents that form a circle are an error, and so is an entry on the
//     way whose Raw is not a JSON object.
//   - The last compaction on the way comes first, with the system text and tools it saved, the
//     order it saved (only one made from a run has it) and its summary. Of what stood before it,
//     only the entries from its first kept one on follow, without their system messages: the
//     compaction holds those. An older compaction among them says nothing.
//   - The last context_edit of an entry replaces its content or takes it out.
//   - A failed or aborted answer is left out, and the results of its calls with it. A model
//     never gets a broken answer again, and the engine never makes a block of one.
//   - Results that follow one answer become one block, in the order of the file.
//
// What a block cannot say is left to dialect.Fit: a call without a result keeps none here.
//
// The blocks share memory with the entries; the caller changes neither. An image comes with its
// bytes, size and hash. A caller that stores the bytes takes them out of the block.
func Project(es []Entry, leaf string) ([]dialect.Block, error) {
	way, err := pathTo(es, leaf)
	if err != nil {
		return nil, err
	}
	for _, e := range way { // the walker over JSON text wants valid text
		if !json.Valid(e.Raw) || !isObject(e.Raw) {
			return nil, fmt.Errorf("%w: entry %q is not a JSON object", ErrBadSession, e.ID)
		}
	}

	compacted, kept := -1, ""
	for i, e := range way {
		if e.Type == typeCompaction {
			compacted = i
		}
	}
	// chosen is what the model gets to see: the compaction, what it kept, what came after.
	chosen := way
	if compacted >= 0 {
		kept = string(unquote(member(way[compacted].Raw, "firstKeptEntryId")))
		from := slices.IndexFunc(way[:compacted], func(e *Entry) bool { return e.ID == kept })
		if from < 0 {
			from = compacted
		}
		chosen = slices.Concat(way[compacted:compacted+1], way[from:compacted], way[compacted+1:])
		compacted -= from // how many of the entries after the first one stood before it
	}

	p := projector{edits: make(map[string][]byte)}
	for _, e := range chosen {
		if e.Type != typeContextEdit {
			continue
		}
		if with := member(e.Raw, "replacement"); with != nil {
			p.edits[string(unquote(member(e.Raw, "targetId")))] = with
		}
	}
	for i, e := range chosen {
		if e.Type == typeCompaction {
			if i == 0 {
				if err := p.compaction(e); err != nil {
					return nil, fmt.Errorf("%w: entry %q: %w", ErrBadSession, e.ID, err)
				}
			}
			continue
		}
		if err := p.entry(e, i <= compacted); err != nil {
			return nil, err
		}
	}
	return p.blocks, nil
}

// pathTo returns the entries from the root to the leaf.
func pathTo(es []Entry, leaf string) ([]*Entry, error) {
	byID := make(map[string]*Entry, len(es))
	var at *Entry
	for i := range es {
		if e := &es[i]; e.inTree() {
			byID[e.ID] = e
			at = e
		}
	}
	if e := byID[leaf]; e != nil && leaf != "" {
		at = e
	}
	var way []*Entry
	for at != nil {
		if len(way) == len(es) {
			return nil, fmt.Errorf("%w: the parents of entry %q form a circle", ErrBadSession, at.ID)
		}
		way = append(way, at)
		if at.ParentID == "" {
			break
		}
		at = byID[at.ParentID]
	}
	slices.Reverse(way)
	return way, nil
}

// projector makes blocks of the chosen entries, in one pass.
type projector struct {
	edits  map[string][]byte // the last replacement for an entry: null, or an object with the content
	blocks []dialect.Block
	// joins says that the last block holds the results of the last answer, so that the next
	// result belongs to it.
	joins bool
	// failed holds the ids of the calls of the last answer when that answer was left out.
	failed map[string]bool
}

// message is a message of a session file, taken apart but not decoded.
type message struct {
	role                        string
	content                     []byte
	sections, added, removed    []byte // system
	api, model, thinking, stop  []byte // assistant
	callID, tool                []byte // toolResult
	isError                     bool   // toolResult
	command, output, exitCode   []byte // bashExecution
	fullOutput                  []byte // bashExecution
	cancelled, truncated, aside bool   // bashExecution
	summary                     []byte // branchSummary, compactionSummary
}

// parseMessage takes a message apart.
func parseMessage(raw []byte) message {
	var m message
	for f := range fields(raw) {
		switch f.name {
		case "role":
			m.role = string(unquote(f.value))
		case "content":
			m.content = f.value
		case "sections":
			m.sections = f.value
		case "toolsAdded":
			m.added = f.value
		case "toolsRemoved":
			m.removed = f.value
		case "api":
			m.api = f.value
		case "model":
			m.model = f.value
		case "thinkingLevel":
			m.thinking = f.value
		case "stopReason":
			m.stop = f.value
		case "toolCallId":
			m.callID = f.value
		case "toolName":
			m.tool = f.value
		case "isError":
			m.isError = isTrue(f.value)
		case "command":
			m.command = f.value
		case "output":
			m.output = f.value
		case "exitCode":
			m.exitCode = f.value
		case "fullOutputPath":
			m.fullOutput = f.value
		case "cancelled":
			m.cancelled = isTrue(f.value)
		case "truncated":
			m.truncated = isTrue(f.value)
		case "excludeFromContext":
			m.aside = isTrue(f.value)
		case "summary":
			m.summary = f.value
		}
	}
	return m
}

// entry projects one entry that is not a compaction. before says that it stood before the
// compaction that counts.
func (p *projector) entry(e *Entry, before bool) error {
	var m message
	switch e.Type {
	case typeMessage:
		m = parseMessage(member(e.Raw, "message"))
	case typeCustomMessage:
		m = message{role: "custom", content: member(e.Raw, "content")}
	case typeBranchSummary:
		m = message{role: "branchSummary", summary: member(e.Raw, "summary")}
		if len(unquote(m.summary)) == 0 {
			return nil
		}
	default: // state, usage, labels, names, custom entries: the model does not see them
		return nil
	}

	if m.role == "assistant" {
		// Later results answer this message, whether it is left out or not.
		p.joins, p.failed = false, nil
	}
	if with, edited := p.edits[e.ID]; edited {
		if isNull(with) {
			return nil
		}
		if m.role != "system" { // the roles after this one have no content
			m.content = member(with, "content")
		}
	}

	var err error
	switch m.role {
	case "user", "custom":
		err = p.user(m.content)
	case "assistant":
		p.answer(&m)
	case "toolResult":
		err = p.result(&m)
	case "system":
		if !before {
			p.system(&m)
		}
	case "bashExecution":
		if !m.aside {
			p.text(dialect.BlockUser, bashText(&m))
		}
	case "branchSummary":
		p.text(dialect.BlockUser, wrap(branchSummaryPrefix, unquote(m.summary), branchSummarySuffix))
	case "compactionSummary":
		p.text(dialect.BlockSummary, wrap(summaryPrefix, unquote(m.summary), summarySuffix))
	}
	if err != nil {
		return fmt.Errorf("%w: entry %q: %w", ErrBadSession, e.ID, err)
	}
	return nil
}

// add appends a block. A result that comes after it does not join an earlier block.
func (p *projector) add(b dialect.Block) {
	p.blocks = append(p.blocks, b)
	p.joins = b.Kind == dialect.BlockResults
}

// text appends a block that holds text only.
func (p *projector) text(kind dialect.BlockKind, text []byte) {
	p.add(dialect.Block{Kind: kind, Text: text})
}

// compaction projects the compaction that counts: the system text and tools it saved, the
// order of the run it saved, then its summary.
func (p *projector) compaction(e *Entry) error {
	if with, edited := p.edits[e.ID]; edited && isNull(with) {
		return nil
	}
	if saved := member(e.Raw, "systemMessage"); isObject(saved) {
		m := parseMessage(saved)
		p.system(&m)
	}
	p.text(dialect.BlockSummary, wrap(summaryPrefix, unquote(member(e.Raw, "summary")), summarySuffix))
	if saved := member(e.Raw, "orderMessage"); isObject(saved) {
		if err := p.user(member(saved, "content")); err != nil {
			return err
		}
	}
	return nil
}

// user appends a message of a person, or one that counts as such.
func (p *projector) user(content []byte) error {
	text, parts, err := contentOf(content)
	if err != nil {
		return err
	}
	p.add(dialect.Block{Kind: dialect.BlockUser, Text: text, Content: parts})
	return nil
}

// result appends the result of one tool call, to the block of the results before it when they
// answer the same message.
func (p *projector) result(m *message) error {
	r := dialect.CallResult{
		CallID: string(unquote(m.callID)),
		Tool:   string(unquote(m.tool)),
		Failed: m.isError,
	}
	if p.failed[r.CallID] {
		return nil
	}
	var err error
	if r.Body, r.Content, err = contentOf(m.content); err != nil {
		return err
	}
	if p.joins {
		last := &p.blocks[len(p.blocks)-1]
		last.Results = append(last.Results, r)
		return nil
	}
	p.add(dialect.Block{Kind: dialect.BlockResults, Results: []dialect.CallResult{r}})
	return nil
}

// answer appends an answer of a model, or notes the calls of one that failed.
func (p *projector) answer(m *message) {
	b := dialect.Block{
		Kind: dialect.BlockAnswer,
		Author: dialect.Author{
			Family:    familyOf(string(unquote(m.api))),
			Model:     string(unquote(m.model)),
			Reasoning: string(unquote(m.thinking)),
		},
	}
	if isString(m.content) { // an edit may give the text alone
		b.Parts = append(b.Parts, dialect.AnswerPart{Kind: dialect.AnswerText, Text: unquote(m.content)})
	}
	for raw := range elements(m.content) {
		if part, ok := answerPart(raw); ok {
			b.Parts = append(b.Parts, part)
		}
	}
	if stop := string(unquote(m.stop)); stop == "error" || stop == "aborted" {
		p.failed = make(map[string]bool)
		for _, part := range b.Parts {
			if part.Kind == dialect.AnswerToolCall {
				p.failed[part.CallID] = true
			}
		}
		return
	}
	p.add(b)
}

// answerPart reads one part of an answer. Signatures and arguments keep the bytes the provider
// and the model wrote.
func answerPart(raw []byte) (dialect.AnswerPart, bool) {
	var (
		kind string
		part dialect.AnswerPart
	)
	for f := range fields(raw) {
		switch f.name {
		case "type":
			kind = string(unquote(f.value))
		case "text", "thinking":
			part.Text = unquote(f.value)
		case "textSignature", "thinkingSignature", "thoughtSignature":
			part.Opaque = unquote(f.value)
		case "redacted":
			part.Redacted = isTrue(f.value)
		case "id":
			part.CallID = string(unquote(f.value))
		case "name":
			part.Tool = string(unquote(f.value))
		case "namespace":
			part.Namespace = string(unquote(f.value))
		case "arguments":
			part.Arguments = f.value
		case "argumentsError":
			part.ArgumentsError = string(unquote(f.value))
		}
	}
	switch kind {
	case "text":
		part.Kind = dialect.AnswerText
	case "thinking":
		part.Kind = dialect.AnswerReasoning
	case "toolCall":
		part.Kind = dialect.AnswerToolCall
	default:
		return dialect.AnswerPart{}, false
	}
	return part, true
}

// system appends a change of the system text or the tools. The first one of a session holds the
// whole prompt.
func (p *projector) system(m *message) {
	b := dialect.Block{Kind: dialect.BlockSystem}
	if isString(m.content) {
		b.Text = unquote(m.content)
	}
	first := true
	for raw := range elements(m.content) {
		if string(unquote(member(raw, "type"))) != "text" {
			continue
		}
		if !first {
			b.Text = append(b.Text, '\n')
		}
		first = false
		b.Text = append(b.Text, unquote(member(raw, "text"))...)
	}
	for f := range fields(m.sections) {
		s := dialect.PromptSection{Name: f.name, Text: unquote(f.value), Removed: isNull(f.value)}
		same := func(o dialect.PromptSection) bool { return o.Name == s.Name }
		if i := slices.IndexFunc(b.System.Sections, same); i >= 0 {
			b.System.Sections[i] = s
		} else {
			b.System.Sections = append(b.System.Sections, s)
		}
	}
	for raw := range elements(m.added) {
		b.System.ToolsAdded = append(b.System.ToolsAdded, dialect.ToolDef{
			Name:        string(unquote(member(raw, "name"))),
			Description: string(unquote(member(raw, "description"))),
			Schema:      member(raw, "parameters"),
			Strict:      string(unquote(member(member(raw, "constrainedSampling"), "type"))) == "json_schema",
		})
	}
	for raw := range elements(m.removed) {
		b.System.ToolsRemoved = append(b.System.ToolsRemoved, string(unquote(member(raw, "name"))))
	}
	p.add(b)
}

// contentOf reads the content of a message or a result. A single text comes back as text;
// several parts, or an image, as parts in their order. Missing content is no content.
func contentOf(raw []byte) (text []byte, parts []dialect.ContentPart, err error) {
	if isString(raw) {
		return unquote(raw), nil, nil
	}
	for item := range elements(raw) {
		switch string(unquote(member(item, "type"))) {
		case "text":
			parts = append(parts, dialect.ContentPart{
				Kind: dialect.ContentText,
				Text: unquote(member(item, "text")),
			})
		case "image":
			data, err := decodeImage(unquote(member(item, "data")))
			if err != nil {
				return nil, nil, err
			}
			parts = append(parts, dialect.ContentPart{
				Kind: dialect.ContentImage,
				Image: dialect.ImageRef{
					MediaType: string(unquote(member(item, "mimeType"))),
					Size:      uint64(len(data)),
					Hash:      sha256.Sum256(data),
					Data:      data,
				},
			})
		}
	}
	if len(parts) == 1 && parts[0].Kind == dialect.ContentText {
		return parts[0].Text, nil, nil
	}
	return nil, parts, nil
}

// decodeImage reads the bytes of an image, with or without padding at the end.
func decodeImage(text []byte) ([]byte, error) {
	encoding := base64.StdEncoding
	if len(text)%4 != 0 {
		encoding = base64.RawStdEncoding
	}
	data := make([]byte, encoding.DecodedLen(len(text)))
	n, err := encoding.Decode(data, text)
	if err != nil {
		return nil, errors.New("an image is not base64")
	}
	return data[:n], nil
}

// familyOf returns the request family a session file means. A name of a format that has no
// family here stays as it is: it equals no family, so nothing sends its signatures anywhere.
func familyOf(api string) string {
	switch api {
	case apiOpenAIChat:
		return dialect.OpenAIChat
	case apiAnthropicMessages:
		return dialect.AnthropicMessages
	}
	return api
}

// wrap puts a text between two others.
func wrap(before string, text []byte, after string) []byte {
	out := make([]byte, 0, len(before)+len(text)+len(after))
	return append(append(append(out, before...), text...), after...)
}

// bashText is what the model reads about a command the person ran.
func bashText(m *message) []byte {
	out := wrap(bashRanBefore, unquote(m.command), bashRanAfter)
	if output := unquote(m.output); len(output) > 0 {
		out = append(append(append(out, bashOutputBefore...), output...), bashOutputAfter...)
	} else {
		out = append(out, bashNoOutput...)
	}
	switch code := string(m.exitCode); {
	case m.cancelled:
		out = append(out, bashCancelled...)
	case !isNull(m.exitCode) && code != "0":
		out = append(append(out, bashExitCodeBefore...), code...)
	}
	if path := unquote(m.fullOutput); m.truncated && len(path) > 0 {
		out = append(append(append(out, bashTruncatedBefore...), path...), bashTruncatedAfter...)
	}
	return out
}
