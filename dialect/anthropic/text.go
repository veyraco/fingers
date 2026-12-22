package anthropic

import (
	"bytes"
	_ "embed" // for the two files below
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
)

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

// surrogate reports whether text begins with half of a surrogate pair, which stands in three bytes. callID counts it as
// one character.
func surrogate(text string) bool {
	return len(text) >= 3 && text[0] == 0xED && text[1]&0xE0 == 0xA0 && text[2]&0xC0 == 0x80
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
			if surrogate(id[i:]) {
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
