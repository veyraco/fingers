package openaichat

import (
	"bytes"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// The texts of legacy/ts/packages/ai/src/api/openai-completions.ts (convertMessages) that conformance/texts does not
// hold. The recorded request bodies hold them.
const (
	seeImage     = "(see attached image)"
	noToolOutput = "(no tool output)"
	attached     = "Attached image(s) from tool result:"
)

// stripLoneSurrogates returns text without the halves of surrogate pairs that have no other half, and text itself when
// it holds none. Providers refuse a request with such a half. In a Go string a half stands as the three bytes that
// dialect.AppendJSONString describes.
//
// The family anthropic_messages has the same function with the same table test.
func stripLoneSurrogates(text []byte) []byte {
	var out []byte
	done := 0 // text[:done] is in out, or was a half
	for i := 0; i < len(text); {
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
		out = append(out, text[done:i]...)
		i += 3
		done = i
	}
	if done == 0 {
		return text
	}
	return append(out, text[done:]...)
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
		return r != '\uFEFF' && (!unicode.IsSpace(r) || r == '\u0085')
	}) < 0
}

// maxCallID is the longest id of a tool call that the format allows, in characters.
const maxCallID = 40

// callID returns the id under which a tool call and its result are sent. It is a pure function of the id, so both
// sides of a call always agree.
//
//   - An id of two parts, "<call>|<item>", comes from another format of the same vendor. It becomes one word.
//   - An id that is longer than the format allows is cut and gets a hash of the whole id, so two calls whose ids begin
//     alike stay two calls.
//   - Every other id stays as it is, whatever characters it has.
func callID(id string) string {
	call, item, two := strings.Cut(id, "|")
	switch {
	case two:
		call, item = wordOf(call), wordOf(item)
		if item != "" {
			item = "_" + item
		}
		if len(call)+len(item) <= maxCallID {
			return call + item
		}
	case len(utf16.Encode([]rune(id))) <= maxCallID:
		return id
	default:
		call = wordOf(id)
	}
	hash := shortHash(id)
	hash = hash[:min(len(hash), 8)]
	return call[:min(len(call), maxCallID-1-len(hash))] + "_" + hash
}

// wordOf replaces every character that an id must not have with "_", one for each UTF-16 unit.
func wordOf(id string) string {
	var out strings.Builder
	for _, r := range id {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9', r == '_', r == '-':
			out.WriteRune(r)
		case r > 0xFFFF:
			out.WriteString("__")
		default:
			out.WriteByte('_')
		}
	}
	return out.String()
}

// shortHash is the hash of legacy/ts/packages/ai/src/utils/hash.ts. The ids in stored requests were made with it.
func shortHash(text string) string {
	h1, h2 := uint32(0xdeadbeef), uint32(0x41c6ce57)
	for _, unit := range utf16.Encode([]rune(text)) {
		h1 = (h1 ^ uint32(unit)) * 2654435761
		h2 = (h2 ^ uint32(unit)) * 1597334677
	}
	h1 = (h1^h1>>16)*2246822507 ^ (h2^h2>>13)*3266489909
	h2 = (h2^h2>>16)*2246822507 ^ (h1^h1>>13)*3266489909
	return strconv.FormatUint(uint64(h2), 36) + strconv.FormatUint(uint64(h1), 36)
}
