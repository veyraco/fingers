package policy

import (
	"encoding/json"
	"slices"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
)

// jsonValue is a parsed JSON value that can be written again with exactly the bytes of
// JSON.stringify(JSON.parse(text)) of JavaScript (GR622): the text to summarize shows the
// arguments of a call in that form (conformance/texts/compaction/serialize_argument.txt).
//
// Neither encoding/json nor core.CanonicalJSON gives those bytes: both sort the members, the
// first escapes more characters, the second refuses half of a surrogate pair.
type jsonValue struct {
	token   []byte       // a string, a number or a word, as it stands in the source
	isArray bool         // members holds the elements, without names
	members []jsonMember // in the order JavaScript goes through them
}

// jsonMember is one member of an object, or one element of an array.
type jsonMember struct {
	name  string
	value jsonValue
}

// parseJSON parses one JSON value. ok is false when raw is not JSON.
func parseJSON(raw []byte) (v jsonValue, ok bool) {
	if !json.Valid(raw) { // also bounds the depth
		return jsonValue{}, false
	}
	p := jsonParser{raw: raw}
	return p.value(), true
}

// isObject reports whether the value is an object.
func (v *jsonValue) isObject() bool { return v.token == nil && !v.isArray }

// jsonParser goes over text that is known to be valid JSON.
type jsonParser struct {
	raw []byte
	at  int
}

// next returns the next byte that is not white space, without passing it.
func (p *jsonParser) next() byte {
	for {
		switch c := p.raw[p.at]; c {
		case ' ', '\t', '\n', '\r':
			p.at++
		default:
			return c
		}
	}
}

func (p *jsonParser) value() jsonValue {
	switch c := p.next(); c {
	case '{':
		return p.object()
	case '[':
		return p.array()
	case '"':
		return jsonValue{token: p.str()}
	default:
		from := p.at
		for p.at < len(p.raw) && !isDelimiter(p.raw[p.at]) {
			p.at++
		}
		return jsonValue{token: p.raw[from:p.at]}
	}
}

// isDelimiter reports whether c ends a number or a word.
func isDelimiter(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', ',', ']', '}':
		return true
	}
	return false
}

// str returns the string at the current place, quotes included, and passes it.
func (p *jsonParser) str() []byte {
	from := p.at
	for p.at++; p.raw[p.at] != '"'; p.at++ {
		if p.raw[p.at] == '\\' {
			p.at++
		}
	}
	p.at++
	return p.raw[from:p.at]
}

func (p *jsonParser) array() jsonValue {
	v := jsonValue{isArray: true}
	p.at++
	for {
		switch p.next() {
		case ']':
			p.at++
			return v
		case ',':
			p.at++
		default:
			v.members = append(v.members, jsonMember{value: p.value()})
		}
	}
}

// object reads an object as JavaScript keeps it: a name that comes twice stays at its first
// place with its last value, and names that are array indexes come first, in rising order.
func (p *jsonParser) object() jsonValue {
	var v jsonValue
	var places map[string]int
	indexes := 0
	p.at++
	for {
		switch p.next() {
		case '}':
			p.at++
			if indexes > 0 {
				slices.SortStableFunc(v.members, func(a, b jsonMember) int {
					return arrayIndex(a.name) - arrayIndex(b.name)
				})
			}
			return v
		case ',':
			p.at++
		default:
			name := string(unquote(p.str()))
			p.next()
			p.at++ // the colon
			value := p.value()
			if at, twice := places[name]; twice {
				v.members[at].value = value
				continue
			}
			if places == nil {
				places = make(map[string]int)
			}
			places[name] = len(v.members)
			v.members = append(v.members, jsonMember{name, value})
			if arrayIndex(name) != noIndex {
				indexes++
			}
		}
	}
}

// noIndex is the rank of a name that is no array index: behind every one that is.
const noIndex = 1<<32 - 1

// arrayIndex returns the number a name stands for when JavaScript takes it for an array index
// (a whole number below 2^32-1, written without leading zeros), and noIndex for other names.
func arrayIndex(name string) int {
	if name == "" || len(name) > 10 || name[0] == '0' && len(name) > 1 {
		return noIndex
	}
	for i := range len(name) {
		if name[i] < '0' || name[i] > '9' {
			return noIndex
		}
	}
	n, err := strconv.ParseUint(name, 10, 64)
	if err != nil {
		return noIndex
	}
	return int(min(n, noIndex))
}

// appendTo appends the value as JavaScript writes it.
func (v *jsonValue) appendTo(dst []byte) []byte {
	if v.token != nil {
		return appendToken(dst, v.token)
	}
	first, last := byte('{'), byte('}')
	if v.isArray {
		first, last = '[', ']'
	}
	dst = append(dst, first)
	for i := range v.members {
		if i > 0 {
			dst = append(dst, ',')
		}
		if !v.isArray {
			dst = append(dialect.AppendJSONString(dst, v.members[i].name), ':')
		}
		dst = v.members[i].value.appendTo(dst)
	}
	return append(dst, last)
}

// appendToken appends a string, a number or a word.
func appendToken(dst, token []byte) []byte {
	switch c := token[0]; {
	case c == '"':
		return dialect.AppendJSONString(dst, string(unquote(token)))
	case c == '-' || c >= '0' && c <= '9':
		// Canonical JSON writes numbers as JavaScript does.
		number, err := core.CanonicalJSON(token)
		if err != nil { // too large for a float64: infinite in JavaScript, which it writes as null
			return append(dst, "null"...)
		}
		return append(dst, number...)
	default:
		return append(dst, token...)
	}
}

// unquote returns the text of a JSON string. Half of a surrogate pair comes back as the three
// bytes that dialect.AppendJSONString knows it by.
func unquote(token []byte) []byte {
	s := token[1 : len(token)-1]
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		if s[i] != '\\' {
			out = append(out, s[i])
			i++
			continue
		}
		c := s[i+1]
		i += 2
		switch c {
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
		default: // a quote, a slash or a backslash
			out = append(out, c)
		}
	}
	return out
}

// hexRune returns the number that four hexadecimal digits stand for.
func hexRune(digits []byte) rune {
	n, _ := strconv.ParseUint(string(digits), 16, 16)
	return rune(n)
}
