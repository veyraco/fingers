package dialect

import (
	"slices"
	"unicode/utf16"
	"unicode/utf8"
)

// AppendJSONString appends s to dst as a JSON string, quotes included, with exactly the bytes that JSON.stringify of
// JavaScript writes. Every string a family writes goes through it, because one other byte in a request empties the
// provider's cache (GR622, FG18). encoding/json writes other bytes: it escapes <, >, &, U+2028 and U+2029.
//
//   - The quote, the backslash and the control characters below U+0020 are escaped: in the short form where JSON has
//     one, else as \u00xx in lower case. Everything else, U+007F, U+2028 and U+2029 included, is written as it is.
//   - Half of a surrogate pair, which text from JavaScript can hold, stands in s as the three bytes UTF-8 would use
//     for it if it allowed that (0xED 0xA0 0x80 to 0xED 0xBF 0xBF). It is written as \udxxx in lower case. Two halves
//     that follow each other and make a pair are written as the character they make.
//   - Any other byte that is not UTF-8 is written as U+FFFD, one for each byte. JavaScript has no such strings.
func AppendJSONString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = slices.Grow(dst, len(s)+2)
	dst = append(dst, '"')
	done := 0 // s[:done] is written
	for i := 0; i < len(s); {
		if c := s[i]; c < utf8.RuneSelf {
			if c >= ' ' && c != '"' && c != '\\' {
				i++
				continue
			}
			dst = append(dst, s[done:i]...)
			switch c {
			case '"', '\\':
				dst = append(dst, '\\', c)
			case '\b':
				dst = append(dst, `\b`...)
			case '\t':
				dst = append(dst, `\t`...)
			case '\n':
				dst = append(dst, `\n`...)
			case '\f':
				dst = append(dst, `\f`...)
			case '\r':
				dst = append(dst, `\r`...)
			default:
				dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
			}
			i++
			done = i
			continue
		}
		if r, size := utf8.DecodeRuneInString(s[i:]); r != utf8.RuneError || size > 1 {
			i += size
			continue
		}
		dst = append(dst, s[done:i]...)
		if half, ok := surrogate(s[i:]); !ok {
			dst = utf8.AppendRune(dst, utf8.RuneError)
			i++
		} else if second, _ := surrogate(s[i+3:]); utf16.DecodeRune(half, second) != utf8.RuneError {
			dst = utf8.AppendRune(dst, utf16.DecodeRune(half, second))
			i += 6
		} else {
			dst = append(dst, '\\', 'u', 'd', hex[half>>8&0xf], hex[half>>4&0xf], hex[half&0xf])
			i += 3
		}
		done = i
	}
	dst = append(dst, s[done:]...)
	return append(dst, '"')
}

// AppendJSONStrings appends list to dst as a JSON array of strings, each written by AppendJSONString (GR622).
func AppendJSONStrings(dst []byte, list []string) []byte {
	dst = append(dst, '[')
	for i, s := range list {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = AppendJSONString(dst, s)
	}
	return append(dst, ']')
}

// surrogate reads half of a surrogate pair, written in three bytes, from the start of s.
func surrogate(s string) (half rune, ok bool) {
	if len(s) < 3 || s[0] != 0xED || s[1]&0xE0 != 0xA0 || s[2]&0xC0 != 0x80 {
		return 0, false
	}
	return 0xD000 | rune(s[1]&0x3F)<<6 | rune(s[2]&0x3F), true
}
