package openairesponses

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/texts"
)

// The frames of the items of the input.
const (
	userHead      = `{"type":"message","role":"user","content":`
	systemHead    = `{"type":"message","role":"system","content":`
	developerHead = `{"type":"message","role":"developer","content":`
	assistantHead = `{"type":"message","role":"assistant","content":`
	callHead      = `{"type":"function_call","call_id":`
	outputHead    = `{"type":"function_call_output","call_id":`
	textHead      = `{"type":"input_text","text":`
	imageHead     = `{"type":"input_image","detail":"auto","image_url":`
)

// EncodePiece returns the items of one block, without a comma before or after them (FG18). An answer without text and
// calls, a system block without text, a results block without results and a message whose parts are all empty texts
// give an empty piece, which Assemble leaves out.
//
//   - Halves of surrogate pairs are taken out of every text here, once per piece.
//   - Ids of tool calls are made valid here, by a pure function of the id, for the call and for its result alike.
//   - A call that names the namespace of this family's tools goes back with it (Switches.ToolsAsNamespaces). Another
//     namespace is not written.
//   - A sealed reasoning item of this format goes back as the provider sent it, without its spaces. It is written only
//     when a text or a call of the same answer follows it, because the provider refuses one that stands alone.
//     Reasoning of another format is left out.
//   - A system block in the middle of the conversation has the role "system", which every model of the format takes,
//     so Switches.NoDeveloperRole has nothing to say here: the piece does not know the model. EncodePrefix reads the
//     switch for the stable system text.
//   - The format has no place for CallResult.Failed: the text of the result says it. Block.Mark says nothing: the
//     provider caches by itself.
//
// It refuses an image without its bytes, and a system block with sections or tools: the caller writes the changed
// sections into Block.Text, and a change of tools needs a new prefix.
func (Family) EncodePiece(b dialect.Block) ([]byte, error) {
	switch b.Kind {
	case dialect.BlockMemory, dialect.BlockOrder, dialect.BlockSteer, dialect.BlockNotice, dialect.BlockSummary,
		dialect.BlockUser:
		return appendUser(nil, b)
	case dialect.BlockAnswer:
		return appendAnswer(nil, b.Parts)
	case dialect.BlockResults:
		return appendResults(nil, b.Results)
	case dialect.BlockSystem:
		return appendSystem(nil, b)
	default:
		return nil, fmt.Errorf("%w: a block of kind %d", ErrRequest, b.Kind)
	}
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
			dst = append(dst, textHead...)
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
	dst = append(dst, imageHead...)
	dst = dialect.AppendJSONString(dst, "data:"+image.MediaType+";base64,")
	dst = base64.StdEncoding.AppendEncode(dst[:len(dst)-1], image.Data)
	return append(dst, `"}`...), nil
}

func appendAnswer(dst []byte, parts []dialect.AnswerPart) ([]byte, error) {
	var sealed []byte // reasoning items that wait for the text or the call behind them
	item := func() {
		if len(dst) > 0 {
			dst = append(dst, ',')
		}
		if len(sealed) > 0 {
			dst = append(append(dst, sealed...), ',')
			sealed = sealed[:0]
		}
	}
	for i := range parts {
		p := &parts[i]
		switch p.Kind {
		case dialect.AnswerText:
			if blank(p.Text) {
				continue
			}
			item()
			dst = append(dst, assistantHead...)
			dst = append(appendString(dst, dialect.StripLoneSurrogates(p.Text)), '}')
		case dialect.AnswerReasoning:
			if !isSealed(p.Opaque) {
				continue
			}
			if len(sealed) > 0 {
				sealed = append(sealed, ',')
			}
			sealed = appendCompact(sealed, p.Opaque)
		case dialect.AnswerToolCall:
			item()
			dst = appendCall(dst, p)
		default:
			return nil, fmt.Errorf("%w: an answer part of kind %d", ErrRequest, p.Kind)
		}
	}
	return dst, nil
}

// isSealed reports whether raw is a reasoning item of this format with its sealed content.
func isSealed(raw []byte) bool {
	if !isObject(raw) || string(member(raw, "type")) != `"reasoning"` {
		return false
	}
	text, ok := inside(member(raw, "encrypted_content"))
	return ok && len(text) > 0
}

// appendCall appends one tool call. The arguments are the JSON the model wrote, without the spaces between its parts.
// Arguments that are no JSON object go back as an empty one; the result of the call says what was wrong.
func appendCall(dst []byte, p *dialect.AnswerPart) []byte {
	dst = append(dst, callHead...)
	dst = dialect.AppendJSONString(dst, callID(p.CallID))
	dst = append(dst, `,"name":`...)
	dst = dialect.AppendJSONString(dst, p.Tool)
	if p.Namespace == namespace {
		dst = append(dst, `,"namespace":"`+namespace+`"`...)
	}
	dst = append(dst, `,"arguments":`...)
	if p.ArgumentsError == "" && isObject(p.Arguments) {
		dst = appendString(dst, appendCompact(nil, p.Arguments))
	} else {
		dst = append(dst, `"{}"`...)
	}
	return append(dst, '}')
}

func appendResults(dst []byte, results []dialect.CallResult) ([]byte, error) {
	for i, r := range results {
		text := r.Body
		var images []dialect.ImageRef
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
			dst = append(dst, ',')
		}
		dst = append(dst, outputHead...)
		dst = dialect.AppendJSONString(dst, callID(r.CallID))
		dst = append(dst, `,"output":`...)
		switch {
		case len(images) > 0:
			dst = append(dst, '[')
			if !blank(text) {
				dst = append(dst, textHead...)
				dst = append(appendString(dst, dialect.StripLoneSurrogates(text)), "},"...)
			}
			for j, image := range images {
				if j > 0 {
					dst = append(dst, ',')
				}
				var err error
				if dst, err = appendImage(dst, image); err != nil {
					return nil, err
				}
			}
			dst = append(dst, ']')
		case !blank(text):
			dst = appendString(dst, dialect.StripLoneSurrogates(text))
		default:
			dst = dialect.AppendJSONString(dst, texts.Get("no_tool_output.txt"))
		}
		dst = append(dst, '}')
	}
	return dst, nil
}

// appendSystem appends a system message in the middle of the conversation.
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

// blank reports whether text holds nothing but white space, by the rule of trim in JavaScript.
func blank(text []byte) bool {
	return bytes.IndexFunc(text, func(r rune) bool {
		return r != '\uFEFF' && (!unicode.IsSpace(r) || r == '\u0085')
	}) < 0
}

// maxCallID is the longest id of a tool call that the format allows.
const maxCallID = 64

// callID returns the id under which a tool call and its result are sent. It is a pure function of the id, so both
// sides of a call always agree. An id that is too long, or that has two parts as another format of the same vendor
// writes them ("<call>|<item>"), becomes one word that is cut and gets a hash of the whole id, so two calls whose ids
// begin alike stay two calls. Every other id stays as it is.
func callID(id string) string {
	if len(id) <= maxCallID && !strings.Contains(id, "|") {
		return id
	}
	word := strings.Map(func(r rune) rune {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9', r == '_', r == '-':
			return r
		}
		return '_'
	}, id)
	sum := sha256.Sum256([]byte(id))
	hash := hex.EncodeToString(sum[:4])
	return word[:min(len(word), maxCallID-1-len(hash))] + "_" + hash
}
