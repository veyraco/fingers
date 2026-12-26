// The JSON helpers of this file are those of openaichat/json.go: each family keeps its own, so that a change for one
// format never changes the bytes of another.

package openairesponses

import (
	"bytes"
	"iter"
	"math"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
)

// cursor walks JSON text where it stands: it allocates nothing and builds no tree. It finds the ends of values and
// checks no more than that, so it reads every JSON text rightly and some texts that are not JSON too. A text that ends
// too early, or that closes what it did not open, sets bad. It never recurses.
type cursor struct {
	b   []byte
	i   int
	bad bool
}

// peek returns the first byte of what comes next, 0 at the end.
func (c *cursor) peek() byte {
	for c.i < len(c.b) {
		switch c.b[c.i] {
		case ' ', '\t', '\n', '\r':
			c.i++
		default:
			return c.b[c.i]
		}
	}
	return 0
}

// open enters the next value when it begins with bracket, else it skips the value.
func (c *cursor) open(bracket byte) bool {
	if c.peek() != bracket {
		c.skip()
		return false
	}
	c.i++
	return true
}

// next moves to the next element of the array or object that ends with bracket. After the last one the cursor stands
// behind that bracket.
func (c *cursor) next(bracket byte) bool {
	if c.bad {
		return false
	}
	if c.peek() == ',' {
		c.i++
	}
	switch c.peek() {
	case 0:
		c.bad = true
		return false
	case bracket:
		c.i++
		return false
	}
	return true
}

// key moves to the value of the next member of an object and returns the member's name as it is written.
func (c *cursor) key() ([]byte, bool) {
	if !c.next('}') {
		return nil, false
	}
	name, ok := c.text()
	if !ok || c.peek() != ':' {
		c.bad = true
		return nil, false
	}
	c.i++
	return name, true
}

// text reads a string and returns what stands between its quotes, as it is written. Any other value is skipped.
func (c *cursor) text() ([]byte, bool) {
	if c.peek() != '"' {
		c.skip()
		return nil, false
	}
	start := c.i + 1
	end := stringEnd(c.b, start)
	if end < 0 {
		c.bad, c.i = true, len(c.b)
		return nil, false
	}
	c.i = end + 1
	return c.b[start:end], true
}

// inside returns the text between the quotes of a string that skip returned. ok is false for another value and for none.
func inside(value []byte) (text []byte, ok bool) {
	if len(value) < 2 || value[0] != '"' {
		return nil, false
	}
	return value[1 : len(value)-1], true
}

// number reads a number that is not negative, without its fraction. Any other value is skipped.
func (c *cursor) number() (uint64, bool) {
	raw := c.skip()
	if len(raw) == 0 || !isDigit(raw[0]) {
		return 0, false
	}
	var n uint64
	for _, d := range raw {
		if !isDigit(d) || n > math.MaxUint64/10-1 {
			f, err := strconv.ParseFloat(string(raw), 64)
			if err != nil || f >= math.MaxInt64 {
				return 0, false
			}
			return uint64(f), true
		}
		n = n*10 + uint64(d-'0')
	}
	return n, true
}

// skip moves behind the next value and returns it as it is written.
func (c *cursor) skip() []byte {
	c.peek()
	start, depth := c.i, 0
	for c.i < len(c.b) {
		switch c.b[c.i] {
		case '"':
			end := stringEnd(c.b, c.i+1)
			if end < 0 {
				c.bad, c.i = true, len(c.b)
				return nil
			}
			c.i = end + 1
		case '{', '[':
			depth++
			c.i++
		case '}', ']':
			if depth == 0 {
				c.bad = true
				return nil
			}
			depth--
			c.i++
		case ',', ':', ' ', '\t', '\n', '\r':
			if depth == 0 {
				c.bad = true
				return nil
			}
			c.i++
			continue
		default:
			for c.i < len(c.b) && !isDelimiter(c.b[c.i]) {
				c.i++
			}
		}
		if depth == 0 {
			return c.b[start:c.i]
		}
	}
	c.bad = true
	return nil
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// isDelimiter reports whether a byte ends a number or a word.
func isDelimiter(c byte) bool {
	switch c {
	case '"', '{', '[', '}', ']', ',', ':', ' ', '\t', '\n', '\r':
		return true
	}
	return false
}

// stringEnd returns the place of the quote that ends the string whose text begins at from, or -1.
func stringEnd(b []byte, from int) int {
	for i := from; ; i++ {
		n := bytes.IndexByte(b[i:], '"')
		if n < 0 {
			return -1
		}
		i += n
		escapes := 0
		for i-escapes > from && b[i-escapes-1] == '\\' {
			escapes++
		}
		if escapes%2 == 0 {
			return i
		}
	}
}

// members ranges over the members of an object, names and values as they are written. Another value has none.
func members(raw []byte) iter.Seq2[[]byte, []byte] {
	return func(yield func(name, value []byte) bool) {
		c := cursor{b: raw}
		if !c.open('{') {
			return
		}
		for {
			name, ok := c.key()
			if !ok || !yield(name, c.skip()) {
				return
			}
		}
	}
}

// elements ranges over the elements of an array as they are written. Another value has none.
func elements(raw []byte) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		c := cursor{b: raw}
		if !c.open('[') {
			return
		}
		for c.next(']') {
			if value := c.skip(); c.bad || !yield(value) {
				return
			}
		}
	}
}

// member returns one member of an object as it is written, nil when there is none.
func member(raw []byte, name string) []byte {
	for key, value := range members(raw) {
		if string(key) == name {
			return value
		}
	}
	return nil
}

// appendCompact appends a JSON text without the spaces between its parts. Everything else stays byte for byte.
func appendCompact(dst, raw []byte) []byte {
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case ' ', '\t', '\n', '\r':
		case '"':
			end := stringEnd(raw, i+1)
			if end < 0 {
				return append(dst, raw[i:]...)
			}
			dst = append(dst, raw[i:end+1]...)
			i = end
		default:
			dst = append(dst, raw[i])
		}
	}
	return dst
}

// appendString appends text as a JSON string.
func appendString(dst, text []byte) []byte { return dialect.AppendJSONString(dst, string(text)) }

// appendUnescaped appends the text that the inside of a JSON string stands for. Half of a surrogate pair becomes the
// three bytes that dialect.AppendJSONString reads.
func appendUnescaped(dst, raw []byte) []byte {
	for {
		n := bytes.IndexByte(raw, '\\')
		if n < 0 || n+1 == len(raw) {
			return append(dst, raw...)
		}
		dst = append(dst, raw[:n]...)
		c := raw[n+1]
		raw = raw[n+2:]
		switch c {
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
			unit, ok := hex4(raw)
			if !ok {
				dst = utf8.AppendRune(dst, utf8.RuneError)
				continue
			}
			raw = raw[4:]
			if !utf16.IsSurrogate(unit) {
				dst = utf8.AppendRune(dst, unit)
				continue
			}
			if len(raw) >= 6 && raw[0] == '\\' && raw[1] == 'u' {
				if second, ok := hex4(raw[2:]); ok && utf16.DecodeRune(unit, second) != utf8.RuneError {
					dst = utf8.AppendRune(dst, utf16.DecodeRune(unit, second))
					raw = raw[6:]
					continue
				}
			}
			dst = append(dst, 0xE0|byte(unit>>12), 0x80|byte(unit>>6)&0x3F, 0x80|byte(unit)&0x3F)
		default:
			dst = append(dst, c)
		}
	}
}

// hex4 reads the four digits of a \u escape.
func hex4(raw []byte) (rune, bool) {
	if len(raw) < 4 {
		return 0, false
	}
	var r rune
	for _, c := range raw[:4] {
		switch {
		case isDigit(c):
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
