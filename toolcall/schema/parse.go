package schema

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// maxDepth is how deeply arrays and objects may nest, in arguments and in schemas. It is the limit of
// core.CanonicalJSON, so nothing that passes here fails there for its depth.
const maxDepth = 512

// ErrJSON is wrapped by every error about a text that is not JSON (GR615). The error names the place and never quotes
// the text, which may hold private data.
var ErrJSON = errors.New("not valid JSON")

// ErrNotObject means the arguments of a call are JSON but no object (GR615).
//
//lint:ignore ST1005 the model reads this text, and its wording is the legacy one
var ErrNotObject = errors.New("Tool arguments must be a JSON object")

// Parse reads one JSON text as RFC 8259 defines it (GR615). Three things differ from encoding/json, all of them as in
// JavaScript: of two members with one name the last one counts, half of a surrogate pair is kept, and a number too
// large for a double is infinite. A text nested deeper than 512 levels is refused.
func Parse(src []byte) (Value, error) {
	p := parser{src: string(src)}
	p.space()
	v, err := p.value(0)
	if err != nil {
		return nil, err
	}
	p.space()
	if p.pos != len(p.src) {
		return nil, p.fail("unexpected text after the value")
	}
	return v, nil
}

// ParseArguments reads the complete arguments of a call (GR615, FG31). Blank text means no arguments. A text that is
// not JSON is read once more after Repair; what then is not JSON, or no object, is an error. Nothing of a broken text
// is ever used, because a call must not run with half of its arguments.
func ParseArguments(src []byte) (*Object, error) {
	if strings.TrimFunc(string(src), isSpace) == "" {
		return NewObject(nil, nil), nil
	}
	v, err := Parse(src)
	if err != nil {
		repaired := Repair(string(src))
		if repaired == string(src) {
			return nil, err
		}
		if v, err = Parse([]byte(repaired)); err != nil {
			return nil, err
		}
	}
	o, ok := v.(*Object)
	if !ok {
		return nil, ErrNotObject
	}
	return o, nil
}

// Repair corrects the two mistakes models make inside JSON strings (GR615): it escapes raw control characters and
// doubles a backslash that begins no escape. Everything else stays as it is.
func Repair(src string) string {
	const hex = "0123456789abcdef"
	var out []byte
	done := 0 // src[:done] is in out
	put := func(upTo int, s string, next int) {
		out = append(append(out, src[done:upTo]...), s...)
		done = next
	}
	inString := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch {
		case c == '"':
			inString = !inString
		case !inString:
		case c == '\\':
			switch {
			case i+1 < len(src) && strings.IndexByte(`"\/bfnrt`, src[i+1]) >= 0:
				i++
			case i+1 < len(src) && src[i+1] == 'u' && hex4(src[i+2:]) >= 0:
				i += 5
			default:
				put(i, `\\`, i+1)
			}
		case c < 0x20:
			short := map[byte]string{'\b': `\b`, '\f': `\f`, '\n': `\n`, '\r': `\r`, '\t': `\t`}[c]
			if short == "" {
				short = `\u00` + string([]byte{hex[c>>4], hex[c&0xf]})
			}
			put(i, short, i+1)
		}
	}
	if done == 0 && out == nil {
		return src
	}
	return string(append(out, src[done:]...))
}

// parser reads one JSON text strictly.
type parser struct {
	src string
	pos int
}

func (p *parser) fail(what string) error {
	return fmt.Errorf("%w: %s at byte %d", ErrJSON, what, p.pos)
}

func (p *parser) space() {
	for p.pos < len(p.src) && isJSONSpace(p.src[p.pos]) {
		p.pos++
	}
}

func isJSONSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// next returns the next byte that is no white space, or 0 at the end, without reading it.
func (p *parser) next() byte {
	p.space()
	if p.pos < len(p.src) {
		return p.src[p.pos]
	}
	return 0
}

func (p *parser) value(depth int) (Value, error) {
	if p.pos >= len(p.src) {
		return nil, p.fail("unexpected end")
	}
	switch c := p.src[p.pos]; {
	case c == '{' || c == '[':
		if depth >= maxDepth {
			return nil, p.fail("nested too deeply")
		}
		p.pos++
		if c == '{' {
			return p.object(depth)
		}
		return p.array(depth)
	case c == '"':
		return p.str()
	case c == '-' || c >= '0' && c <= '9':
		n := numberLength(p.src[p.pos:])
		if n == 0 {
			return nil, p.fail("bad number")
		}
		f := parseFloat(p.src[p.pos : p.pos+n])
		p.pos += n
		return f, nil
	}
	for _, l := range [...]struct {
		word  string
		value Value
	}{{"true", true}, {"false", false}, {"null", nil}} {
		if strings.HasPrefix(p.src[p.pos:], l.word) {
			p.pos += len(l.word)
			return l.value, nil
		}
	}
	return nil, p.fail("unexpected character")
}

// array reads an array; p.pos is after its opening bracket.
func (p *parser) array(depth int) (Value, error) {
	var items []Value
	if p.next() == ']' {
		p.pos++
		return &Array{}, nil
	}
	for {
		p.space()
		v, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		items = append(items, v)
		switch p.next() {
		case ',':
			p.pos++
		case ']':
			p.pos++
			return &Array{items: items}, nil
		default:
			return nil, p.fail("expected a comma or the end of the array")
		}
	}
}

// object reads an object; p.pos is after its opening brace.
func (p *parser) object(depth int) (Value, error) {
	var names []string
	var values []Value
	if p.next() == '}' {
		p.pos++
		return NewObject(nil, nil), nil
	}
	for {
		if p.next() != '"' {
			return nil, p.fail("expected a member name")
		}
		name, err := p.str()
		if err != nil {
			return nil, err
		}
		if p.next() != ':' {
			return nil, p.fail("expected a colon after a member name")
		}
		p.pos++
		p.space()
		v, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		names, values = append(names, name.(string)), append(values, v)
		switch p.next() {
		case ',':
			p.pos++
		case '}':
			p.pos++
			return NewObject(names, values), nil
		default:
			return nil, p.fail("expected a comma or the end of the object")
		}
	}
}

// str reads a string; p.pos is at its opening quote.
func (p *parser) str() (Value, error) {
	p.pos++
	var buf []byte
	done := p.pos // p.src[done:p.pos] is not in buf
	for ; p.pos < len(p.src); p.pos++ {
		c := p.src[p.pos]
		switch {
		case c == '"':
			s := p.src[done:p.pos]
			p.pos++
			if buf != nil {
				s = string(append(buf, s...))
			}
			return joinHalves(s), nil
		case c < 0x20:
			return nil, p.fail("control character in a string")
		case c == '\\':
			buf = append(buf, p.src[done:p.pos]...)
			if p.pos+1 >= len(p.src) {
				return nil, p.fail("unexpected end in a string")
			}
			esc := p.src[p.pos+1]
			if esc == 'u' {
				unit := hex4(p.src[p.pos+2:])
				if unit < 0 {
					return nil, p.fail("bad \\u escape in a string")
				}
				buf = appendUnit(buf, unit)
				p.pos += 5
			} else if plain := simpleEscape(esc); plain != 0 {
				buf = append(buf, plain)
				p.pos++
			} else {
				return nil, p.fail("unknown escape in a string")
			}
			done = p.pos + 1
		}
	}
	return nil, p.fail("unexpected end in a string")
}

// simpleEscape returns the character of a one-letter escape, or 0.
func simpleEscape(c byte) byte {
	switch c {
	case '"', '\\', '/':
		return c
	case 'b':
		return '\b'
	case 'f':
		return '\f'
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	case 't':
		return '\t'
	}
	return 0
}

// hex4 reads four hexadecimal digits from the start of s, or returns -1.
func hex4(s string) rune {
	if len(s) < 4 {
		return -1
	}
	var unit rune
	for i := range 4 {
		d := hexDigit(s[i])
		if d < 0 {
			return -1
		}
		unit = unit<<4 | d
	}
	return unit
}

func hexDigit(c byte) rune {
	switch {
	case c >= '0' && c <= '9':
		return rune(c - '0')
	case c >= 'a' && c <= 'f':
		return rune(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return rune(c-'A') + 10
	}
	return -1
}

// appendUnit appends one UTF-16 unit: a character, or half of a pair as three bytes.
func appendUnit(dst []byte, unit rune) []byte {
	if utf16.IsSurrogate(unit) {
		return append(dst, 0xE0|byte(unit>>12), 0x80|byte(unit>>6)&0xBF, 0x80|byte(unit)&0xBF)
	}
	return utf8.AppendRune(dst, unit)
}

// half reads half of a surrogate pair, written in three bytes, from the start of s.
func half(s string) (unit rune, ok bool) {
	if len(s) < 3 || s[0] != 0xED || s[1]&0xE0 != 0xA0 || s[2]&0xC0 != 0x80 {
		return 0, false
	}
	return 0xD000 | rune(s[1]&0x3F)<<6 | rune(s[2]&0x3F), true
}

// joinHalves writes two halves that follow each other and make a pair as the character they make, as JavaScript does.
func joinHalves(s string) string {
	if strings.IndexByte(s, 0xED) < 0 {
		return s
	}
	var out []byte
	done := 0
	for i := 0; i+6 <= len(s); {
		high, ok := half(s[i:])
		if !ok {
			i++
			continue
		}
		low, ok := half(s[i+3:])
		r := utf16.DecodeRune(high, low)
		if !ok || r == utf8.RuneError {
			i += 3
			continue
		}
		out = utf8.AppendRune(append(out, s[done:i]...), r)
		i += 6
		done = i
	}
	if done == 0 {
		return s
	}
	return string(append(out, s[done:]...))
}

// numberLength returns the length of the JSON number at the start of s, or 0 when there is none. A number that ends
// in the middle of its fraction or its exponent is none.
func numberLength(s string) int {
	i := 0
	digits := func() bool {
		from := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		return i > from
	}
	if i < len(s) && s[i] == '-' {
		i++
	}
	if i < len(s) && s[i] == '0' {
		i++
	} else if !digits() {
		return 0
	}
	if i < len(s) && s[i] == '.' {
		i++
		if !digits() {
			return 0
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if !digits() {
			return 0
		}
	}
	return i
}

// parseFloat reads a text that is a number already. A number too large for a double is infinite.
func parseFloat(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64) // the only error left is the range, and then f is what is wanted
	return f
}
