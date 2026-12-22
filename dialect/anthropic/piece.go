package anthropic

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/texts"
)

// The starts of the messages. Assemble tells the pieces apart by them; inside a string every quote has a backslash, so
// no text of a person or a model can look like one.
const (
	userHead      = `{"role":"user","content":[`
	assistantHead = `{"role":"assistant","content":[`
	systemMsgHead = `{"role":"system","content":[`
	effortHead    = systemMsgHead + `],"output_config":{"effort":"`
	effortTail    = `"}}`

	// messageTail ends every message that can hold a mark: its last block, its content and itself. The mark goes
	// before it.
	messageTail = "}]}"
)

// textHead is the start of a text block up to its text.
const textHead = `{"type":"text","text":`

// EncodePiece returns one block as one message, or nil when nothing of the block is left to send: a blank text is
// refused by the provider, and a message without content too. Assemble passes over such a piece.
//
//   - Memory, order, steer, notice, summary and user blocks are user messages.
//   - Answer: the text, the signed reasoning unchanged, sealed reasoning, and the tool calls. Reasoning without a
//     signature goes back as text. When the thinking level of the answer is known, a message with that level stands
//     before it in the same piece, and Assemble cuts it off for a model that does not take it.
//   - Results: one user message with all of them. The provider refuses an image in the result of a failed call, so such
//     images follow all results, each group behind a text that names the call.
//   - System: a system message with the changed sections, the removed tools and the new ones. Only a model whose record
//     has SystemInMessages takes it, and tools in it only with ToolsInMessages; for others the caller folds the change
//     into the prefix. The definition of a new tool asks for eager streaming, as every model with ToolsInMessages has
//     it, and never for the strict mode, which not every request may ask for.
//
// Text is always written as a list of blocks, never as a plain string, so that a message has the same bytes with a mark
// and without one. Halves of surrogate pairs are left out. The dialect.Fit of the caller did the rest.
//
// Block.Mark sets a mark behind the last block of a user or system message, with the long lifetime when MarkLife is one
// hour or more. EncodePiece refuses a kind it does not know and an image without its bytes or its media type.
func (Family) EncodePiece(b dialect.Block) ([]byte, error) {
	var m message
	var err error
	switch b.Kind {
	case dialect.BlockMemory, dialect.BlockOrder, dialect.BlockSteer, dialect.BlockNotice, dialect.BlockSummary,
		dialect.BlockUser:
		m.out = append(m.out, userHead...)
		m.text(b.Text)
		err = m.content(b.Content)
	case dialect.BlockAnswer:
		if effort := effortOf(b.Author.Reasoning); effort != "" && b.Author.Family == dialect.AnthropicMessages {
			m.out = append(m.out, effortHead+effort+effortTail+","...)
		}
		m.out = append(m.out, assistantHead...)
		err = m.answer(b.Parts)
	case dialect.BlockResults:
		m.out = append(m.out, userHead...)
		err = m.results(b.Results)
	case dialect.BlockSystem:
		m.out = append(m.out, systemMsgHead...)
		err = m.system(b)
	default:
		err = fmt.Errorf("%w: a block of kind %d", ErrRequest, b.Kind)
	}
	if err != nil || m.blocks == 0 {
		return nil, err
	}
	if b.Mark && b.Kind != dialect.BlockAnswer {
		mark := plainMark
		if b.MarkLife >= longLife {
			mark = longMark
		}
		m.out = append(m.out[:len(m.out)-1], mark+"}"...)
	}
	return append(m.out, "]}"...), nil
}

// message is a message as it is written, up to its last block.
type message struct {
	out    []byte
	blocks int
}

// block begins a content block.
func (m *message) block(head string) {
	if m.blocks > 0 {
		m.out = append(m.out, ',')
	}
	m.blocks++
	m.out = append(m.out, head...)
}

// text writes a text block, or nothing for a blank text.
func (m *message) text(text []byte) {
	if text = dialect.StripLoneSurrogates(text); !blank(text) {
		m.block(textHead)
		m.out = append(appendString(m.out, text), '}')
	}
}

// image writes an image block.
func (m *message) image(image dialect.ImageRef) error {
	if len(image.Data) == 0 || image.MediaType == "" {
		return fmt.Errorf("%w: an image without its bytes or its media type", ErrRequest)
	}
	m.block(`{"type":"image","source":{"type":"base64","media_type":`)
	m.out = dialect.AppendJSONString(m.out, image.MediaType)
	m.out = append(m.out, `,"data":"`...)
	m.out = base64.StdEncoding.AppendEncode(m.out, image.Data)
	m.out = append(m.out, `"}}`...)
	return nil
}

// content writes texts and images in their order.
func (m *message) content(parts []dialect.ContentPart) error {
	for _, p := range parts {
		switch p.Kind {
		case dialect.ContentText:
			m.text(p.Text)
		case dialect.ContentImage:
			if err := m.image(p.Image); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: content of kind %d", ErrRequest, p.Kind)
		}
	}
	return nil
}

// answer writes the parts of an answer.
func (m *message) answer(parts []dialect.AnswerPart) error {
	for i := range parts {
		p := &parts[i]
		switch p.Kind {
		case dialect.AnswerText:
			m.text(p.Text)
		case dialect.AnswerReasoning:
			switch {
			case blank(p.Opaque):
				if !p.Redacted {
					m.text(p.Text)
				}
			case p.Redacted:
				m.block(`{"type":"redacted_thinking","data":`)
				m.out = append(appendString(m.out, p.Opaque), '}')
			default:
				m.block(`{"type":"thinking","thinking":`)
				m.out = appendString(m.out, dialect.StripLoneSurrogates(p.Text))
				m.out = append(m.out, `,"signature":`...)
				m.out = append(appendString(m.out, p.Opaque), '}')
			}
		case dialect.AnswerToolCall:
			m.block(`{"type":"tool_use","id":`)
			m.out = dialect.AppendJSONString(m.out, callID(p.CallID))
			m.out = append(m.out, `,"name":`...)
			m.out = dialect.AppendJSONString(m.out, p.Tool)
			m.out = append(m.out, `,"input":`...)
			arguments := p.Arguments
			if p.ArgumentsError != "" {
				arguments = nil
			}
			m.out = append(appendObject(m.out, arguments), '}')
		default:
			return fmt.Errorf("%w: an answer part of kind %d", ErrRequest, p.Kind)
		}
	}
	return nil
}

// results writes the results of the calls of one answer, then the images of the failed ones.
func (m *message) results(results []dialect.CallResult) error {
	for i := range results {
		r := &results[i]
		m.block(`{"type":"tool_result","tool_use_id":`)
		m.out = dialect.AppendJSONString(m.out, callID(r.CallID))
		m.out = append(m.out, `,"content":`...)
		switch {
		case !slices.ContainsFunc(r.Content, isImage):
			m.out = appendString(m.out, plainText(r))
		case r.Failed:
			m.out = appendString(m.out, textBesideImages(r.Content))
		default:
			list := message{out: append(m.out, '[')}
			if !slices.ContainsFunc(r.Content, isText) {
				list.text([]byte(texts.Get("see_attached_image.txt")))
			}
			if err := list.content(r.Content); err != nil {
				return err
			}
			m.out = append(list.out, ']')
		}
		m.out = fmt.Appendf(m.out, `,"is_error":%t}`, r.Failed)
	}
	for i := range results {
		r := &results[i]
		if !r.Failed || !slices.ContainsFunc(r.Content, isImage) {
			continue
		}
		m.text([]byte(fill(texts.Get("image_error_caption.txt"), "tool_call_id", callID(r.CallID), "tool_name", r.Tool)))
		for _, p := range r.Content {
			if !isImage(p) {
				continue
			}
			if err := m.image(p.Image); err != nil {
				return err
			}
		}
	}
	return nil
}

func isImage(p dialect.ContentPart) bool { return p.Kind == dialect.ContentImage }

// isText reports whether p is a text that is sent: next to an image a blank one is left out.
func isText(p dialect.ContentPart) bool {
	return p.Kind == dialect.ContentText && !blank(dialect.StripLoneSurrogates(p.Text))
}

// plainText returns the text of a result without images. An empty one is sent as it is.
func plainText(r *dialect.CallResult) []byte {
	lines := make([][]byte, 0, len(r.Content)+1)
	if len(r.Content) == 0 {
		lines = append(lines, r.Body)
	}
	for _, p := range r.Content {
		lines = append(lines, p.Text)
	}
	return dialect.StripLoneSurrogates(bytes.Join(lines, []byte("\n")))
}

// textBesideImages returns the text of a failed result whose images follow later. One note stands in the place of each
// group of images.
func textBesideImages(parts []dialect.ContentPart) []byte {
	note := texts.Get("image_after_results.txt")
	var lines [][]byte
	noted := false
	for _, p := range parts {
		if !isImage(p) {
			lines = append(lines, p.Text)
			noted = string(p.Text) == note
		} else if !noted {
			lines = append(lines, []byte(note))
			noted = true
		}
	}
	return dialect.StripLoneSurrogates(bytes.Join(lines, []byte("\n")))
}

// system writes the text of a system change, then the tools it takes away and the tools it brings.
func (m *message) system(b dialect.Block) error {
	var lines []string
	if len(b.Text) > 0 {
		lines = append(lines, string(b.Text))
	}
	for _, s := range b.System.Sections {
		if s.Removed {
			lines = append(lines, fill(sectionRemoved, "name", s.Name))
		} else {
			lines = append(lines, fill(sectionUpdated, "name", s.Name, "content", string(s.Text)))
		}
	}
	m.text([]byte(strings.Join(lines, partSeparator)))
	for _, name := range b.System.ToolsRemoved {
		// A new definition replaces the old one, so nothing has to be removed.
		if slices.ContainsFunc(b.System.ToolsAdded, func(t dialect.ToolDef) bool { return t.Name == name }) {
			continue
		}
		m.block(`{"type":"tool_removal","tool":{"type":"tool_reference","name":`)
		m.out = append(dialect.AppendJSONString(m.out, name), "}}"...)
	}
	for _, t := range b.System.ToolsAdded {
		m.block(`{"type":"tool_addition","tool":{"type":"tool_definition","definition":`)
		out, err := appendDefinition(m.out, t, true, false)
		if err != nil {
			return err
		}
		m.out = append(out, "}}}"...)
	}
	return nil
}
