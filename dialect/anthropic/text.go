package anthropic

import (
	"bytes"
	_ "embed" // for the two files below
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
)

// seeImage stands before the images of a tool result without a text. It is written in convertContentBlocks of
// legacy/ts/packages/ai/src/api/anthropic-messages.ts; conformance/texts does not hold it, the recorded request bodies do.
const seeImage = "(see attached image)"

// How a later system message names the section it changes. The files are copies of those in conformance/texts/prompt/,
// because an embedded file cannot lie outside its module; a test compares them. dialect/texts holds no copy yet.
var (
	//go:embed section_updated.txt
	sectionUpdated string
	//go:embed section_removed.txt
	sectionRemoved string
)

// fill puts values into the placeholders of a text, once and without reading the result again. pairs are the name of a
// placeholder and its value, in turn.
func fill(text string, pairs ...string) string {
	for i := 0; i < len(pairs); i += 2 {
		pairs[i] = "{{" + pairs[i] + "}}"
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// appendString appends text as a JSON string.
func appendString(dst, text []byte) []byte { return dialect.AppendJSONString(dst, string(text)) }

// stripLoneSurrogates returns text without the halves of surrogate pairs that have no other half, and text itself when
// it holds none. The provider refuses a request with such a half. In a Go string a half stands as the three bytes that
// dialect.AppendJSONString describes.
//
// The family openai_chat has the same function with the same table test.
func stripLoneSurrogates(text []byte) []byte {
	var out []byte
	kept := 0 // text[:kept] is in out, or was a half
	for i := 0; ; {
		n := bytes.IndexByte(text[i:], 0xED) // the first byte of every half
		if n < 0 {
			break
		}
		i += n
		half, ok := surrogate(text[i:])
		if !ok {
			i++
			continue
		}
		if second, ok := surrogate(text[i+3:]); ok && utf16.DecodeRune(half, second) != utf8.RuneError {
			i += 6
			continue
		}
		out = append(out, text[kept:i]...)
		i += 3
		kept = i
	}
	if kept == 0 {
		return text
	}
	return append(out, text[kept:]...)
}

// surrogate reads half of a surrogate pair from the start of text.
func surrogate(text []byte) (rune, bool) {
	if len(text) < 3 || text[0] != 0xED || text[1]&0xE0 != 0xA0 || text[2]&0xC0 != 0x80 {
		return 0, false
	}
	return 0xD000 | rune(text[1]&0x3F)<<6 | rune(text[2]&0x3F), true
}

// blank reports whether text holds nothing but white space, by the rule of trim in JavaScript.
func blank(text []byte) bool {
	return bytes.IndexFunc(text, func(r rune) bool {
		return r != '\uFEFF' && (r == '\u0085' || !unicode.IsSpace(r))
	}) < 0
}

// maxCallID is the longest id of a tool call that the format allows.
const maxCallID = 64

// callID returns the id under which a tool call and its result are sent. A character that the format does not allow
// becomes "_", one for each UTF-16 unit, and the id is cut. It is a pure function of the id, so both sides of a call
// always agree.
func callID(id string) string {
	out := make([]byte, 0, maxCallID)
	for i := 0; i < len(id) && len(out) < maxCallID; {
		c := id[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '_', c == '-':
			out = append(out, c)
			i++
			continue
		case c < utf8.RuneSelf:
			i++
		default:
			r, size := utf8.DecodeRuneInString(id[i:])
			if _, half := surrogate([]byte(id[i:min(len(id), i+3)])); half {
				size = 3
			}
			if r > 0xFFFF && len(out)+1 < maxCallID {
				out = append(out, '_')
			}
			i += size
		}
		out = append(out, '_')
	}
	return string(out)
}
