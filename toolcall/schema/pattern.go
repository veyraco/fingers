package schema

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// compilePattern returns the Go form of an ECMAScript regular expression, or nil when there is none: Go has no look
// around and no back references, and repeats at most 1000 times. The caller must treat nil as "not checked".
func compilePattern(source string) *regexp.Regexp {
	translated, state := translatePattern(source)
	if state != patternOK {
		return nil
	}
	re, err := regexp.Compile(translated)
	if err != nil {
		return nil
	}
	return re
}

// isPattern reports whether source can be an ECMAScript regular expression. One that only Go cannot express is one.
func isPattern(source string) bool {
	translated, state := translatePattern(source)
	if state != patternOK {
		return state == patternUnsupported
	}
	_, err := regexp.Compile(translated)
	return err == nil
}

// What translatePattern says about a source.
const (
	patternOK = iota
	patternUnsupported
	patternInvalid
)

// The characters of \s and of \S as ranges of a class. Go's \s knows only ASCII.
const (
	spaceRanges = `\t-\r \x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`
	otherRanges = `\x{0}-\x{8}\x{E}-\x{1F}\x{21}-\x{9F}\x{A1}-\x{167F}\x{1681}-\x{1FFF}\x{200B}-\x{2027}` +
		`\x{202A}-\x{202E}\x{2030}-\x{205E}\x{2060}-\x{2FFF}\x{3001}-\x{FEFE}\x{FF00}-\x{10FFFF}`
)

// translatePattern rewrites what ECMAScript and Go read differently and copies the rest.
func translatePattern(source string) (string, int) {
	var out strings.Builder
	for i := 0; i < len(source); {
		rest := source[i:]
		switch {
		case rest[0] == '\\':
			text, n, state := translateEscape(rest, false)
			if state != patternOK {
				return "", state
			}
			out.WriteString(text)
			i += n
		case rest[0] == '[':
			text, n, state := translateClass(rest)
			if state != patternOK {
				return "", state
			}
			out.WriteString(text)
			i += n
		case rest[0] == '.':
			out.WriteString(`[^\n\r\x{2028}\x{2029}]`)
			i++
		case strings.HasPrefix(rest, "(?=") || strings.HasPrefix(rest, "(?!") ||
			strings.HasPrefix(rest, "(?<=") || strings.HasPrefix(rest, "(?<!"):
			return "", patternUnsupported
		case strings.HasPrefix(rest, "(?<"):
			end := strings.IndexByte(rest, '>')
			if end < 4 {
				return "", patternInvalid
			}
			out.WriteByte('(')
			i += end + 1
		case strings.HasPrefix(rest, "(?P"):
			return "", patternInvalid
		default:
			out.WriteByte(rest[0])
			i++
		}
	}
	return out.String(), patternOK
}

// translateEscape translates the escape at the start of s, which begins with a backslash, and returns its length.
func translateEscape(s string, inClass bool) (out string, n, state int) {
	if len(s) < 2 {
		return "", 0, patternInvalid
	}
	switch c := s[1]; {
	case c == 's' || c == 'S':
		ranges := spaceRanges
		if c == 'S' {
			ranges = otherRanges
		}
		if !inClass {
			ranges = "[" + ranges + "]"
		}
		return ranges, 2, patternOK
	case c == 'b' && inClass:
		return `\x{8}`, 2, patternOK
	case strings.IndexByte("dDwWtnrfv", c) >= 0 || !inClass && (c == 'b' || c == 'B'):
		return s[:2], 2, patternOK
	case c == 'p' || c == 'P':
		end := strings.IndexByte(s, '}')
		if len(s) < 3 || s[2] != '{' || end < 0 {
			return string(c), 2, patternOK
		}
		name := s[3:end]
		if _, value, ok := strings.Cut(name, "="); ok {
			name = value
		}
		return `\` + string(c) + "{" + name + "}", end + 1, patternOK
	case c == 'c' && len(s) > 2 && (s[2]|0x20) >= 'a' && (s[2]|0x20) <= 'z':
		return codePoint(rune(s[2] & 0x1F)), 3, patternOK
	case c == 'x' && len(s) >= 4 && hexDigit(s[2]) >= 0 && hexDigit(s[3]) >= 0:
		return codePoint(hexDigit(s[2])<<4 | hexDigit(s[3])), 4, patternOK
	case c == 'u':
		return translateUnicodeEscape(s)
	case c == '0' && (len(s) == 2 || s[2] < '0' || s[2] > '9'):
		return codePoint(0), 2, patternOK
	case c >= '0' && c <= '9' || c == 'k':
		return "", 0, patternUnsupported // a back reference, or an old octal escape
	case c >= utf8.RuneSelf:
		_, size := utf8.DecodeRuneInString(s[1:])
		return s[1 : 1+size], 1 + size, patternOK
	case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		return string(c), 2, patternOK // the letter itself; Go gives some of these a meaning
	}
	return s[:2], 2, patternOK
}

func translateUnicodeEscape(s string) (out string, n, state int) {
	if len(s) > 2 && s[2] == '{' {
		end := strings.IndexByte(s, '}')
		if end < 4 || end > 11 {
			return "", 0, patternInvalid
		}
		var r rune
		for i := 3; i < end; i++ {
			d := hexDigit(s[i])
			if d < 0 {
				return "", 0, patternInvalid
			}
			r = r<<4 | d
		}
		if r > utf8.MaxRune || r < 0 {
			return "", 0, patternInvalid
		}
		return codePoint(r), end + 1, patternOK
	}
	unit := hex4(s[2:])
	switch {
	case unit < 0:
		return "u", 2, patternOK
	case !utf16.IsSurrogate(unit):
		return codePoint(unit), 6, patternOK
	case strings.HasPrefix(s[6:], `\u`):
		if r := utf16.DecodeRune(unit, hex4(s[8:])); r != utf8.RuneError {
			return codePoint(r), 12, patternOK
		}
	}
	return "", 0, patternUnsupported // half of a surrogate pair
}

func codePoint(r rune) string { return fmt.Sprintf(`\x{%X}`, r) }

// translateClass translates the class at the start of s, which begins with its bracket, and returns its length.
func translateClass(s string) (out string, n, state int) {
	i, negated := 1, false
	if i < len(s) && s[i] == '^' {
		i, negated = i+1, true
	}
	if i < len(s) && s[i] == ']' {
		if negated {
			return `[\x{0}-\x{10FFFF}]`, i + 1, patternOK
		}
		return `[^\x{0}-\x{10FFFF}]`, i + 1, patternOK
	}
	var b strings.Builder
	b.WriteString(s[:i])
	afterSet := false // the last part was \d, \s and the like, so that a hyphen after it is itself
	for i < len(s) {
		switch c := s[i]; {
		case c == ']':
			b.WriteByte(']')
			return b.String(), i + 1, patternOK
		case c == '\\':
			text, size, state := translateEscape(s[i:], true)
			if state != patternOK {
				return "", 0, state
			}
			afterSet = strings.IndexByte("dDwWsSpP", s[i+1]) >= 0
			b.WriteString(text)
			i += size
			continue
		case c == '[' || c == '-' && afterSet:
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
		afterSet = false
		i++
	}
	return "", 0, patternInvalid
}
