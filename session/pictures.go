package session

import (
	"crypto/sha256"
	"encoding/base64"
	"slices"
)

// inlinePictureBytes is the largest picture that stays in its line when a session is carried. A larger one
// becomes an object of the host.
const inlinePictureBytes = 64 << 10

// pictureText is the one form of base64 that can be put back byte for byte: the standard alphabet, padding,
// and no loose bits at the end.
var pictureText = base64.StdEncoding.Strict()

// picture is a large picture of a line.
type picture struct {
	start     int    // where its text begins in the line, after the quote
	text      []byte // the base64 text, a part of the line
	mediaType string
	size      int // of the picture itself
	hash      [sha256.Size]byte
}

// largePictures returns the pictures of a line that become objects, in the order of their places. A picture
// is an object with "type":"image", "data" and "mimeType", at any depth: in a message, in the result
// of a tool, in the details of an extension. When a member comes twice the last one counts, as
// everywhere in a session.
//
// One whose text the encoder of pictureText would write in another way is not returned, because the line
// could not be made again: other alphabets, missing padding, an escape inside the text.
//
// raw is valid JSON. The line is read once from the start to the end, whatever its depth, because a line
// of a checkpoint can have hundreds of megabytes.
func largePictures(raw []byte) []picture {
	// frame is an object or an array that is open at the place at hand.
	type frame struct {
		object bool
		inName bool   // the next string is the name of a member
		name   string // of the member at hand

		image      bool
		mediaType  []byte // nil without one
		start, end int    // of the text of data, without its quotes; end is 0 without one
	}
	var out []picture
	var stack []frame
	for i := 0; i < len(raw); {
		switch c := raw[i]; c {
		case '{', '[':
			stack = append(stack, frame{object: c == '{', inName: c == '{'})
		case '}', ']':
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if f.image && f.mediaType != nil && f.end > 0 {
				if p, ok := largePicture(raw, f.start, f.end); ok {
					p.mediaType = string(f.mediaType)
					out = append(out, p)
				}
			}
		case ',':
			f := &stack[len(stack)-1]
			f.inName = f.object
		case '"':
			end := stringEnd(raw, i)
			if len(stack) == 0 {
				return nil // the line is a string
			}
			f := &stack[len(stack)-1]
			switch {
			case f.inName:
				f.inName = false
				f.name = string(unquote(raw[i:end]))
				switch f.name { // what an earlier member of this name said does not count any more
				case "type":
					f.image = false
				case "mimeType":
					f.mediaType = nil
				case "data":
					f.end = 0
				}
			case !f.object:
			case f.name == "type":
				f.image = string(unquote(raw[i:end])) == "image"
			case f.name == "mimeType":
				f.mediaType = unquote(raw[i:end])
			case f.name == "data":
				f.start, f.end = i+1, end-1
			}
			i = end
			continue
		}
		i++
	}
	// A picture is found where its object ends, so one inside another one came first.
	slices.SortFunc(out, func(a, b picture) int { return a.start - b.start })
	return out
}

// largePicture reads the text raw[start:end]. ok is false for one that stays in the line.
func largePicture(raw []byte, start, end int) (p picture, ok bool) {
	text := raw[start:end:end]
	if base64.StdEncoding.DecodedLen(len(text)) <= inlinePictureBytes {
		return picture{}, false
	}
	data, err := pictureText.AppendDecode(nil, text)
	if err != nil || len(data) <= inlinePictureBytes {
		return picture{}, false
	}
	return picture{start: start, text: text, size: len(data), hash: sha256.Sum256(data)}, true
}

// withoutTexts returns the line without the texts of its pictures; their quotes stay.
func withoutTexts(raw []byte, pictures []picture) []byte {
	if len(pictures) == 0 {
		return raw
	}
	size := len(raw)
	for _, p := range pictures {
		size -= len(p.text)
	}
	out := make([]byte, 0, size)
	last := 0
	for _, p := range pictures {
		out = append(out, raw[last:p.start]...)
		last = p.start + len(p.text)
	}
	return append(out, raw[last:]...)
}
