package openaichat

import (
	"bytes"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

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

// shortHash is the hash of packages/ai/src/utils/hash.ts of PI v1.6.0. The ids in stored requests were made with it.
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
