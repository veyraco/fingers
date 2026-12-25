package anthropic

import (
	"bytes"
	"encoding/json"
	"unicode/utf16"
	"unicode/utf8"
)

// The functions of this file read JSON text where it stands: they return slices of it, allocate nothing and build no
// tree. They find the ends of values and check little more than that, so they read every JSON text rightly and some
// texts that are not JSON too. A raw control character inside a string, which some gateways send, is such a text. None of
// them calls itself, so a deep value costs no stack.

// trim cuts the white space of JSON from the start of b.
func trim(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\n' || b[0] == '\r' || b[0] == '\t') {
		b = b[1:]
	}
	return b
}

// cutValue cuts the first value from b.
func cutValue(b []byte) (value, rest []byte, ok bool) {
	b = trim(b)
	depth := 0
	for i := 0; i < len(b); {
		switch b[i] {
		case '"':
			end := stringEnd(b[i+1:])
			if end < 0 {
				return nil, nil, false
			}
			i += end + 2
		case '{', '[':
			depth++
			i++
		case '}', ']':
			if depth == 0 {
				return nil, nil, false
			}
			depth--
			i++
		case ',', ':', ' ', '\n', '\r', '\t':
			if depth == 0 {
				return nil, nil, false
			}
			i++
		default:
			for i < len(b) && !isDelimiter(b[i]) {
				i++
			}
		}
		if depth == 0 {
			return b[:i], b[i:], true
		}
	}
	return nil, nil, false
}

// isDelimiter reports whether c ends a number or a word.
func isDelimiter(c byte) bool {
	switch c {
	case '"', '{', '}', '[', ']', ',', ':', ' ', '\n', '\r', '\t':
		return true
	}
	return false
}

// stringEnd returns the place of the quote that ends the string whose text b begins with, or -1.
func stringEnd(b []byte) int {
	for i := 0; ; i++ {
		n := bytes.IndexByte(b[i:], '"')
		if n < 0 {
			return -1
		}
		i += n
		escapes := 0
		for escapes < i && b[i-escapes-1] == '\\' {
			escapes++
		}
		if escapes%2 == 0 {
			return i
		}
	}
}

// inside returns the text between the quotes of a string, as it is written. ok is false for another value.
func inside(value []byte) (text []byte, ok bool) {
	if len(value) < 2 || value[0] != '"' {
		return nil, false
	}
	return value[1 : len(value)-1], true
}

// object reads the members of an object one after the other.
type object struct {
	rest  []byte
	begun bool
	done  bool
	bad   bool // the text is not an object, or something is wrong in it
}

// members begins to read the object that raw holds.
func members(raw []byte) object {
	raw = trim(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return object{bad: true}
	}
	return object{rest: raw[1:]}
}

// next returns the next member: the text between the quotes of its name, and its value as it is written. ok is false
// after the last one and when the text is bad.
func (o *object) next() (name, value []byte, ok bool) {
	if o.done || o.bad {
		return nil, nil, false
	}
	b := trim(o.rest)
	if len(b) > 0 && b[0] == '}' {
		o.done, o.bad = true, len(trim(b[1:])) > 0
		return nil, nil, false
	}
	if o.begun {
		if len(b) == 0 || b[0] != ',' {
			o.bad = true
			return nil, nil, false
		}
		b = b[1:]
	}
	o.begun = true
	quoted, b, ok := cutValue(b)
	name, isText := inside(quoted)
	b = trim(b)
	if !ok || !isText || len(b) == 0 || b[0] != ':' {
		o.bad = true
		return nil, nil, false
	}
	value, o.rest, ok = cutValue(b[1:])
	o.bad = !ok
	return name, value, ok
}

// member returns one member of an object as it is written, nil when there is none.
func member(raw []byte, name string) []byte {
	o := members(raw)
	for key, value, ok := o.next(); ok; key, value, ok = o.next() {
		if string(key) == name {
			return value
		}
	}
	return nil
}

// elements returns the elements of an array as they are written. ok is false for another value.
func elements(raw []byte) (list [][]byte, ok bool) {
	b := trim(raw)
	if len(b) == 0 || b[0] != '[' {
		return nil, false
	}
	for b = trim(b[1:]); len(b) > 0 && b[0] != ']'; b = trim(b) {
		if b[0] == ',' {
			b = b[1:]
		}
		var value []byte
		if value, b, ok = cutValue(b); !ok {
			return nil, false
		}
		list = append(list, value)
	}
	return list, len(b) > 0
}

// number reads a whole number that is not negative. A fraction is cut off. ok is false for another value and for a
// number that does not fit.
func number(value []byte) (n uint64, ok bool) {
	for i, c := range value {
		if c < '0' || c > '9' {
			return n, i > 0 && c == '.'
		}
		if n > (1<<64-10)/10 {
			return 0, false
		}
		n = n*10 + uint64(c-'0')
	}
	return n, len(value) > 0
}

// appendUnescaped appends the text that the inside of a JSON string stands for.
//
// Half of a surrogate pair becomes the three bytes that dialect.AppendJSONString reads. The backslash of an escape that
// JSON does not have stays as it is, as in the legacy repair: a model writes the path A:\H now and then.
func appendUnescaped(dst, raw []byte) []byte {
	for {
		n := bytes.IndexByte(raw, '\\')
		if n < 0 || n+1 == len(raw) {
			return append(dst, raw...)
		}
		dst = append(dst, raw[:n]...)
		c := raw[n+1]
		size := 2
		switch c {
		case '"', '\\', '/':
			dst = append(dst, c)
		case 'b':
			dst = append(dst, '\b')
		case 'f':
			dst = append(dst, '\f')
		case 'n':
			dst = append(dst, '\n')
		case 'r':
			dst = append(dst, '\r')
		case 't':
			dst = append(dst, '\t')
		case 'u':
			unit, ok := unicodeEscape(raw[n:])
			if !ok {
				dst = append(dst, '\\')
				size = 1
				break
			}
			size = 6
			if !utf16.IsSurrogate(unit) {
				dst = utf8.AppendRune(dst, unit)
				break
			}
			if second, ok := unicodeEscape(raw[n+6:]); ok && utf16.DecodeRune(unit, second) != utf8.RuneError {
				dst = utf8.AppendRune(dst, utf16.DecodeRune(unit, second))
				size = 12
				break
			}
			dst = append(dst, 0xE0|byte(unit>>12), 0x80|byte(unit>>6)&0x3F, 0x80|byte(unit)&0x3F)
		default:
			dst = append(dst, '\\')
			size = 1
		}
		raw = raw[n+size:]
	}
}

// unicodeEscape reads an escape of the form \u00e9 from the start of raw.
func unicodeEscape(raw []byte) (r rune, ok bool) {
	if len(raw) < 6 || raw[0] != '\\' || raw[1] != 'u' {
		return 0, false
	}
	for _, c := range raw[2:6] {
		switch {
		case '0' <= c && c <= '9':
			c -= '0'
		case 'a' <= c && c <= 'f':
			c -= 'a' - 10
		case 'A' <= c && c <= 'F':
			c -= 'A' - 10
		default:
			return 0, false
		}
		r = r<<4 | rune(c)
	}
	return r, true
}

// appendObject appends the arguments of a tool call as a JSON object. They are what the model wrote, so they can be
// anything: raw control characters and wrong escapes inside strings are repaired as in the legacy code, and what is no
// object even then becomes the empty one. The provider refuses a request with anything else.
func appendObject(dst, raw []byte) []byte {
	raw = trim(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return append(dst, "{}"...)
	}
	if !json.Valid(raw) {
		if raw = repair(raw); !json.Valid(raw) {
			return append(dst, "{}"...)
		}
	}
	if !utf8.Valid(raw) {
		raw = bytes.ToValidUTF8(raw, []byte("\uFFFD"))
	}
	return append(dst, raw...)
}

// repair escapes the raw control characters inside the strings of raw, and the backslashes before a character that no
// escape has.
//
// Source: repairJson in packages/ai/src/utils/json-parse.ts of PI v1.6.0.
func repair(raw []byte) []byte {
	const hex = "0123456789abcdef"
	out := make([]byte, 0, len(raw)+16)
	quoted := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == '"':
			quoted = !quoted
			out = append(out, c)
		case !quoted:
			out = append(out, c)
		case c < ' ':
			out = append(out, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
		case c != '\\':
			out = append(out, c)
		case i+1 < len(raw) && bytes.IndexByte([]byte(`"\/bfnrt`), raw[i+1]) >= 0:
			out = append(out, c, raw[i+1])
			i++
		default:
			if _, ok := unicodeEscape(raw[i:]); !ok {
				out = append(out, c)
			}
			out = append(out, c)
		}
	}
	return out
}
