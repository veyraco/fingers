package session

import (
	"bytes"
	"encoding/json"
	"iter"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// The functions of this file look into JSON text without decoding it, for three reasons
// that encoding/json does not serve:
//
//   - a signature or the arguments of a tool call must keep their bytes, and a line of an old
//     file is changed at one place without touching the rest of it;
//   - the names of members are compared exactly, as the program that wrote the file does.
//     encoding/json also takes "ID" for "id";
//   - half of a surrogate pair, which JavaScript can write, is kept and not replaced.
//
// All of them want valid JSON (json.Valid) and give back parts of the text they got.

// jsonSpace is the white space of JSON.
const jsonSpace = " \t\r\n"

// field is one member of a JSON object.
type field struct {
	name  string
	value []byte // the text of the value
	key   int    // where the name begins in the object's text
	start int    // where the value begins
	end   int    // just after the value
}

// isObject reports whether valid JSON is an object.
func isObject(raw []byte) bool { return firstByte(raw) == '{' }

// isArray reports whether valid JSON is an array.
func isArray(raw []byte) bool { return firstByte(raw) == '[' }

// isString reports whether valid JSON is a string.
func isString(raw []byte) bool { return firstByte(raw) == '"' }

// isNull reports whether a value is missing or null.
func isNull(raw []byte) bool { return len(raw) == 0 || firstByte(raw) == 'n' }

// isTrue reports whether a value is true.
func isTrue(raw []byte) bool { return firstByte(raw) == 't' }

// firstByte returns the first byte that is not white space, or 0.
func firstByte(raw []byte) byte {
	if i := skipSpace(raw, 0); i < len(raw) {
		return raw[i]
	}
	return 0
}

// fields yields the members of an object in their order; anything else has none. A name can
// come twice, and then the last one counts, as in JavaScript.
func fields(raw []byte) iter.Seq[field] {
	return func(yield func(field) bool) {
		if !isObject(raw) {
			return
		}
		i := skipSpace(raw, 0) + 1
		for {
			i = skipSpace(raw, i)
			switch raw[i] {
			case '}':
				return
			case ',':
				i = skipSpace(raw, i+1)
			}
			f := field{key: i}
			i = valueEnd(raw, i)
			f.name = string(unquote(raw[f.key:i]))
			f.start = skipSpace(raw, skipSpace(raw, i)+1) // over the colon
			f.end = valueEnd(raw, f.start)
			f.value = raw[f.start:f.end:f.end]
			i = f.end
			if !yield(f) {
				return
			}
		}
	}
}

// elements yields the values of an array in their order; anything else has none.
func elements(raw []byte) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		if !isArray(raw) {
			return
		}
		i := skipSpace(raw, 0) + 1
		for {
			i = skipSpace(raw, i)
			switch raw[i] {
			case ']':
				return
			case ',':
				i = skipSpace(raw, i+1)
			}
			end := valueEnd(raw, i)
			if !yield(raw[i:end:end]) {
				return
			}
			i = end
		}
	}
}

// member returns the value of a member of an object, or nil when it has none of that name.
func member(raw []byte, name string) []byte {
	var value []byte
	for f := range fields(raw) {
		if f.name == name {
			value = f.value
		}
	}
	return value
}

// skipSpace returns the first place from i on that is not white space.
func skipSpace(raw []byte, i int) int {
	for i < len(raw) && strings.IndexByte(jsonSpace, raw[i]) >= 0 {
		i++
	}
	return i
}

// valueEnd returns the place just after the value that begins at i.
func valueEnd(raw []byte, i int) int {
	switch raw[i] {
	case '"':
		return stringEnd(raw, i)
	case '{', '[':
		depth := 0
		for {
			switch raw[i] {
			case '"':
				i = stringEnd(raw, i)
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1
				}
			}
			i++
		}
	default: // a number, true, false or null
		for i < len(raw) && strings.IndexByte(jsonSpace+",]}", raw[i]) < 0 {
			i++
		}
		return i
	}
}

// stringEnd returns the place just after the string whose opening quote is at i. It looks for
// quotes only, because a string can be an image of several megabytes.
func stringEnd(raw []byte, i int) int {
	i++
	for {
		i += bytes.IndexByte(raw[i:], '"')
		escapes := 0
		for raw[i-1-escapes] == '\\' {
			escapes++
		}
		i++
		if escapes%2 == 0 {
			return i
		}
	}
}

// unquote returns the text of a JSON string; anything else gives nil. Without an escape the
// result is a part of raw and must not be changed.
//
// Half of a surrogate pair comes back as the three bytes that UTF-8 would use for it if it
// allowed that. The request families take such bytes out of what a model reads.
func unquote(raw []byte) []byte {
	if !isString(raw) {
		return nil
	}
	s := raw[1 : len(raw)-1]
	if !utf8.Valid(s) {
		s = bytes.ToValidUTF8(s, []byte(string(utf8.RuneError)))
	}
	i := bytes.IndexByte(s, '\\')
	if i < 0 {
		return s[:len(s):len(s)]
	}
	out := append(make([]byte, 0, len(s)), s[:i]...)
	for i < len(s) {
		if s[i] != '\\' {
			n := bytes.IndexByte(s[i:], '\\')
			if n < 0 {
				n = len(s) - i
			}
			out = append(out, s[i:i+n]...)
			i += n
			continue
		}
		escape := s[i+1]
		i += 2
		switch escape {
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			r := hexRune(s[i : i+4])
			i += 4
			if utf16.IsSurrogate(r) && i+6 <= len(s) && s[i] == '\\' && s[i+1] == 'u' {
				if pair := utf16.DecodeRune(r, hexRune(s[i+2:i+6])); pair != utf8.RuneError {
					r = pair
					i += 6
				}
			}
			if utf16.IsSurrogate(r) {
				out = append(out, 0xE0|byte(r>>12), 0x80|byte(r>>6)&0x3F, 0x80|byte(r)&0x3F)
			} else {
				out = utf8.AppendRune(out, r)
			}
		default: // a quote, a backslash or a slash
			out = append(out, escape)
		}
	}
	return out
}

// hexRune reads the four digits of an escape.
func hexRune(digits []byte) rune {
	n, _ := strconv.ParseUint(string(digits), 16, 16) // four hexadecimal digits in valid JSON
	return rune(n)
}

// setMember returns the object with the member name set to value, which is JSON text. A member
// that is there keeps its place; a new one goes to the end. Every other byte stays.
func setMember(raw []byte, name, value string) []byte {
	out := make([]byte, 0, len(raw)+len(name)+len(value)+4)
	last, members, found := 0, 0, false
	for f := range fields(raw) {
		members++
		if f.name == name {
			out = append(append(out, raw[last:f.start]...), value...)
			last, found = f.end, true
		}
	}
	if !found {
		last = bytes.LastIndexByte(raw, '}')
		out = append(out, raw[:last]...)
		if members > 0 {
			out = append(out, ',')
		}
		out = append(out, '"')
		out = append(append(out, name...), `":`...)
		out = append(out, value...)
	}
	return append(out, raw[last:]...)
}

// dropMember returns the object without the member name. Every other byte stays.
func dropMember(raw []byte, name string) []byte {
	for {
		from, to := -1, 0
		for f := range fields(raw) {
			if f.name == name {
				from, to = f.key, f.end
				break
			}
		}
		if from < 0 {
			return raw
		}
		if next := skipSpace(raw, to); raw[next] == ',' {
			to = next + 1
		} else if head := bytes.TrimRight(raw[:from], jsonSpace); head[len(head)-1] == ',' {
			from = len(head) - 1
		}
		raw = slices.Concat(raw[:from], raw[to:])
	}
}

// encode writes a value as JSON on one line. It is for lines this package writes itself; a line
// that was read is never encoded again.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
