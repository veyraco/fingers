package geminigenerate

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/texts"
)

const (
	userHead  = `{"role":"user","parts":[`
	modelHead = `{"role":"model","parts":[`
	pieceTail = `]}`
)

// madeID starts the id that the reader gives to a call for which the provider sent none. Such an id is never sent back.
const madeID = "gemini-noid-"

// EncodePiece writes one block as one content of the conversation, or nothing for a block without anything to say.
//
// Memory, order, steer, notice, summary and user blocks are contents of the user. An answer is a content of the model,
// its parts in their order. The results of one answer are one content of the user: all function responses first, in the
// order of the calls, then the images, because the provider refuses responses that are not side by side. A system block
// is refused: the format has no system message inside the conversation, so the caller builds a new prefix.
func (Family) EncodePiece(b dialect.Block) ([]byte, error) {
	var head string
	var parts [][]byte
	var err error
	switch b.Kind {
	case dialect.BlockMemory, dialect.BlockOrder, dialect.BlockSteer, dialect.BlockNotice, dialect.BlockSummary,
		dialect.BlockUser:
		head, parts, err = userParts(b)
	case dialect.BlockAnswer:
		head, parts = modelHead, answerParts(b)
	case dialect.BlockResults:
		head = userHead
		parts, err = resultParts(b.Results)
	case dialect.BlockSystem:
		s := b.System
		if len(b.Text) > 0 || len(s.Sections)+len(s.ToolsAdded)+len(s.ToolsRemoved) > 0 {
			err = fmt.Errorf("%w: a change of the system text or of the tools needs a new prefix", ErrRequest)
		}
	default:
		err = fmt.Errorf("%w: a block of kind %d", ErrRequest, b.Kind)
	}
	if err != nil || len(parts) == 0 {
		return nil, err
	}
	out := append([]byte(head), bytes.Join(parts, []byte(","))...)
	return append(out, pieceTail...), nil
}

func userParts(b dialect.Block) (string, [][]byte, error) {
	var parts [][]byte
	if len(b.Text) > 0 {
		parts = append(parts, textPart(b.Text))
	}
	for _, c := range b.Content {
		switch c.Kind {
		case dialect.ContentText:
			if len(c.Text) > 0 {
				parts = append(parts, textPart(c.Text))
			}
		case dialect.ContentImage:
			image, err := imagePart(c.Image)
			if err != nil {
				return "", nil, err
			}
			parts = append(parts, image)
		default:
			return "", nil, fmt.Errorf("%w: a content part of kind %d", ErrRequest, c.Kind)
		}
	}
	return userHead, parts, nil
}

// quote returns text as a JSON string, without the halves of surrogate pairs.
func quote(text []byte) []byte {
	return dialect.AppendJSONString(nil, string(dialect.StripLoneSurrogates(text)))
}

func textPart(text []byte) []byte {
	return slices.Concat([]byte(`{"text":`), quote(text), []byte(`}`))
}

func imagePart(image dialect.ImageRef) ([]byte, error) {
	if len(image.Data) == 0 {
		return nil, fmt.Errorf("%w: an image without its bytes", ErrRequest)
	}
	out := dialect.AppendJSONString([]byte(`{"inlineData":{"mimeType":`), image.MediaType)
	out = append(out, `,"data":"`...)
	out = base64.StdEncoding.AppendEncode(out, image.Data)
	return append(out, `"}}`...), nil
}

// answerParts writes the parts of an answer. Reasoning and signatures of an answer that another family wrote are left
// out: they mean nothing here.
func answerParts(b dialect.Block) (parts [][]byte) {
	own := b.Author.Family == Name
	calls := 0
	for _, p := range b.Parts {
		var signature []byte
		if own {
			signature = p.Opaque
		}
		var out []byte
		switch p.Kind {
		case dialect.AnswerText:
			signature = nil // PROOF
			if len(p.Text) == 0 && len(signature) == 0 {
				continue
			}
			out = append([]byte(`{"text":`), quote(p.Text)...)
		case dialect.AnswerReasoning:
			if !own || p.Redacted || len(p.Text) == 0 && len(signature) == 0 {
				continue
			}
			out = append(append([]byte(`{"text":`), quote(p.Text)...), `,"thought":true`...)
		case dialect.AnswerToolCall:
			if calls == 0 && len(signature) == 0 {
				signature = []byte(SkipValidator)
			}
			calls++
			out = appendID([]byte(`{"functionCall":{`), p.CallID)
			out = dialect.AppendJSONString(append(out, `"name":`...), p.Tool)
			out = append(append(out, `,"args":`...), arguments(p)...)
			out = append(out, '}')
		default:
			continue
		}
		if len(signature) > 0 {
			out = dialect.AppendJSONString(append(out, `,"thoughtSignature":`...), string(signature))
		}
		parts = append(parts, append(out, '}'))
	}
	return parts
}

// appendID appends the member "id" with its comma, or nothing for a call that has none of the provider's.
func appendID(dst []byte, id string) []byte {
	if id == "" || strings.HasPrefix(id, madeID) {
		return dst
	}
	return append(dialect.AppendJSONString(append(dst, `"id":`...), id), ',')
}

// arguments returns the arguments of a call as one object. Arguments that are none become an empty one: the call was not
// run, and its result says why.
func arguments(p dialect.AnswerPart) []byte {
	var packed bytes.Buffer
	if p.ArgumentsError != "" || json.Compact(&packed, p.Arguments) != nil || packed.Bytes()[0] != '{' {
		return []byte("{}")
	}
	return packed.Bytes()
}

// resultParts writes one function response for every result, with the text under "output", or under "error" for a call
// that failed, and the images of all results behind them.
func resultParts(results []dialect.CallResult) (parts [][]byte, err error) {
	var images [][]byte
	for _, r := range results {
		text := r.Body
		own := len(images)
		if len(r.Content) > 0 {
			var said [][]byte
			for _, c := range r.Content {
				switch c.Kind {
				case dialect.ContentText:
					said = append(said, c.Text)
				case dialect.ContentImage:
					image, err := imagePart(c.Image)
					if err != nil {
						return nil, err
					}
					images = append(images, image)
				default:
					return nil, fmt.Errorf("%w: a content part of kind %d", ErrRequest, c.Kind)
				}
			}
			text = bytes.Join(said, []byte("\n"))
		}
		if len(text) == 0 && len(images) > own {
			text = []byte(texts.Get("see_attached_image.txt"))
		}
		key := `"output":`
		if r.Failed {
			key = `"error":`
		}
		out := appendID([]byte(`{"functionResponse":{`), r.CallID)
		out = dialect.AppendJSONString(append(out, `"name":`...), r.Tool)
		out = append(append(out, `,"response":{`+key...), quote(text)...)
		parts = append(parts, append(out, "}}}"...))
	}
	if len(images) > 0 {
		parts = append(parts, textPart([]byte(texts.Get("attached_images.txt"))))
		parts = append(parts, images...)
	}
	return parts, nil
}
