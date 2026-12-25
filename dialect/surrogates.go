package dialect

import (
	"bytes"
	"unicode/utf16"
	"unicode/utf8"
)

// StripLoneSurrogates returns text without the halves of surrogate pairs that have no other half. It returns text itself
// when there is none. A half is the three bytes that WTF-8 gives it.
//
// Providers refuse a request that holds such a half, so every family sends its texts through this function (GR662). It
// never changes the bytes of text: what it returns is text or a new slice. Two halves that stand together are a pair and
// stay, and so does every other byte, valid UTF-8 or not: AppendJSONString deals with those.
//
// Source: sanitizeSurrogates in packages/ai/src/utils/sanitize-unicode.ts of PI v1.6.0.
func StripLoneSurrogates(text []byte) []byte {
	half := func(at int) (rune, bool) { return surrogate(string(text[at:min(at+3, len(text))])) }
	var out []byte
	done := 0 // text[:done] is in out, or was a half
	for i := 0; ; {
		n := bytes.IndexByte(text[i:], 0xED) // the first byte of every half
		if n < 0 {
			break
		}
		i += n
		first, ok := half(i)
		if !ok {
			i++
			continue
		}
		if second, ok := half(i + 3); ok && utf16.DecodeRune(first, second) != utf8.RuneError {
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
