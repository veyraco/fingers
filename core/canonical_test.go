package core

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// The example of RFC 8785 section 3.2.2 with the output of section 3.2.4.
func TestCanonicalJSONExampleOfTheRFC(t *testing.T) {
	const input = `{
  "numbers": [333333333.33333329, 1E30, 4.50,
              2e-3, 0.000000000000000000000000001],
  "string": "\u20ac$\u000F\u000aA'\u0042\u0022\u005c\\\"\/",
  "literals": [null, true, false]
}`
	const want = `{"literals":[null,true,false],"numbers":[333333333.3333333,1e+30,4.5,0.002,1e-27],"string":"€$\u000f\nA'B\"\\\\\"/"}`
	// The same output as the bytes the RFC prints.
	const wantHex = "7b 22 6c 69 74 65 72 61 6c 73 22 3a 5b 6e 75 6c 6c 2c 74 72 75 65 2c 66 61 6c 73 65 5d 2c " +
		"22 6e 75 6d 62 65 72 73 22 3a 5b 33 33 33 33 33 33 33 33 33 2e 33 33 33 33 33 33 33 2c " +
		"31 65 2b 33 30 2c 34 2e 35 2c 30 2e 30 30 32 2c 31 65 2d 32 37 5d 2c " +
		"22 73 74 72 69 6e 67 22 3a 22 e2 82 ac 24 5c 75 30 30 30 66 5c 6e 41 27 42 5c 22 5c 5c 5c 5c 5c 22 2f 22 7d"

	got, err := CanonicalJSON([]byte(input))
	if err != nil {
		t.Fatalf("CanonicalJSON: %v", err)
	}
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	wantBytes, err := hex.DecodeString(strings.ReplaceAll(wantHex, " ", ""))
	if err != nil {
		t.Fatalf("the test's own bytes are not hexadecimal: %v", err)
	}
	if !bytes.Equal(got, wantBytes) {
		t.Fatalf("got  % x\nwant % x", got, wantBytes)
	}
}

// The member order example of RFC 8785 section 3.2.3: names sort as UTF-16 code units.
func TestCanonicalJSONSortsNamesAsUTF16(t *testing.T) {
	const input = `{
  "\u20ac": "Euro Sign",
  "\r": "Carriage Return",
  "\ufb33": "Hebrew Letter Dalet With Dagesh",
  "1": "One",
  "\ud83d\ude00": "Emoji: Grinning Face",
  "\u0080": "Control",
  "\u00f6": "Latin Small Letter O With Diaeresis"
}`
	const want = "{\"\\r\":\"Carriage Return\",\"1\":\"One\",\"\u0080\":\"Control\"," +
		"\"\u00f6\":\"Latin Small Letter O With Diaeresis\",\"\u20ac\":\"Euro Sign\"," +
		"\"\U0001F600\":\"Emoji: Grinning Face\",\"\ufb33\":\"Hebrew Letter Dalet With Dagesh\"}"

	got, err := CanonicalJSON([]byte(input))
	if err != nil {
		t.Fatalf("CanonicalJSON: %v", err)
	}
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestCompareUTF16(t *testing.T) {
	// In ascending UTF-16 order. U+1F600 is the pair D83D DE00 and therefore sorts
	// before U+E000 and U+FB33, although its code point is larger.
	ordered := []string{"", "\r", "1", "10", "2", "a", "aa", "ab", "\u0080", "\u00f6", "\u20ac",
		"\U00010000", "\U0001F600", "\U0001F600a", "\U0001F601", "\U0010FFFF", "\ue000", "\ufb33", "\uffff"}
	for i, a := range ordered {
		for j, b := range ordered {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := compareUTF16(a, b); got != want {
				t.Errorf("compareUTF16(%q, %q) = %d, want %d", a, b, got, want)
			}
		}
	}
}

// The number samples of RFC 8785 appendix B: an IEEE 754 double and its JSON form.
func TestCanonicalNumbersOfTheRFC(t *testing.T) {
	samples := []struct {
		bits uint64
		want string
	}{
		{0x0000000000000000, "0"},
		{0x8000000000000000, "0"},
		{0x0000000000000001, "5e-324"},
		{0x8000000000000001, "-5e-324"},
		{0x7fefffffffffffff, "1.7976931348623157e+308"},
		{0xffefffffffffffff, "-1.7976931348623157e+308"},
		{0x4340000000000000, "9007199254740992"},
		{0xc340000000000000, "-9007199254740992"},
		{0x4430000000000000, "295147905179352830000"},
		{0x44b52d02c7e14af5, "9.999999999999997e+22"},
		{0x44b52d02c7e14af6, "1e+23"},
		{0x44b52d02c7e14af7, "1.0000000000000001e+23"},
		{0x444b1ae4d6e2ef4e, "999999999999999700000"},
		{0x444b1ae4d6e2ef4f, "999999999999999900000"},
		{0x444b1ae4d6e2ef50, "1e+21"},
		{0x3eb0c6f7a0b5ed8c, "9.999999999999997e-7"},
		{0x3eb0c6f7a0b5ed8d, "0.000001"},
		{0x41b3de4355555553, "333333333.3333332"},
		{0x41b3de4355555554, "333333333.33333325"},
		{0x41b3de4355555555, "333333333.3333333"},
		{0x41b3de4355555556, "333333333.3333334"},
		{0x41b3de4355555557, "333333333.33333343"},
		{0xbecbf647612f3696, "-0.0000033333333333333333"},
		{0x43143ff3c1cb0959, "1424953923781206.2"},
	}
	for _, s := range samples {
		f := math.Float64frombits(s.bits)
		if got := string(appendCanonicalNumber(nil, f)); got != s.want {
			t.Errorf("double %016x: got %s, want %s", s.bits, got, s.want)
		}
		// The canonical form reads back as the same double, and is its own canonical form.
		back, err := strconv.ParseFloat(s.want, 64)
		if err != nil || back != f { // minus zero equals zero here, which is what RFC 8785 wants
			t.Errorf("double %016x: %s reads back as %v (%v)", s.bits, s.want, back, err)
		}
		again, err := CanonicalJSON([]byte(s.want))
		if err != nil || string(again) != s.want {
			t.Errorf("double %016x: CanonicalJSON(%s) = %s (%v)", s.bits, s.want, again, err)
		}
	}
}

func TestCanonicalJSONWritesNumbersOneWay(t *testing.T) {
	cases := map[string]string{
		"0":                      "0",
		"-0":                     "0",
		"-0.0":                   "0",
		"0e0":                    "0",
		"1.0":                    "1",
		"1.50":                   "1.5",
		"1E3":                    "1000",
		"1e+3":                   "1000",
		"100e-2":                 "1",
		"0.1e1":                  "1",
		"1e21":                   "1e+21",
		"1e-7":                   "1e-7",
		"0.0000001":              "1e-7",
		"0.000001":               "0.000001",
		"123456789012345678901":  "123456789012345680000",
		"1e-400":                 "0",
		"-1e-400":                "0",
		"9007199254740993":       "9007199254740992",
		"1.7976931348623157e308": "1.7976931348623157e+308",
	}
	for in, want := range cases {
		got, err := CanonicalJSON([]byte(in))
		if err != nil {
			t.Errorf("CanonicalJSON(%s): %v", in, err)
			continue
		}
		if string(got) != want {
			t.Errorf("CanonicalJSON(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestCanonicalJSONWritesStringsOneWay(t *testing.T) {
	cases := map[string]string{
		`""`:                               `""`,
		`"\u0041\u0062"`:                   `"Ab"`,
		`"\/"`:                             `"/"`,
		`"\u002f"`:                         `"/"`,
		`"\b\t\n\f\r"`:                     `"\b\t\n\f\r"`,
		`"\u0008\u0009\u000a\u000c\u000d"`: `"\b\t\n\f\r"`,
		`"\u0000\u001F\u007f"`:             "\"\\u0000\\u001f\u007f\"",
		`"\u00e9"`:                         "\"\u00e9\"",
		`"\uD83D\uDE00"`:                   "\"\U0001F600\"",
		`"<>&\u2028\u2029"`:                "\"<>&\u2028\u2029\"",
		`"a\"b\\c"`:                        `"a\"b\\c"`,
		`  [ 1 , "a" , { } , [ ] ]  `:      `[1,"a",{},[]]`,
		"\t{\r\n\"b\" : 1 ,\n\"a\" : 2 }":  `{"a":2,"b":1}`,
		`{"":1,"a":{"b":[]},"A":null}`:     `{"":1,"A":null,"a":{"b":[]}}`,
		`true`:                             `true`,
		`false`:                            `false`,
		`null`:                             `null`,
	}
	for in, want := range cases {
		got, err := CanonicalJSON([]byte(in))
		if err != nil {
			t.Errorf("CanonicalJSON(%s): %v", in, err)
			continue
		}
		if string(got) != want {
			t.Errorf("CanonicalJSON(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestCanonicalJSONRefusesWhatIsNotJSON(t *testing.T) {
	bad := map[string]string{
		"empty":                      ``,
		"only white space":           "  \n",
		"two values":                 `true false`,
		"text after the value":       `{} x`,
		"a name twice":               `{"a":1,"a":2}`,
		"a name twice, escaped":      `{"a":1,"\u0061":2}`,
		"comma before the end":       `{"a":1,}`,
		"comma before the end, list": `[1,]`,
		"missing comma":              `[1 2]`,
		"missing colon":              `{"a" 1}`,
		"name without quotes":        `{a:1}`,
		"single quotes":              `'a'`,
		"leading zero":               `01`,
		"point without digits":       `1.`,
		"point first":                `.5`,
		"plus sign":                  `+1`,
		"exponent without digits":    `1e`,
		"minus alone":                `-`,
		"hexadecimal":                `0x10`,
		"not a number":               `NaN`,
		"infinity":                   `Infinity`,
		"too large for a double":     `1e400`,
		"too large, negative":        `-1e400`,
		"half a literal":             `nul`,
		"upper-case literal":         `True`,
		"lone high surrogate":        `"\ud800"`,
		"lone low surrogate":         `"\udc00"`,
		"high surrogate then letter": `"\ud800\u0041"`,
		"two high surrogates":        `"\ud83d\ud83d"`,
		"unknown escape":             `"\x41"`,
		"short escape":               `"\u12"`,
		"escape with a bad digit":    `"\u12g4"`,
		"string without end":         `"abc`,
		"escape at the end":          `"abc\`,
		"tab inside a string":        "\"a\tb\"",
		"new line inside a string":   "\"a\nb\"",
		"zero byte inside a string":  "\"a\x00b\"",
		"not UTF-8":                  "\"\xff\"",
		"cut UTF-8":                  "\"\xe2\x82\"",
		"list without end":           `[1,2`,
		"object without end":         `{"a":1`,
		"object without value":       `{"a":}`,
		"comment":                    `[1] // one`,
		"nested too deeply":          strings.Repeat("[", maxJSONDepth+1) + strings.Repeat("]", maxJSONDepth+1),
	}
	for name, in := range bad {
		got, err := CanonicalJSON([]byte(in))
		if err == nil {
			t.Errorf("%s: CanonicalJSON accepted it and gave %s", name, got)
			continue
		}
		if !errors.Is(err, ErrBadJSON) {
			t.Errorf("%s: error %v does not wrap ErrBadJSON", name, err)
		}
	}

	deepest := strings.Repeat("[", maxJSONDepth) + strings.Repeat("]", maxJSONDepth)
	if got, err := CanonicalJSON([]byte(deepest)); err != nil || string(got) != deepest {
		t.Errorf("%d nested lists were refused: %v", maxJSONDepth, err)
	}
}

// A random value written twice, with members in another order and with other white
// space, has one canonical form; that form is valid JSON with the same meaning and is
// its own canonical form.
func TestCanonicalJSONProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(8785, 20261222))
	for i := 0; i < 2000; i++ {
		value := randomJSONValue(rng, 0)
		first := writeJSONLoosely(nil, rng, value)
		second := writeJSONLoosely(nil, rng, value)

		a, err := CanonicalJSON(first)
		if err != nil {
			t.Fatalf("CanonicalJSON(%s): %v", first, err)
		}
		b, err := CanonicalJSON(second)
		if err != nil {
			t.Fatalf("CanonicalJSON(%s): %v", second, err)
		}
		if !bytes.Equal(a, b) {
			t.Fatalf("two spellings of one value differ:\n%s\n%s\nfrom\n%s\n%s", a, b, first, second)
		}
		again, err := CanonicalJSON(a)
		if err != nil || !bytes.Equal(a, again) {
			t.Fatalf("the canonical form is not its own canonical form:\n%s\n%s (%v)", a, again, err)
		}
		var back any
		if err := json.Unmarshal(a, &back); err != nil {
			t.Fatalf("the canonical form is not JSON: %v\n%s", err, a)
		}
		if !reflect.DeepEqual(back, value) {
			t.Fatalf("the canonical form changed the meaning:\n%s\nfrom\n%s", a, first)
		}
	}
}

// randomJSONValue returns a value in the shape encoding/json decodes into.
func randomJSONValue(rng *rand.Rand, depth int) any {
	kinds := 7
	if depth >= 4 {
		kinds = 5 // no more nesting
	}
	switch rng.IntN(kinds) {
	case 0:
		return nil
	case 1:
		return rng.IntN(2) == 0
	case 2:
		numbers := []float64{0, 1, -1, 0.5, 12.5, 1e21, 1e-7, 123456789, -0.000001, 3.141592653589793, 1e300, 5e-324}
		if rng.IntN(2) == 0 {
			return numbers[rng.IntN(len(numbers))]
		}
		return math.Float64frombits(rng.Uint64()&^(0x7ff<<52) | uint64(1023-30+rng.IntN(60))<<52)
	case 3, 4:
		return randomJSONString(rng)
	case 5:
		list := make([]any, rng.IntN(4))
		for i := range list {
			list[i] = randomJSONValue(rng, depth+1)
		}
		return list
	default:
		object := make(map[string]any)
		for n := rng.IntN(5); n > 0; n-- {
			object[randomJSONString(rng)] = randomJSONValue(rng, depth+1)
		}
		return object
	}
}

func randomJSONString(rng *rand.Rand) string {
	alphabet := []rune{'a', 'b', 'Z', '0', ' ', '"', '\\', '/', '\n', '\t', 0x01, 0x7f, 0xe9, 0x20ac, 0xe000, 0xfb33, 0x1f600, 0x10000}
	out := make([]rune, rng.IntN(6))
	for i := range out {
		out[i] = alphabet[rng.IntN(len(alphabet))]
	}
	return string(out)
}

// writeJSONLoosely writes value as JSON with members in a random order, random white
// space and randomly chosen escapes.
func writeJSONLoosely(dst []byte, rng *rand.Rand, value any) []byte {
	space := func() {
		for n := rng.IntN(3); n > 0; n-- {
			dst = append(dst, " \t\n\r"[rng.IntN(4)])
		}
	}
	space()
	switch v := value.(type) {
	case nil:
		dst = append(dst, "null"...)
	case bool:
		dst = strconv.AppendBool(dst, v)
	case float64:
		format := []byte{'g', 'e', 'E'}[rng.IntN(3)]
		dst = strconv.AppendFloat(dst, v, format, -1, 64)
	case string:
		dst = writeJSONStringLoosely(dst, rng, v)
	case []any:
		dst = append(dst, '[')
		for i, item := range v {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = writeJSONLoosely(dst, rng, item)
		}
		space()
		dst = append(dst, ']')
	case map[string]any:
		names := make([]string, 0, len(v))
		for name := range v {
			names = append(names, name)
		}
		rng.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
		dst = append(dst, '{')
		for i, name := range names {
			if i > 0 {
				dst = append(dst, ',')
			}
			space()
			dst = writeJSONStringLoosely(dst, rng, name)
			space()
			dst = append(dst, ':')
			dst = writeJSONLoosely(dst, rng, v[name])
		}
		space()
		dst = append(dst, '}')
	}
	space()
	return dst
}

func writeJSONStringLoosely(dst []byte, rng *rand.Rand, s string) []byte {
	dst = append(dst, '"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			dst = append(dst, '\\', byte(r))
		case r < 0x20 || rng.IntN(4) == 0:
			// A \u escape, as a surrogate pair above U+FFFF, in upper or lower case.
			units := []rune{r}
			if r >= 0x10000 {
				units = []rune{0xd800 + (r-0x10000)>>10, 0xdc00 + (r-0x10000)&0x3ff}
			}
			for _, u := range units {
				digits := strconv.FormatInt(int64(u), 16)
				if rng.IntN(2) == 0 {
					digits = strings.ToUpper(digits)
				}
				dst = append(dst, '\\', 'u')
				dst = append(dst, strings.Repeat("0", 4-len(digits))...)
				dst = append(dst, digits...)
			}
		case r == '/' && rng.IntN(2) == 0:
			dst = append(dst, '\\', '/')
		default:
			dst = append(dst, string(r)...)
		}
	}
	return append(dst, '"')
}
