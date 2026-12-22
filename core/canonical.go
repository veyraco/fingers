package core

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"
)

// maxJSONDepth is how deeply arrays and objects may be nested in tool arguments.
// It bounds the recursion of the parser; real arguments nest a handful of levels.
const maxJSONDepth = 512

// CanonicalJSON returns raw in the canonical form of RFC 8785 (JSON Canonicalization
// Scheme): no white space, object members sorted by their names as UTF-16 code units,
// strings with the shortest escapes, numbers written the way ECMAScript writes a
// double. Two argument texts with the same meaning give the same bytes, which is what
// makes the tool digest of FG32 stable.
//
// The input must be one JSON value (RFC 8259) in valid UTF-8. It is refused, with an
// error that wraps ErrBadJSON, when it is not, when an object names a member twice,
// when a string holds a lone surrogate, when a number is outside the range of a
// double, or when it nests deeper than 512 levels.
//
// Numbers are read as IEEE 754 doubles, as RFC 8785 requires: integers above 2^53
// lose their last digits. A tool that needs such a number must take it as a string.
func CanonicalJSON(raw []byte) ([]byte, error) {
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("%w: not valid UTF-8", ErrBadJSON)
	}
	p := jsonParser{src: raw}
	p.space()
	v, err := p.value(0)
	if err != nil {
		return nil, err
	}
	p.space()
	if p.pos != len(p.src) {
		return nil, p.fail("text after the value")
	}
	return appendCanonical(make([]byte, 0, len(raw)), &v), nil
}

// jsonKind is the kind of a parsed JSON value.
type jsonKind uint8

const (
	jsonNull jsonKind = iota
	jsonTrue
	jsonFalse
	jsonNumber
	jsonString
	jsonArray
	jsonObject
)

// jsonNode is one parsed JSON value.
type jsonNode struct {
	kind    jsonKind
	number  float64      // jsonNumber
	text    string       // jsonString, decoded
	items   []jsonNode   // jsonArray
	members []jsonMember // jsonObject, sorted by name
}

// jsonMember is one member of a parsed object.
type jsonMember struct {
	name  string
	value jsonNode
}

// jsonParser reads one JSON text strictly as RFC 8259 defines it.
type jsonParser struct {
	src []byte
	pos int
}

// fail returns an error that names the place where the text stops being acceptable.
// It never quotes the text: arguments may hold private data.
func (p *jsonParser) fail(what string) error {
	return fmt.Errorf("%w: %s at byte %d", ErrBadJSON, what, p.pos)
}

// space skips white space.
func (p *jsonParser) space() {
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

// value reads the value that starts at p.pos.
func (p *jsonParser) value(depth int) (jsonNode, error) {
	if p.pos >= len(p.src) {
		return jsonNode{}, p.fail("unexpected end")
	}
	c := p.src[p.pos]
	switch {
	case c == '{':
		return p.object(depth)
	case c == '[':
		return p.array(depth)
	case c == '"':
		s, err := p.str()
		return jsonNode{kind: jsonString, text: s}, err
	case c == '-' || (c >= '0' && c <= '9'):
		return p.number()
	case c == 't':
		return p.literal("true", jsonTrue)
	case c == 'f':
		return p.literal("false", jsonFalse)
	case c == 'n':
		return p.literal("null", jsonNull)
	}
	return jsonNode{}, p.fail("unexpected character")
}

// literal reads true, false or null.
func (p *jsonParser) literal(word string, kind jsonKind) (jsonNode, error) {
	if len(p.src)-p.pos < len(word) || string(p.src[p.pos:p.pos+len(word)]) != word {
		return jsonNode{}, p.fail("unknown literal")
	}
	p.pos += len(word)
	return jsonNode{kind: kind}, nil
}

// array reads an array; p.pos is at its opening bracket.
func (p *jsonParser) array(depth int) (jsonNode, error) {
	if depth >= maxJSONDepth {
		return jsonNode{}, p.fail("nested too deeply")
	}
	p.pos++
	node := jsonNode{kind: jsonArray}
	p.space()
	if p.pos < len(p.src) && p.src[p.pos] == ']' {
		p.pos++
		return node, nil
	}
	for {
		p.space()
		v, err := p.value(depth + 1)
		if err != nil {
			return jsonNode{}, err
		}
		node.items = append(node.items, v)
		p.space()
		if p.pos >= len(p.src) {
			return jsonNode{}, p.fail("unexpected end in an array")
		}
		switch p.src[p.pos] {
		case ',':
			p.pos++
		case ']':
			p.pos++
			return node, nil
		default:
			return jsonNode{}, p.fail("expected a comma or the end of the array")
		}
	}
}

// object reads an object; p.pos is at its opening brace. The members come back sorted.
func (p *jsonParser) object(depth int) (jsonNode, error) {
	if depth >= maxJSONDepth {
		return jsonNode{}, p.fail("nested too deeply")
	}
	p.pos++
	node := jsonNode{kind: jsonObject}
	p.space()
	if p.pos < len(p.src) && p.src[p.pos] == '}' {
		p.pos++
		return node, nil
	}
	for {
		p.space()
		if p.pos >= len(p.src) || p.src[p.pos] != '"' {
			return jsonNode{}, p.fail("expected a member name")
		}
		name, err := p.str()
		if err != nil {
			return jsonNode{}, err
		}
		p.space()
		if p.pos >= len(p.src) || p.src[p.pos] != ':' {
			return jsonNode{}, p.fail("expected a colon after a member name")
		}
		p.pos++
		p.space()
		v, err := p.value(depth + 1)
		if err != nil {
			return jsonNode{}, err
		}
		node.members = append(node.members, jsonMember{name: name, value: v})
		p.space()
		if p.pos >= len(p.src) {
			return jsonNode{}, p.fail("unexpected end in an object")
		}
		switch p.src[p.pos] {
		case ',':
			p.pos++
		case '}':
			p.pos++
			slices.SortFunc(node.members, func(a, b jsonMember) int {
				return compareUTF16(a.name, b.name)
			})
			for i := 1; i < len(node.members); i++ {
				if node.members[i-1].name == node.members[i].name {
					return jsonNode{}, p.fail("a member name appears twice in the object that ends")
				}
			}
			return node, nil
		default:
			return jsonNode{}, p.fail("expected a comma or the end of the object")
		}
	}
}

// str reads a string; p.pos is at its opening quote. It returns the decoded value.
func (p *jsonParser) str() (string, error) {
	p.pos++
	start := p.pos
	// Most strings hold no escape: they are taken as they stand.
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == '"' {
			s := string(p.src[start:p.pos])
			p.pos++
			return s, nil
		}
		if c == '\\' {
			break
		}
		if c < 0x20 {
			return "", p.fail("control character in a string")
		}
		p.pos++
	}
	buf := append([]byte(nil), p.src[start:p.pos]...)
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == '"':
			p.pos++
			return string(buf), nil
		case c < 0x20:
			return "", p.fail("control character in a string")
		case c != '\\':
			buf = append(buf, c)
			p.pos++
		default:
			p.pos++
			if p.pos >= len(p.src) {
				return "", p.fail("unexpected end in a string")
			}
			esc := p.src[p.pos]
			p.pos++
			switch esc {
			case '"', '\\', '/':
				buf = append(buf, esc)
			case 'b':
				buf = append(buf, '\b')
			case 'f':
				buf = append(buf, '\f')
			case 'n':
				buf = append(buf, '\n')
			case 'r':
				buf = append(buf, '\r')
			case 't':
				buf = append(buf, '\t')
			case 'u':
				r, err := p.escapedRune()
				if err != nil {
					return "", err
				}
				buf = utf8.AppendRune(buf, r)
			default:
				return "", p.fail("unknown escape in a string")
			}
		}
	}
	return "", p.fail("unexpected end in a string")
}

// escapedRune reads the four digits of a \u escape, and the low half when the first
// is a high surrogate; p.pos is after "\u". A lone surrogate is refused (RFC 8785
// section 3.2.2.2 by way of I-JSON).
func (p *jsonParser) escapedRune() (rune, error) {
	u, ok := p.hex4()
	if !ok {
		return 0, p.fail("bad \\u escape in a string")
	}
	switch {
	case u >= 0xDC00 && u <= 0xDFFF:
		return 0, p.fail("lone low surrogate in a string")
	case u >= 0xD800 && u <= 0xDBFF:
		if p.pos+1 < len(p.src) && p.src[p.pos] == '\\' && p.src[p.pos+1] == 'u' {
			p.pos += 2
			low, ok := p.hex4()
			if ok && low >= 0xDC00 && low <= 0xDFFF {
				return 0x10000 + (u-0xD800)<<10 + (low - 0xDC00), nil
			}
		}
		return 0, p.fail("lone high surrogate in a string")
	}
	return u, nil
}

// hex4 reads four hexadecimal digits of either case.
func (p *jsonParser) hex4() (rune, bool) {
	if len(p.src)-p.pos < 4 {
		return 0, false
	}
	var u rune
	for _, c := range p.src[p.pos : p.pos+4] {
		var d byte
		switch {
		case c >= '0' && c <= '9':
			d = c - '0'
		case c >= 'a' && c <= 'f':
			d = c - 'a' + 10
		case c >= 'A' && c <= 'F':
			d = c - 'A' + 10
		default:
			return 0, false
		}
		u = u<<4 | rune(d)
	}
	p.pos += 4
	return u, true
}

// number reads a number; p.pos is at its first byte.
func (p *jsonParser) number() (jsonNode, error) {
	start := p.pos
	if p.src[p.pos] == '-' {
		p.pos++
	}
	switch {
	case p.pos < len(p.src) && p.src[p.pos] == '0':
		p.pos++
	case p.pos < len(p.src) && p.src[p.pos] >= '1' && p.src[p.pos] <= '9':
		p.digits()
	default:
		return jsonNode{}, p.fail("bad number")
	}
	if p.pos < len(p.src) && p.src[p.pos] == '.' {
		p.pos++
		if p.digits() == 0 {
			return jsonNode{}, p.fail("bad number: no digit after the point")
		}
	}
	if p.pos < len(p.src) && (p.src[p.pos] == 'e' || p.src[p.pos] == 'E') {
		p.pos++
		if p.pos < len(p.src) && (p.src[p.pos] == '+' || p.src[p.pos] == '-') {
			p.pos++
		}
		if p.digits() == 0 {
			return jsonNode{}, p.fail("bad number: no digit in the exponent")
		}
	}
	f, err := strconv.ParseFloat(string(p.src[start:p.pos]), 64)
	if err != nil {
		return jsonNode{}, p.fail("number outside the range of a double")
	}
	return jsonNode{kind: jsonNumber, number: f}, nil
}

// digits skips decimal digits and returns how many there were.
func (p *jsonParser) digits() int {
	n := 0
	for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
		p.pos++
		n++
	}
	return n
}

// appendCanonical appends the canonical form of n to dst.
func appendCanonical(dst []byte, n *jsonNode) []byte {
	switch n.kind {
	case jsonNull:
		return append(dst, "null"...)
	case jsonTrue:
		return append(dst, "true"...)
	case jsonFalse:
		return append(dst, "false"...)
	case jsonNumber:
		return appendCanonicalNumber(dst, n.number)
	case jsonString:
		return appendCanonicalString(dst, n.text)
	case jsonArray:
		dst = append(dst, '[')
		for i := range n.items {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = appendCanonical(dst, &n.items[i])
		}
		return append(dst, ']')
	default:
		dst = append(dst, '{')
		for i := range n.members {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = appendCanonicalString(dst, n.members[i].name)
			dst = append(dst, ':')
			dst = appendCanonical(dst, &n.members[i].value)
		}
		return append(dst, '}')
	}
}

// appendCanonicalNumber writes a double the way ECMAScript's Number::toString does
// (RFC 8785 section 3.2.2.3): zero is "0"; values from 1e-6 up to but not including
// 1e21 are written without an exponent; all others as d.ddde±x. In both forms the
// digits are the shortest that read back as the same double.
func appendCanonicalNumber(dst []byte, f float64) []byte {
	if f == 0 {
		return append(dst, '0') // also minus zero
	}
	if f < 0 {
		dst = append(dst, '-')
		f = -f
	}
	if f >= 1e-6 && f < 1e21 {
		return strconv.AppendFloat(dst, f, 'f', -1, 64)
	}
	start := len(dst)
	dst = strconv.AppendFloat(dst, f, 'e', -1, 64)
	// Go writes at least two digits of exponent ("1e-07"); ECMAScript writes "1e-7".
	if e := bytes.IndexByte(dst[start:], 'e'); e >= 0 {
		first := start + e + 2 // after "e" and the sign
		if first+1 < len(dst) && dst[first] == '0' {
			dst = append(dst[:first], dst[first+1:]...)
		}
	}
	return dst
}

// appendCanonicalString writes a string with the escapes of RFC 8785 section 3.2.2.2:
// the two-character escapes for backspace, tab, new line, form feed, carriage return,
// quote and backslash; \u00xx in lower case for the other control characters; every
// other character as it is.
func appendCanonicalString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\t':
			dst = append(dst, '\\', 't')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\r':
			dst = append(dst, '\\', 'r')
		default:
			if c < 0x20 {
				dst = append(dst, '\\', 'u', '0', '0', lowerHex[c>>4], lowerHex[c&0x0f])
			} else {
				dst = append(dst, c)
			}
		}
	}
	return append(dst, '"')
}

// compareUTF16 orders two valid UTF-8 strings the way their UTF-16 forms compare unit
// by unit, which is the member order of RFC 8785 section 3.2.3. It differs from byte
// order only where a character above U+FFFF meets one from U+E000 to U+FFFF: in
// UTF-16 the first starts with a surrogate (0xD800 to 0xDBFF) and therefore sorts
// first.
func compareUTF16(a, b string) int {
	for len(a) > 0 && len(b) > 0 {
		ra, na := utf8.DecodeRuneInString(a)
		rb, nb := utf8.DecodeRuneInString(b)
		if ra != rb {
			return cmp.Compare(firstUTF16Unit(ra), firstUTF16Unit(rb))
		}
		a, b = a[na:], b[nb:]
	}
	return cmp.Compare(len(a), len(b))
}

// firstUTF16Unit returns the value by which a character takes part in a UTF-16
// comparison with a different character: itself below U+10000, otherwise its high
// surrogate, with the low surrogate as the tie-break between two characters that
// share one.
func firstUTF16Unit(r rune) uint32 {
	if r < 0x10000 {
		return uint32(r) << 16
	}
	r -= 0x10000
	high := 0xD800 + uint32(r>>10)
	low := 0xDC00 + uint32(r&0x3FF)
	return high<<16 | low
}
