package openaichat

import (
	"encoding/base64"
	"fmt"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/texts"
)

// The frames of the messages. In a message of a person, of a tool or of the system the content is the last member, and
// in an answer it is the first after the role: Assemble finds it there without reading the message.
const (
	userHead    = `{"role":"user","content":`
	systemHead  = `{"role":"system","content":`
	answerHead  = `{"role":"assistant","content":`
	toolHead    = `{"role":"tool","tool_call_id":`
	contentHead = `,"content":`
	textPart    = `{"type":"text","text":`
	imagePart   = `{"type":"image_url","image_url":{"url":`

	// messageBreak stands between two messages of one piece. No string of a piece holds a line feed as it is, so a
	// line feed in a piece of results is always the end of a message.
	messageBreak = ",\n"
	// wantsMark is the first byte of a piece whose block asks for a cache mark, wantsLongMark the one of a block that
	// asks for a lifetime as well. Assemble cuts it off.
	wantsMark     = ' '
	wantsLongMark = '\t'
)

// EncodePiece returns the messages of one block, without a comma before or after them. The result belongs to this
// family: only Assemble reads it. An answer without text and calls, a system block without text, a results block without
// results and a message whose parts are all empty texts give an empty piece, which Assemble leaves out. A message with
// neither text nor parts is sent with an empty text, as the legacy code does.
//
//   - Halves of surrogate pairs are taken out of every text here, once per piece.
//   - Ids of tool calls are made valid here, by a pure function of the id, for the call and for its result alike.
//   - Reasoning goes back as AnswerPart.Opaque says: under the field it came from, or as the details that the provider
//     sent, byte for byte. Reasoning without text, or without either, is left out.
//   - All images of a results block follow in one message behind its last result, because a result holds text only. The
//     format has no place for CallResult.Failed: the text of the result says it.
//   - Block.Mark is kept for Assemble, and so is whether Block.MarkLife is set. A piece does not know the provider:
//     Assemble gives the block the long lifetime only where the prefix has it.
//
// It refuses an image without its bytes, and a system block with sections or tools: the caller writes the changed
// sections into Block.Text, and a change of tools needs a new prefix.
func (Family) EncodePiece(b dialect.Block) ([]byte, error) {
	var dst []byte
	switch {
	case b.Mark && b.MarkLife > 0:
		dst = append(dst, wantsLongMark)
	case b.Mark:
		dst = append(dst, wantsMark)
	}
	start := len(dst)
	var err error
	switch b.Kind {
	case dialect.BlockMemory, dialect.BlockOrder, dialect.BlockSteer, dialect.BlockNotice, dialect.BlockSummary,
		dialect.BlockUser:
		dst, err = appendUser(dst, b)
	case dialect.BlockAnswer:
		dst, err = appendAnswer(dst, b.Parts)
	case dialect.BlockResults:
		dst, err = appendResults(dst, b.Results)
	case dialect.BlockSystem:
		dst, err = appendSystem(dst, b)
	default:
		err = fmt.Errorf("%w: a block of kind %d", ErrRequest, b.Kind)
	}
	if err != nil || len(dst) == start {
		return nil, err
	}
	return dst, nil
}

func appendUser(dst []byte, b dialect.Block) ([]byte, error) {
	if len(b.Content) == 0 {
		dst = append(dst, userHead...)
		dst = appendString(dst, dialect.StripLoneSurrogates(b.Text))
		return append(dst, '}'), nil
	}
	before := len(dst)
	dst = append(dst, userHead+"["...)
	start := len(dst)
	for _, part := range b.Content {
		var text []byte
		if part.Kind == dialect.ContentText {
			if text = dialect.StripLoneSurrogates(part.Text); len(text) == 0 {
				continue
			}
		}
		if len(dst) > start {
			dst = append(dst, ',')
		}
		switch part.Kind {
		case dialect.ContentText:
			dst = append(dst, textPart...)
			dst = append(appendString(dst, text), '}')
		case dialect.ContentImage:
			var err error
			if dst, err = appendImage(dst, part.Image); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("%w: a content part of kind %d", ErrRequest, part.Kind)
		}
	}
	if len(dst) == start {
		return dst[:before], nil
	}
	return append(dst, "]}"...), nil
}

// appendImage appends an image as a data address: standard base64 with padding and without line breaks (GR620).
func appendImage(dst []byte, image dialect.ImageRef) ([]byte, error) {
	if len(image.Data) == 0 || image.MediaType == "" {
		return nil, fmt.Errorf("%w: an image without its bytes or its media type", ErrRequest)
	}
	dst = append(dst, imagePart...)
	dst = dialect.AppendJSONString(dst, "data:"+image.MediaType+";base64,")
	dst = base64.StdEncoding.AppendEncode(dst[:len(dst)-1], image.Data)
	return append(dst, `"}}`...), nil
}

func appendAnswer(dst []byte, parts []dialect.AnswerPart) ([]byte, error) {
	var text, thought, details []byte
	field, thoughts, calls := "", 0, 0
	for i := range parts {
		p := &parts[i]
		switch p.Kind {
		case dialect.AnswerText:
			if !blank(p.Text) {
				text = append(text, dialect.StripLoneSurrogates(p.Text)...)
			}
		case dialect.AnswerReasoning:
			if details == nil && areDetails(p.Opaque) {
				details = appendCompact(nil, p.Opaque)
			}
			if blank(p.Text) {
				continue
			}
			if thoughts++; thoughts == 1 {
				field = reasoningField(p.Opaque)
			} else {
				thought = append(thought, '\n')
			}
			thought = append(thought, dialect.StripLoneSurrogates(p.Text)...)
		case dialect.AnswerToolCall:
			calls++
		default:
			return nil, fmt.Errorf("%w: an answer part of kind %d", ErrRequest, p.Kind)
		}
	}
	if len(text) == 0 && calls == 0 {
		return dst, nil // providers refuse an answer with neither
	}
	if details == nil {
		details = sealedByCalls(parts)
	}

	dst = append(dst, answerHead...)
	if len(text) > 0 {
		dst = appendString(dst, text)
	} else {
		dst = append(dst, "null"...)
	}
	switch {
	case details != nil:
		dst = append(append(dst, `,"reasoning_details":`...), details...)
	case field != "":
		dst = append(dst, `,"`+field+`":`...)
		dst = appendString(dst, thought)
	}
	if calls > 0 {
		dst = append(dst, `,"tool_calls":[`...)
		first := true
		for i := range parts {
			if parts[i].Kind != dialect.AnswerToolCall {
				continue
			}
			if !first {
				dst = append(dst, ',')
			}
			first = false
			dst = appendCall(dst, &parts[i])
		}
		dst = append(dst, ']')
	}
	return append(dst, '}'), nil
}

// appendCall appends one tool call. The arguments are the JSON the model wrote, without the spaces between its parts.
// Arguments that are no JSON object go back as an empty one; the result of the call says what was wrong.
func appendCall(dst []byte, p *dialect.AnswerPart) []byte {
	dst = append(dst, `{"id":`...)
	dst = dialect.AppendJSONString(dst, callID(p.CallID))
	dst = append(dst, `,"type":"function","function":{"name":`...)
	dst = dialect.AppendJSONString(dst, p.Tool)
	dst = append(dst, `,"arguments":`...)
	if p.ArgumentsError == "" && isObject(p.Arguments) {
		dst = appendString(dst, appendCompact(nil, p.Arguments))
	} else {
		dst = append(dst, `"{}"`...)
	}
	return append(dst, "}}"...)
}

func appendResults(dst []byte, results []dialect.CallResult) ([]byte, error) {
	var images []dialect.ImageRef
	for i, r := range results {
		text := r.Body
		own := len(images)
		if len(r.Content) > 0 {
			text = nil
			lines := 0
			for _, part := range r.Content {
				switch part.Kind {
				case dialect.ContentText:
					if lines++; lines > 1 {
						text = append(text, '\n')
					}
					text = append(text, part.Text...)
				case dialect.ContentImage:
					images = append(images, part.Image)
				default:
					return nil, fmt.Errorf("%w: a content part of kind %d", ErrRequest, part.Kind)
				}
			}
		}
		if i > 0 {
			dst = append(dst, messageBreak...)
		}
		dst = append(dst, toolHead...)
		dst = dialect.AppendJSONString(dst, callID(r.CallID))
		dst = append(dst, contentHead...)
		switch {
		case !blank(text):
			dst = appendString(dst, dialect.StripLoneSurrogates(text))
		case len(images) > own:
			dst = dialect.AppendJSONString(dst, texts.Get("see_attached_image.txt"))
		default:
			dst = dialect.AppendJSONString(dst, texts.Get("no_tool_output.txt"))
		}
		dst = append(dst, '}')
	}
	if len(images) == 0 {
		return dst, nil
	}
	dst = append(dst, messageBreak+userHead+"["+textPart...)
	dst = append(dialect.AppendJSONString(dst, texts.Get("attached_images.txt")), '}')
	for _, image := range images {
		var err error
		if dst, err = appendImage(append(dst, ','), image); err != nil {
			return nil, err
		}
	}
	return append(dst, "]}"...), nil
}

// appendSystem appends a system message in the middle of the conversation. Only a provider with the switch
// SystemInMessages takes one; the caller builds a new prefix for the others.
func appendSystem(dst []byte, b dialect.Block) ([]byte, error) {
	if len(b.System.Sections) > 0 {
		return nil, fmt.Errorf("%w: a system block whose sections are not in its text", ErrRequest)
	}
	if len(b.System.ToolsAdded)+len(b.System.ToolsRemoved) > 0 {
		return nil, fmt.Errorf("%w: a change of tools needs a new prefix", ErrRequest)
	}
	text := dialect.StripLoneSurrogates(b.Text)
	if len(text) == 0 {
		return dst, nil
	}
	dst = append(dst, systemHead...)
	return append(appendString(dst, text), '}'), nil
}
