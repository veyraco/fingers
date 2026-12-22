package dialect

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

// The right side is what JSON.stringify writes for the string on the left.
func TestAppendJSONString(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"empty", "", `""`},
		{"plain", "read a.txt", `"read a.txt"`},
		{"quote and backslash", `a"b\c`, `"a\"b\\c"`},
		{"slash", "a/b", `"a/b"`},
		{"no HTML escaping", "<a href='x'>&</a>", `"<a href='x'>&</a>"`},
		{"line feed at the end", "a\r\n", `"a\r\n"`},
		{"delete character", "a\x7fb", "\"a\x7fb\""},
		{"control characters above ASCII", "\u0080\u009f", "\"\u0080\u009f\""},
		{"U+2028", "a\u2028b", "\"a\u2028b\""},
		{"U+2029", "a\u2029b", "\"a\u2029b\""},
		{"two and three bytes", "é漢", `"é漢"`},
		{"emoji", "fine 🙈 there", `"fine 🙈 there"`},
		{"U+FFFD", "a\ufffdb", "\"a\ufffdb\""},
		{"byte order mark", "\ufeffa", "\"\ufeffa\""},
		{"neighbours of the surrogates", "\ud7ff\ue000", "\"\ud7ff\ue000\""},
		{"lone high surrogate", "a\xed\xa0\xbdb", `"a\ud83db"`},
		{"lone low surrogate", "a\xed\xb9\x88b", `"a\ude48b"`},
		{"first and last high surrogate", "\xed\xa0\x80\xed\xaf\xbf", `"\ud800\udbff"`},
		{"first and last low surrogate", "\xed\xb0\x80\xed\xbf\xbf", `"\udc00\udfff"`},
		{"low before high", "\xed\xb9\x88\xed\xa0\xbd", `"\ude48\ud83d"`},
		{"a pair in halves", "a\xed\xa0\xbd\xed\xb9\x88b", `"a🙈b"`},
		{"a high surrogate before a pair", "\xed\xa0\xbd\xed\xa0\xbd\xed\xb9\x88", `"\ud83d🙈"`},
		{"bytes that are no UTF-8", "a\xffb\xc3", "\"a\ufffdb\ufffd\""},
		{"half of a half", "\xed\xa0", "\"\ufffd\ufffd\""},
	} {
		if got := string(AppendJSONString(nil, c.in)); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestAppendJSONStringEscapesEveryControlCharacter(t *testing.T) {
	short := map[rune]string{'\b': `\b`, '\t': `\t`, '\n': `\n`, '\f': `\f`, '\r': `\r`}
	for c := rune(0); c < ' '; c++ {
		want, ok := short[c]
		if !ok {
			want = fmt.Sprintf(`\u%04x`, c)
		}
		if got := string(AppendJSONString(nil, "a"+string(c)+"b")); got != `"a`+want+`b"` {
			t.Errorf("U+%04X: got %s, want %s", c, got, want)
		}
	}
}

func TestAppendJSONStringKeepsWhatIsThere(t *testing.T) {
	got := AppendJSONString([]byte(`{"text":`), "é\n")
	if want := `{"text":"é\n"`; string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Strings of random UTF-16 units, as JavaScript has them, against a writer that goes unit by unit.
func TestAppendJSONStringOnRandomUnits(t *testing.T) {
	pool := []uint16{
		0, '\n', 0x1f, ' ', '"', '\\', 'a', 0x7f, 0xe9, 0x2028, 0xd7ff,
		0xd83d, 0xdbff, 0xdc00, 0xde48, 0xe000, 0xffff,
	}
	short := map[uint16]string{'\n': `\n`, '"': `\"`, '\\': `\\`}
	random := rand.New(rand.NewPCG(39, 2))
	for range 20000 {
		units := make([]uint16, random.IntN(8))
		for i := range units {
			units[i] = pool[random.IntN(len(pool))]
		}
		var in, want []byte
		want = append(want, '"')
		lone := false
		for i := 0; i < len(units); i++ {
			u := units[i]
			if i+1 < len(units) {
				if r := utf16.DecodeRune(rune(u), rune(units[i+1])); r != utf8.RuneError {
					in, want = utf8.AppendRune(in, r), utf8.AppendRune(want, r)
					i++
					continue
				}
			}
			escape := short[u]
			switch {
			case utf16.IsSurrogate(rune(u)):
				lone = true
				in = append(in, 0xe0|byte(u>>12), 0x80|byte(u>>6&0x3f), 0x80|byte(u&0x3f))
				want = fmt.Appendf(want, `\u%04x`, u)
			case escape != "":
				in, want = append(in, byte(u)), append(want, escape...)
			case u < ' ':
				in, want = append(in, byte(u)), fmt.Appendf(want, `\u%04x`, u)
			default:
				in, want = utf8.AppendRune(in, rune(u)), utf8.AppendRune(want, rune(u))
			}
		}
		want = append(want, '"')
		got := AppendJSONString(nil, string(in))
		if string(got) != string(want) {
			t.Fatalf("units %#x: got %s, want %s", units, got, want)
		}
		var back string
		if err := json.Unmarshal(got, &back); err != nil {
			t.Fatalf("units %#x: %s is not JSON: %v", units, got, err)
		}
		if !lone && back != string(in) {
			t.Fatalf("units %#x: read back as %q", units, back)
		}
	}
}
