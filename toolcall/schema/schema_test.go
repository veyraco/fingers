package schema

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"regexp/syntax"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
)

func TestParseRefusesWhatIsNoJSON(t *testing.T) {
	for _, src := range []string{
		"", " ", "nul", "+1", "01", "1.", ".5", "1e", "-", `"a`, "\"a\nb\"", `"\x"`, `"\u12"`, "[1,]", "[1 2]", "{", `{"a"}`,
		`{"a":1,}`, `{a:1}`, "1 2", "\u00a01", strings.Repeat("[", maxDepth+1) + strings.Repeat("]", maxDepth+1),
	} {
		if v, err := Parse([]byte(src)); !errors.Is(err, ErrJSON) {
			t.Errorf("%.40q gave %v and %v", src, v, err)
		} else if len(src) > 3 && strings.Contains(err.Error(), src) {
			t.Errorf("%.40q is quoted in the error %q", src, err)
		}
	}
	if _, err := Parse([]byte(strings.Repeat("[", maxDepth) + strings.Repeat("]", maxDepth))); err != nil {
		t.Errorf("%d levels: %v", maxDepth, err)
	}
}

func TestMembersHaveTheOrderOfJavaScript(t *testing.T) {
	for src, want := range map[string]string{
		`{"b":1,"a":2,"b":3}`:                        `{"b":3,"a":2}`,
		`{"b":1,"10":2,"2":3,"01":4,"4294967295":5}`: `{"2":3,"10":2,"b":1,"01":4,"4294967295":5}`,
		`{"a":1,"b":1,"c":1,"d":1,"e":1,"f":1,"g":1,"h":1,"i":1,"j":1,"k":1,"l":1,"a":2}`: `{"a":2,"b":1,"c":1,"d":1,"e":1,"f":1,"g":1,"h":1,"i":1,"j":1,"k":1,"l":1}`,
		`"\ud83d\ude00\ud83d"`: `"😀\ud83d"`,
		`[-0,1e21,1e-7,0.1]`:   `[0,1e+21,1e-7,0.1]`,
	} {
		if got := text(parsed(t, []byte(src))); got != want {
			t.Errorf("%s was written as %s, want %s", src, got, want)
		}
	}
}

func TestAppend(t *testing.T) {
	if _, _, err := Append(nil, parsed(t, []byte(`{"a":[1e999]}`)), 100); !errors.Is(err, ErrInfinite) {
		t.Errorf("an infinite number gave %v", err)
	}
	const src = `{"a":[1,"x",null,"\n\u0001é"],"b":{},"c":[true,-0.5]}`
	v := parsed(t, []byte(src))
	out, n, err := Append([]byte("> "), v, len(src))
	if string(out) != "> "+src || n != 10 || err != nil {
		t.Errorf("got %s with %d values and %v, want %s with 10", out, n, err, src)
	}
	// Whatever does not fit any more, a mark, a name, a text or a number, ends it.
	for limit := range len(src) {
		if out, _, err := Append(nil, v, limit); !errors.Is(err, ErrTooLong) {
			t.Fatalf("a limit of %d bytes gave %s and %v", limit, out, err)
		}
	}
}

// The length of a text is known before it is written.
func TestQuotedLength(t *testing.T) {
	parts := []string{
		"a", "é", "€", "😀", `"`, `\`, "\n", "\t", "\b", "\x01", "\x7f", "\u2028", "\uFFFD",
		"\xff", "\xc3", "\xed", "\xa0", "\xed\xa0\xbd", "\xed\xb8\x80", // no UTF-8: single bytes, and the two halves of a pair
	}
	rng := rand.New(rand.NewPCG(3, 17))
	for range 5_000 {
		s := ""
		for range rng.IntN(8) {
			s += parts[rng.IntN(len(parts))]
		}
		if got, want := quotedLength(s), len(dialect.AppendJSONString(nil, s)); got != want {
			t.Fatalf("%q takes %d bytes, counted %d", s, want, got)
		}
	}
}

// A value whose containers stand at many places has a text of 2^60 parts. The checker makes no such value, and this wall
// does not rely on that: every text of a value ends at its limit. The test hangs or dies when one does not.
func TestSharedContainersEndAtTheLimit(t *testing.T) {
	leaf := strings.Repeat("x", 1_000)
	for name, wrap := range map[string]func(v Value) Value{
		"lists":   func(v Value) Value { return NewArray(v, v) },
		"objects": func(v Value) Value { return NewObject([]string{"b", "a"}, []Value{v, v}) },
	} {
		var shared Value = leaf
		for range 60 {
			shared = wrap(shared)
		}
		const limit = 512 << 10
		if out, _, err := Append(nil, shared, limit); out != nil || !errors.Is(err, ErrTooLong) {
			t.Errorf("%s: %d bytes and %v", name, len(out), err)
		}
		w := writer{room: limit}
		if w.value(shared) || len(w.text) > limit || len(w.text) < limit-2*len(leaf) {
			t.Errorf("%s: the writer stopped after %d bytes", name, len(w.text))
		}
		for use, run := range map[string]func(c *checker){
			"uniqueItems":     func(c *checker) { c.unique(append(parsed(t, []byte(`[`+numbers(20)+`]`)).(*Array).items, shared)) },
			"a message":       func(c *checker) { c.text(shared) },
			"a list of enum":  func(c *checker) { c.listValues([]Value{1.0, shared}) },
			"a list of types": func(c *checker) { c.typeList(NewArray("string", shared)) },
		} {
			c := (&Schema{}).checker()
			c.kept.used = maxCheckBytes - limit // what is left of the budget is the limit
			run(c)
			if !errors.Is(c.err, ErrTooMuchWork) || c.steps > 10_000 {
				t.Errorf("%s in %s gave %v after %d steps", name, use, c.err, c.steps)
			}
		}
	}
}

// Long numbers in another base are refused by their length. The longest ones that a double can hold are read.
func TestNumbersOfOtherBases(t *testing.T) {
	zeros := func(n int) string { return strings.Repeat("0", n) }
	for _, c := range []struct {
		text string
		want float64
		ok   bool
	}{
		{"0x" + zeros(1_000) + "1f", 31, true},
		{"0x" + zeros(300), 0, true},
		{"0x" + strings.Repeat("f", 13) + "8" + zeros(242), math.MaxFloat64, true}, // 256 digits
		{"0x" + strings.Repeat("f", 256), 0, false},
		{"0x1" + zeros(256), 0, false}, // 2^1024
		{"0o1" + zeros(341), math.Ldexp(1, 1023), true},
		{"0o2" + zeros(341), 0, false},
		{"0o1" + zeros(342), 0, false},
		{"0b1" + zeros(1023), math.Ldexp(1, 1023), true},
		{"0b1" + zeros(1024), 0, false},
		{"0x" + strings.Repeat("f", 1<<20), 0, false},
	} {
		if got, ok := numberOf(c.text); ok != c.ok || ok && got != c.want {
			t.Errorf("%.20s... with %d characters is %v (%v), want %v (%v)", c.text, len(c.text), got, ok, c.want, c.ok)
		}
	}
}

// What a keyword accepts and refuses, for the keywords the corpora do not cover.
func TestKeywords(t *testing.T) {
	for _, c := range []struct {
		schema   string
		fits     string // values as one JSON array
		fitsNot  string
		keywords string // of the errors of the values that do not fit
	}{
		{`{"minLength":2,"maxLength":3}`, `["ab","😀😀","\ud83dab",1]`, `["a","abcd","😀"]`, "minLength maxLength minLength"},
		{`{"exclusiveMinimum":1,"exclusiveMaximum":2}`, `[1.5,"x"]`, `[1,2]`, "exclusiveMinimum exclusiveMaximum"},
		{`{"multipleOf":0.0001}`, `[0.0075,1,1e22]`, `[0.00015]`, "multipleOf"},
		{`{"multipleOf":7}`, `[49,0]`, `[50]`, "multipleOf"},
		{`{"prefixItems":[{"type":"string"}],"items":false}`, `[["a"],[]]`, `[["a",1],[1]]`, "false type"},
		{`{"items":[{"type":"string"}],"additionalItems":{"type":"number"}}`, `[["a",1]]`, `[["a","b"]]`, "type"},
		{`{"contains":{"const":1},"maxContains":2}`, `[[1],[1,2,1]]`, `[[],[1,1,1]]`, "contains contains"},
		{`{"contains":{"const":1},"minContains":0}`, `[[]]`, `[]`, ""},
		{`{"uniqueItems":true}`, `[[1,"1",{"a":1,"b":2}]]`, `[[{"a":1,"b":2},{"b":2,"a":1}],[0,1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,3]]`,
			"uniqueItems uniqueItems"},
		{`{"maxItems":1,"minItems":1}`, `[[1]]`, `[[],[1,2]]`, "minItems maxItems"},
		{`{"maxProperties":1,"propertyNames":{"pattern":"^a"}}`, `[{"ab":1}]`, `[{"b":1},{"a":1,"ab":1}]`, "propertyNames maxProperties"},
		{`{"patternProperties":{"^n":{"type":"number"}},"additionalProperties":false}`, `[{"n1":1}]`, `[{"n1":"a"},{"x":1}]`,
			"type additionalProperties"},
		{`{"dependentRequired":{"a":["b"]}}`, `[{"b":1},{"a":1,"b":1}]`, `[{"a":1}]`, "dependentRequired"},
		{`{"dependencies":{"a":["b"],"c":{"required":["d"]}}}`, `[{}]`, `[{"a":1},{"c":1}]`, "dependentRequired required"},
		{`{"dependentSchemas":{"a":{"required":["b"]}}}`, `[{}]`, `[{"a":1}]`, "required"},
		{`{"not":{"type":"string"}}`, `[1]`, `["a"]`, "not"},
		{`{"if":{"type":"string"},"then":{"minLength":2},"else":{"minimum":1}}`, `["ab",1]`, `["a",0]`, "minLength minimum"},
		{`{"oneOf":[{"minimum":1},{"minimum":2}]}`, `[1]`, `[3]`, "oneOf"},
		{`{"allOf":[{"properties":{"a":true}}],"unevaluatedProperties":false}`, `[{"a":1}]`, `[{"a":1,"b":1}]`, "unevaluatedProperties"},
		{`{"anyOf":[{"properties":{"a":{"const":1}},"required":["a"]},{"properties":{"b":true}}],"unevaluatedProperties":false}`,
			`[{"a":1,"b":1}]`, `[{"a":2,"b":1}]`, "unevaluatedProperties"},
		{`{"prefixItems":[true],"contains":{"type":"string"},"unevaluatedItems":false}`, `[[1,"a"]]`, `[[1,"a",2]]`, "unevaluatedItems"},
		{`{"$dynamicRef":"#n","$defs":{"n":{"$dynamicAnchor":"n","type":"number"}}}`, `[1]`, `["a"]`, "$dynamicRef"},
		{`{"$id":"https://a.invalid/x/","$ref":"y#z","$defs":{"y":{"$id":"y","$defs":{"z":{"$anchor":"z","type":"null"}}}}}`,
			`[null]`, `[1]`, "type"},
		{`{"$ref":"#/$defs/a~1b%25/0","$defs":{"a/b%":[{"type":"null"}]}}`, `[null]`, `[1]`, "type"},
		{`{"type":["string","null"]}`, `["a",null]`, `[1]`, "type"},
		{`false`, `[]`, `[1]`, "false"},
		{`{"pattern":"(?=a)b"}`, `["x"]`, `[]`, ""}, // Go cannot express it: not checked
	} {
		s := compiled(t, []byte(c.schema))
		for _, v := range parsed(t, []byte(c.fits)).(*Array).items {
			if errs, err := s.Validate(v); err != nil || len(errs) > 0 {
				t.Errorf("%s refuses %s: %v %v", c.schema, text(v), errs, err)
			}
		}
		var keywords []string
		for _, v := range parsed(t, []byte(c.fitsNot)).(*Array).items {
			errs, err := s.Validate(v)
			if err != nil || len(errs) != 1 {
				t.Errorf("%s with %s gave %v %v, want one error", c.schema, text(v), errs, err)
			}
			for _, e := range errs {
				keywords = append(keywords, e.Keyword)
			}
		}
		if got := strings.Join(keywords, " "); got != c.keywords {
			t.Errorf("%s failed with %q, want %q", c.schema, got, c.keywords)
		}
	}
}

func TestFormats(t *testing.T) {
	for _, c := range []struct{ format, good, bad string }{
		{"date", "2024-02-29 2026-12-31", "2023-02-29 2026-13-01 2026-1-1 2026-04-31"},
		{"time", "23:59:60Z 10:00:00.5+01:00 00:29:60+00:30", "10:00:00 24:00:00Z 22:59:60Z 10:00Z"},
		{"date-time", "2026-01-01T00:00:00Z 2026-01-01t00:00:00-08:00", "2026-01-01 2026-01-01_00:00:00Z 2026-01-01T00:00:00"},
		{"duration", "P1Y2M3D P1W PT1H30M P1DT5S", "P PT P1H P1W1D 1D"},
		{"email", "a.b@example.com x+y@[127.0.0.1] \"a\"@b", "a@ @b a..b@c a@-b.c"},
		{"idn-email", "\u00fc@b\u00fccher.example", "a@ b"},
		{"hostname", "a example.com a-b.c", "-a a-.b a..b \u00fc.de"},
		{"idn-hostname", "b\u00fccher.example a.b", "-a a..b a_b"},
		{"ipv4", "0.0.0.0 255.1.2.3", "256.1.1.1 1.1.1 01.1.1.1"},
		{"ipv6", "::1 1:2:3:4:5:6:7:8 ::ffff:1.2.3.4", "1.2.3.4 fe80::1%eth0 ::1::"},
		{"uri", "https://a.b/c?d=e#f mailto:x@y urn:a:b http://[::1]:80/", "//a/b /a a http://a|b/ http://[::1 http://a/%zz"},
		{"uri-reference", "//a/b /a a#b ?x a/b:c", "a|b 1:b %"},
		{"iri", "https://\u00fc/\u00fc", "/\u00fc"},
		{"iri-reference", "/\u00fc", "|"},
		{"uri-template", "/a/{b}{?c,d*,e:3} plain", "{ /a/{ {-a}"},
		{"url", "https://a.b/ data:x", "https:// a /a"},
		{"uuid", "0f8fad5b-d9cb-469f-a165-70867728950e", "0f8fad5bd9cb469fa16570867728950e"},
		{"json-pointer", "/a/~0~1", "a /~2"},
		{"json-pointer-uri-fragment", "#/a%20 #", "/a #a"},
		{"relative-json-pointer", "0# 1/a 2", "01 -1 a"},
		{"regex", "^a+$ (?=a)", "( [a a**"},
		{"no-such-format", "x", ""},
	} {
		for _, s := range strings.Fields(c.good) {
			if !hasFormat(c.format, s) {
				t.Errorf("%s refuses %q", c.format, s)
			}
		}
		for _, s := range strings.Fields(c.bad) {
			if hasFormat(c.format, s) {
				t.Errorf("%s accepts %q", c.format, s)
			}
		}
	}
}

func TestPatternsReadAsInECMAScript(t *testing.T) {
	for _, c := range []struct{ pattern, matches, not string }{
		{`^\u0041\x42\cJ?$`, "AB", "ab"},
		{`^\u{1F600}$`, "\U0001F600", "u"},
		{`^\ud83d\ude00$`, "\U0001F600", "x"},
		{`^\s$`, "\u00a0", "a"},
		{`^[^\S]$`, "\u3000", "a"},
		{`^[\w-.]+$`, "a-.", "a b"},
		{`^[\s-x]$`, "-", "b"},
		{`^.$`, "a", "\u2028"},
		{`^[^]$`, "\n", ""},
		{`^[[a]$`, "[", "b"},
		{`^\a\/$`, "a/", "\a/"},
		{`^(?<year>\d{4})$`, "2026", "26"},
		{`^\p{Script=Greek}\p{L}$`, "\u03b1a", "aa"},
	} {
		re := (&Schema{}).checker().pattern(c.pattern).re
		if re == nil {
			t.Errorf("%s has no form in Go", c.pattern)
			continue
		}
		if !re.MatchString(c.matches) || re.MatchString(c.not) {
			t.Errorf("%s: %q matches: %v, %q matches: %v", c.pattern, c.matches, re.MatchString(c.matches), c.not, re.MatchString(c.not))
		}
	}
	for _, pattern := range []string{`(?=a)`, `(?<!a)b`, `(a)\1`, `\k<a>`, `a{2000}`, `(`, `\`} {
		if (&Schema{}).checker().pattern(pattern).re != nil {
			t.Errorf("%s has a form in Go", pattern)
		}
	}
}

// The size of a pattern is known before it is compiled, and one above a limit is not checked: it neither refuses a value
// nor counts as a mistake of the schema.
func TestLargePatternsAreNotChecked(t *testing.T) {
	for _, pattern := range []string{`(?:` + strings.Repeat("a", 3_000) + `){1000}`, strings.Repeat(`\p{L}`, maxPatternSource/5+1)} {
		c := (&Schema{}).checker()
		if c.pattern(pattern).re != nil || c.err != nil {
			t.Errorf("%.20q was compiled, or gave %v", pattern, c.err)
		}
		if !hasFormat("regex", pattern) {
			t.Errorf("%.20q counts as no pattern", pattern)
		}
	}
	for _, pattern := range []string{
		`a`, `^[a-z]+$`, `(a|b?)*`, `(?:ab){3,}`, `a{2,5}`, `a{0}`, `(?:a|bc|)d*?`, `(?i)^straße$`, `((x)*)+\b`, `^\p{L}{1,99}$`, ``,
		`^(?:[A-Za-z0-9+/]{4}){1,250}$`,
	} {
		text, _, _, state := readPattern(pattern)
		if state != patternOK {
			t.Errorf("%s was not read", pattern)
			continue
		}
		tree, err := syntax.Parse(text, syntax.Perl)
		if err != nil {
			t.Fatal(err)
		}
		program, err := syntax.Compile(tree.Simplify())
		if err != nil {
			t.Fatal(err)
		}
		// Go adds one instruction for a failure and one for a match.
		if counted, made := new(patternSize).add(tree), len(program.Inst)-2; counted < made {
			t.Errorf("%s counts %d instructions, Go makes %d", pattern, counted, made)
		}
		// Only a program that begins with the start of the text gets a second one, which is not counted.
		if program.Inst[program.Start].Op != syntax.InstNop {
			t.Errorf("%s begins with %v", pattern, program.Inst[program.Start].Op)
		}
	}
}

// A match counts with the size of the pattern also when the text is empty: Go goes through the start of every alternative
// before the first character.
func TestAMatchCountsTheSizeOfItsPattern(t *testing.T) {
	for _, c := range []struct{ bytes, instructions, want int }{
		{0, 0, 1}, {0, 1_000, 1}, {0, 10_000, 10}, {3, 1_024, 5}, {1_024, 9_000, 9_009},
	} {
		if got := matchWork(strings.Repeat("a", c.bytes), c.instructions); got != c.want {
			t.Errorf("%d bytes and %d instructions count as %d visits, want %d", c.bytes, c.instructions, got, c.want)
		}
	}
	const large = `(?:abcdefgh){1000}`
	c := (&Schema{}).checker()
	if matched, checked := c.match(large, ""); matched || !checked {
		t.Fatalf("matched %v, checked %v", matched, checked)
	}
	if want := 1 + c.patterns[large].instructions/textPiece; c.steps != want || want < 8 {
		t.Errorf("an empty text against a large pattern counts as %d visits, want %d", c.steps, want)
	}
}

func TestCompileRefuses(t *testing.T) {
	for _, src := range []string{"", "1", `"a"`, "[]", "null", "{"} {
		if _, err := Compile([]byte(src)); !errors.Is(err, ErrBadSchema) {
			t.Errorf("%q gave %v", src, err)
		}
	}
	if _, _, err := compiled(t, []byte(`{"properties":{"a":7}}`)).Check(parsed(t, []byte(`{"a":1}`))); !errors.Is(err, ErrBadSchema) {
		t.Errorf("a number in place of a schema gave %v", err)
	}
	// Each of the 1,000 children is kept with the whole base, which would be 20 MB.
	var children strings.Builder
	for i := range 1_000 {
		fmt.Fprintf(&children, `,{"$id":"a%d"}`, i)
	}
	identifiers := `{"$id":"https://a.invalid/` + strings.Repeat("x", 20_000) + `/","allOf":[` + children.String()[1:] + `]}`
	anchors := strings.ReplaceAll(identifiers, `{"$id":"a`, `{"$anchor":"a`)
	for _, src := range []string{identifiers, anchors, `{"title":"` + strings.Repeat("x", maxSchemaBytes) + `"}`} {
		if _, err := Compile([]byte(src)); !errors.Is(err, ErrSchemaTooLarge) || !errors.Is(err, ErrBadSchema) {
			t.Errorf("%.40s... with %d bytes gave %v", src, len(src), err)
		}
	}
}

// Schemas that lead back to themselves, or that explode, end quickly. The test hangs or dies when one does not.
func TestHostileSchemasEnd(t *testing.T) {
	deep := strings.Repeat(`{"next":`, 400) + `"leaf"` + strings.Repeat(`}`, 400)
	wide := `["x"` + strings.Repeat(`,"x"`, 20_000) + `]`
	// Every level names the next one twice, so its errors would double 40 times.
	var doubled strings.Builder
	for i := range 40 {
		fmt.Fprintf(&doubled, `"a%d":{"allOf":[{"$ref":"#/$defs/a%d"},{"$ref":"#/$defs/a%d"}]},`, i, i+1, i+1)
	}
	for _, c := range []struct{ schema, value string }{
		{`{"$ref":"#"}`, `{"a":1}`},
		{`{"allOf":[{"$ref":"#"}]}`, `1`},
		{`{"anyOf":[{"$ref":"#/$defs/a"},{"type":"number"}],"$defs":{"a":{"$ref":"#"}}}`, `"x"`},
		{`{"type":"array","items":{"$ref":"#"}}`, `1`},
		{`{"type":"array","items":{"anyOf":[{"$ref":"#"},{"type":"array","items":{"$ref":"#"}}]}}`, `"x"`},
		{`{"$ref":"#/$defs/n","$defs":{"n":{"anyOf":[
			{"properties":{"next":{"$ref":"#/$defs/n"},"a":{"type":"number"}},"required":["a"]},
			{"properties":{"next":{"$ref":"#/$defs/n"},"b":{"type":"number"}},"required":["b"]},
			{"properties":{"next":{"$ref":"#/$defs/n"},"c":{"type":"number"}},"required":["c"]}]}}}`, deep},
		{`{"items":{"anyOf":[{"type":"number"},{"type":"boolean"}]}}`, wide},
		{`{"$defs":{"a":{"anyOf":[{"$ref":"#/$defs/b"},{"$ref":"#/$defs/b"}]},"b":{"anyOf":[{"$ref":"#/$defs/a"},{"$ref":"#/$defs/a"}]}},
			"$ref":"#/$defs/a"}`, `{"x":1}`},
		{`{"$ref":"#/$defs/a0","$defs":{` + doubled.String() + `"a40":{"required":["x"]}}}`, `{}`},
	} {
		_, errs, err := compiled(t, []byte(c.schema)).Check(parsed(t, []byte(c.value)))
		if err == nil && len(errs) == 0 {
			t.Errorf("%s accepts %.40s", c.schema, c.value)
		}
		if len(errs) > maxErrors {
			t.Errorf("%s gave %d errors", c.schema, len(errs))
		}
		size := 0
		for _, e := range errs {
			size += len(e.Path) + len(e.Message)
		}
		if size > maxCheckBytes {
			t.Errorf("%s gave %d bytes of errors", c.schema, size)
		}
		if err != nil && !errors.Is(err, ErrTooMuchWork) {
			t.Errorf("%s: %v", c.schema, err)
		}
	}
	// Without references nothing is remembered; only the number of steps ends this one.
	branches := strings.Repeat(`{"type":"number"},`, 4_000) + `{"type":"null"}`
	_, _, err := compiled(t, []byte(`{"items":{"anyOf":[`+branches+`]}}`)).Check(parsed(t, []byte(wide)))
	if !errors.Is(err, ErrTooMuchWork) {
		t.Errorf("a schema with 4,001 branches for 20,001 values gave %v", err)
	}
	// Few errors with long messages: a scalar is explained again for each reference, and the list of each branch is
	// remembered. Only the number of bytes ends these; without it they would keep 32 MB and 40 MB of messages.
	for _, c := range []struct{ literal, refs, branches int }{{8_000, 100, 40}, {40_000, 100, 10}} {
		var named, union strings.Builder
		for i := range c.branches {
			fmt.Fprintf(&named, `,"r%d":{"properties":{"a":{"$ref":"#/$defs/m"}}}`, i)
			fmt.Fprintf(&union, `,{"$ref":"#/$defs/r%d"}`, i)
		}
		src := `{"$defs":{"b":{"const":"` + strings.Repeat("x", c.literal) + `"},"m":{"allOf":[` +
			strings.Repeat(`{"$ref":"#/$defs/b"},`, c.refs-1) + `{"$ref":"#/$defs/b"}]}` + named.String() + `},"anyOf":[` +
			union.String()[1:] + `]}`
		_, _, err := compiled(t, []byte(src)).Check(parsed(t, []byte(`{"a":1}`)))
		if !errors.Is(err, ErrTooMuchWork) {
			t.Errorf("%d branches of %d errors with %d characters each gave %v", c.branches, c.refs, c.literal, err)
		}
	}
	// Coercion turns one value into a number and back into a text, and each time it copies the container and remembers
	// the copy. The references double this. Only the number of bytes ends these; without it they would keep 8 million
	// copied values (131 MB) after a small part of the steps.
	for _, c := range []struct {
		doublings, size int
		object          bool
	}{{12, 1_000, false}, {14, 250, false}, {8, 16_000, false}, {12, 1_000, true}} {
		changes, value := `{"prefixItems":[{"type":"%s"}]}`, `["1"`+strings.Repeat(`,0`, c.size-1)+`]`
		if c.object {
			var members strings.Builder
			for i := range c.size - 1 {
				fmt.Fprintf(&members, `,"m%d":0`, i)
			}
			changes, value = `{"properties":{"x":{"type":"%s"}}}`, `{"x":"1"`+members.String()+`}`
		}
		var chain strings.Builder
		for i := range c.doublings {
			fmt.Fprintf(&chain, `,"p%d":{"allOf":[{"$ref":"#/$defs/p%d"},{"$ref":"#/$defs/p%d"}]}`, i+1, i, i)
		}
		src := fmt.Sprintf(`{"properties":{"a":{"$ref":"#/$defs/p%d"}},"$defs":{"n":%s,"s":%s,"p0":{"allOf":[{"$ref":"#/$defs/n"},{"$ref":"#/$defs/s"}]}%s}}`,
			c.doublings, fmt.Sprintf(changes, "number"), fmt.Sprintf(changes, "string"), chain.String())
		_, _, err := compiled(t, []byte(src)).Check(parsed(t, []byte(`{"a":`+value+`}`)))
		if !errors.Is(err, ErrTooMuchWork) {
			t.Errorf("%d doublings over %d values (object: %v) gave %v", c.doublings, c.size, c.object, err)
		}
	}
}

// Whatever a check keeps is counted, and names, places and items that a keyword walks count as visits. Each schema here
// is valid for its value and small, and ends the check at one of the two limits.
func TestHostileSchemasAreCounted(t *testing.T) {
	object := func(members int) string {
		var out strings.Builder
		for i := range members {
			fmt.Fprintf(&out, `,"m%d":0`, i)
		}
		return `{` + out.String()[1:] + `}`
	}
	// Every level of a chain names the next one twice.
	doubled := func(doublings int, leaf string) string {
		var out strings.Builder
		for i := range doublings {
			fmt.Fprintf(&out, `"p%d":{"allOf":[{"$ref":"#/$defs/p%d"},{"$ref":"#/$defs/p%d"}]},`, i+1, i, i)
		}
		return fmt.Sprintf(`"$ref":"#/$defs/p%d","$defs":{%s"p0":%s}`, doublings, out.String(), leaf)
	}
	var chain, patterns, lists strings.Builder
	for i := range 150 {
		fmt.Fprintf(&chain, `"c%d":{"additionalProperties":true,"$ref":"#/$defs/c%d","unevaluatedProperties":true},`, i, i+1)
	}
	for i := range 100 {
		fmt.Fprintf(&patterns, `,"(?:aaaaaaaa){1000}%d":true`, i)
	}
	for i := range 5 {
		last := `{}`
		if i < 4 {
			last = fmt.Sprintf(`{"$ref":"#/$defs/r%d"}`, i+1)
		}
		fmt.Fprintf(&lists, `,"r%d":%s%s%s`, i, strings.Repeat(`{"items":`, 400), last, strings.Repeat(`}`, 400))
	}
	for _, c := range []struct{ name, schema, value string }{
		{"names behind doubled references", `{` + doubled(12, `{"additionalProperties":true}`) + `,"unevaluatedProperties":false}`, object(1_000)},
		{"uniqueItems behind doubled references", `{` + doubled(13, `{"items":true,"uniqueItems":true}`) + `,"unevaluatedItems":false}`,
			`[` + numbers(1_000) + `]`},
		{"names held by a chain of references", `{"$ref":"#/$defs/c0","$defs":{` + chain.String() + `"c150":true}}`, object(8_000)},
		// Equal scalars are one pair, but each of them becomes 2,000 lists of its own (3 GB as counted).
		{"lists that one conversion made", `{"properties":{"a":{"items":{"$ref":"#/$defs/r0"}}},"$defs":{` + lists.String()[1:] + `}}`,
			`{"a":["x"` + strings.Repeat(`,"x"`, 19_999) + `]}`},
		// The first branch makes a list of each scalar. If these were one list, the second would convert it only once, and
		// each other item would get the 2,000 lists around it without a count.
		{"lists around lists that one conversion made", `{"properties":{"a":{"allOf":[{"items":{"$ref":"#/$defs/one"}},` +
			`{"items":{"$ref":"#/$defs/r0"}}]}},"$defs":{"one":{"type":"array"}` + lists.String() + `}}`,
			`{"a":["x"` + strings.Repeat(`,"x"`, 19_999) + `]}`},
		{"many patterns", `{"patternProperties":{` + patterns.String()[1:] + `}}`, `{"x":1}`},
	} {
		if _, _, err := compiled(t, []byte(c.schema)).Check(parsed(t, []byte(c.value))); !errors.Is(err, ErrTooMuchWork) {
			t.Errorf("%s gave %v", c.name, err)
		}
	}
	// The path of every level holds the long name.
	deep := `{"` + strings.Repeat("x", 200_000) + `":` + strings.Repeat(`{"a":`, 400) + `1` + strings.Repeat(`}`, 401)
	_, _, err := compiled(t, []byte(`{"type":"object","additionalProperties":{"$ref":"#"}}`)).Check(parsed(t, []byte(deep)))
	if !errors.Is(err, ErrTooMuchWork) {
		t.Errorf("400 paths with a name of 200,000 bytes gave %v", err)
	}
	// What a schema looked at is given back: 150 branches in turn may each look at 8,000 names.
	branch := `{"additionalProperties":true,"unevaluatedProperties":false}`
	_, errs, err := compiled(t, []byte(`{"allOf":[`+branch+strings.Repeat(`,`+branch, 149)+`]}`)).Check(parsed(t, []byte(object(8_000))))
	if err != nil || len(errs) > 0 {
		t.Errorf("150 branches in turn gave %d errors and %v", len(errs), err)
	}
}

// Work inside one visit that grows with the schema or the value counts in proportion to its length. Each schema here is
// below the limit of Compile and reaches few schema nodes, so without that count its check would go on to the end.
func TestLongWorkIsCounted(t *testing.T) {
	names := make([]string, 20_000)
	for i := range names {
		names[i] = fmt.Sprintf(`"m%d"`, i)
	}
	list := strings.Join(names, ",")
	const large = `(?:abcdefgh){1000}`
	validate := func(s *Schema, v Value) error { _, err := s.Validate(v); return err }
	coerce := func(s *Schema, v Value) error { _, err := s.Coerce(v); return err }
	for _, c := range []struct {
		name, schema, value string
		run                 func(s *Schema, v Value) error
	}{
		{"a long enum", `{"items":{"not":{"enum":[` + numbers(40_000) + `]}}}`, `[-1` + strings.Repeat(`,-1`, 199) + `]`, validate},
		{"a long enum in the coercion", `{"items":{"enum":[` + numbers(40_000) + `]}}`, `["x"` + strings.Repeat(`,"x"`, 199) + `]`, coerce},
		{"a long const", `{"items":{"allOf":[true` + strings.Repeat(`,{"not":{"const":[`+numbers(4_000)+`,1]}}`, 11) + `]}}`,
			`[[]` + strings.Repeat(`,[`+numbers(4_000)+`,2]`, 130) + `]`, validate},
		// The marks for unevaluatedProperties keep the result of a reference from being remembered.
		{"a long required", `{"unevaluatedProperties":true,"$defs":{"r":{"required":[` + list + `]}},"allOf":[{"$ref":"#/$defs/r"}` +
			strings.Repeat(`,{"$ref":"#/$defs/r"}`, 299) + `]}`, `{` + strings.ReplaceAll(list, `",`, `":0,`) + `:0}`, validate},
		{"a long list of types", `{"items":{"type":["null"` + strings.Repeat(`,"null"`, 30_000) + `,"number"]}}`, `[` + numbers(200) + `]`, validate},
		{"a long text for many patterns", `{"allOf":[{"not":{"pattern":"b"}}` + strings.Repeat(`,{"not":{"pattern":"b"}}`, 9_000) + `]}`,
			`"` + strings.Repeat("a", 1<<20) + `"`, validate},
		// A match of 1 KiB with 9,000 instructions counts as 9,000 visits.
		{"a large pattern for a text", `{"allOf":[true` + strings.Repeat(`,{"not":{"pattern":"`+large+`"}}`, 600) + `]}`,
			`"` + strings.Repeat("b", 1<<10) + `"`, validate},
		{"a large pattern for names", `{"patternProperties":{"` + large + `":true}}`,
			`{` + strings.ReplaceAll(strings.Join(names[:600], ","), `",`, strings.Repeat("b", 1<<10)+`":0,`) + `:0}`, validate},
		{"a text that is read as a pattern", `{"allOf":[true` + strings.Repeat(`,{"format":"regex"}`, 100) + `]}`,
			`"` + strings.Repeat("a", maxPatternSource) + `"`, validate},
	} {
		if len(c.schema) >= maxSchemaBytes {
			t.Fatalf("%s: the schema has %d bytes", c.name, len(c.schema))
		}
		if err := c.run(compiled(t, []byte(c.schema)), parsed(t, []byte(c.value))); !errors.Is(err, ErrTooMuchWork) {
			t.Errorf("%s gave %v", c.name, err)
		}
	}
	// Large and honest: long lists, long texts, and as many values as arguments may have.
	declared := strings.ReplaceAll(strings.Join(names[:100], ","), `",`, `":{"type":"integer"},`) + `:{"type":"integer"}`
	object := `{` + strings.ReplaceAll(strings.Join(names[:100], ","), `",`, `":1,`) + `:1}`
	for _, c := range []struct{ name, schema, value string }{
		{"65,000 values of an enum of 20", `{"type":"array","items":{"type":"string","enum":[` + strings.Join(names[:20], ",") + `]}}`,
			`[` + strings.Repeat(strings.Join(names[:20], ",")+`,`, 3_249) + strings.Join(names[:20], ",") + `]`},
		{"1,000 values of an enum of 1,000", `{"items":{"enum":[` + numbers(1_000) + `]}}`, `[` + numbers(1_000) + `]`},
		{"600 objects with 100 required members", `{"items":{"type":"object","properties":{` + declared + `},"required":[` +
			strings.Join(names[:100], ",") + `],"additionalProperties":false}}`, `[` + strings.Repeat(object+`,`, 599) + object + `]`},
		{"a text of 400 KB", `{"type":"string","minLength":1,"maxLength":500000,"pattern":"^[a-z ]"}`, `"` + strings.Repeat("some text ", 40_000) + `"`},
		{"20,000 names with a pattern", `{"propertyNames":{"pattern":"^m[0-9]"},"additionalProperties":{"type":"number"}}`,
			`{` + strings.ReplaceAll(list, `",`, `":0,`) + `:0}`},
		{"300 texts for a pattern of 2,500 instructions", `{"items":{"type":"string","pattern":"^(?:[A-Za-z0-9+/]{4}){1,250}$"}}`,
			`["` + strings.Repeat("QUJD", 250) + `"` + strings.Repeat(`,"`+strings.Repeat("QUJD", 250)+`"`, 299) + `]`},
		{"65,000 texts for a short pattern", `{"items":{"type":"string","pattern":"^[0-9]{4}-[0-9]{2}-[0-9]{2}$"}}`,
			`["2026-01-01"` + strings.Repeat(`,"2026-01-01"`, 64_999) + `]`},
		{"5,000 patterns", `{"items":{"type":"string","format":"regex"}}`, `["^[a-z]+(-[a-z]+)*$"` + strings.Repeat(`,"^[a-z]+(-[a-z]+)*$"`, 4_999) + `]`},
		{"a text of 400 KB that is too long to be read as a pattern", `{"format":"regex"}`, `"` + strings.Repeat("some text ", 40_000) + `"`},
		{"65,000 unique items", `{"uniqueItems":true,"items":{"type":"number"}}`, `[` + numbers(65_000) + `]`},
	} {
		if _, errs, err := compiled(t, []byte(c.schema)).Check(parsed(t, []byte(c.value))); err != nil || len(errs) > 0 {
			t.Errorf("%s gave %d errors and %v", c.name, len(errs), err)
		}
	}
}

// numbers returns 0,1,2 and so on.
func numbers(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprint(i)
	}
	return strings.Join(out, ",")
}

// A stack that grows above its limit ends the whole process, and nothing can catch that. The number of open visits stops
// a recursion long before. The limit of the stack is lowered for this test, so that the test also fails, by ending the
// process, when a visit takes more of it than levelBytes says, by about a half.
func TestDeepRecursionEnds(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(64 << 20))
	wrapped := func(schema string) string {
		return strings.Repeat(`{"allOf":[`, 200) + schema + strings.Repeat(`]}`, 200)
	}
	// Every round turns the item into a number and back into a text, so the list is a new one each time.
	changing := `{"properties":{"a":{"$ref":"#/$defs/r"}},"$defs":{"r":{"allOf":[{"prefixItems":[{"type":"number"}]},` +
		`{"prefixItems":[{"type":"string"}]},` + wrapped(`{"$ref":"#/$defs/r"}`) + `]}}}`
	if _, _, err := compiled(t, []byte(changing)).Check(parsed(t, []byte(`{"a":["1"]}`))); !errors.Is(err, ErrTooMuchWork) {
		t.Errorf("a list that changes in every round gave %v", err)
	}
	list := strings.Repeat(`{"next":`, 400) + `null` + strings.Repeat(`}`, 400)
	nested := compiled(t, []byte(`{"properties":{"next":`+wrapped(`{"$ref":"#"}`)+`}}`))
	if _, err := nested.Validate(parsed(t, []byte(list))); !errors.Is(err, ErrTooMuchWork) {
		t.Errorf("400 levels with 201 schemas each gave %v", err)
	}
	// Arguments that are nested nearly as deeply as they may be, against a schema people write.
	const levels = 500
	list = strings.Repeat(`{"v":"1","next":`, levels) + `null` + strings.Repeat(`}`, levels)
	v, errs, err := compiled(t, []byte(`{"$ref":"#/$defs/n","$defs":{"n":{"anyOf":[{"type":"null"},`+
		`{"type":"object","properties":{"v":{"type":"number"},"next":{"$ref":"#/$defs/n"}},"required":["v","next"]}]}}}`)).
		Check(parsed(t, []byte(list)))
	if err != nil || len(errs) > 0 {
		t.Fatalf("a list of %d levels gave %d errors and %v", levels, len(errs), err)
	}
	if got := strings.Count(text(v), `"v":1,`); got != levels {
		t.Errorf("%d of %d levels were coerced", got, levels)
	}
}

// As many values as arguments may have, each of them in the wrong type and behind a reference, stay below the limits.
func TestManyValuesAreCoerced(t *testing.T) {
	const n = 65_000
	var list strings.Builder
	for i := range n {
		fmt.Fprintf(&list, `,"%d"`, i)
	}
	v, errs, err := compiled(t, []byte(`{"items":{"$ref":"#/$defs/n"},"$defs":{"n":{"type":"number"}}}`)).
		Check(parsed(t, []byte(`[`+list.String()[1:]+`]`)))
	if err != nil || len(errs) > 0 {
		t.Fatalf("got %d errors and %v", len(errs), err)
	}
	if last := v.(*Array).items[n-1]; last != float64(n-1) {
		t.Errorf("the last value is %v", last)
	}
	// Equal scalars are converted once by a reference, but each of them becomes a list of its own.
	v, errs, err = compiled(t, []byte(`{"items":{"$ref":"#/$defs/l"},"$defs":{"l":{"type":"array","items":{"type":"string"}}}}`)).
		Check(parsed(t, []byte(`["x"`+strings.Repeat(`,"x"`, n-1)+`]`)))
	if err != nil || len(errs) > 0 {
		t.Fatalf("equal scalars gave %d errors and %v", len(errs), err)
	}
	if got := strings.Count(text(v), `["x"]`); got != n {
		t.Errorf("%d of %d scalars became a list", got, n)
	}
	lists := map[Value]bool{}
	for _, item := range v.(*Array).items {
		lists[item] = true
	}
	if len(lists) != n {
		t.Errorf("%d scalars share %d lists", n, len(lists))
	}
}

// Coercion settles: the arguments it returns are not changed by a second run when they fit, and what is written as
// JSON is what core.CanonicalJSON takes.
func TestCoercionSettles(t *testing.T) {
	schemas := []string{
		`{"type":"object","properties":{"a":{"type":"integer"},"b":{"type":"array","items":{"type":"string"}},"c":{"type":"boolean"}}}`,
		`{"type":"object","properties":{"a":{"anyOf":[{"type":"number"},{"type":"null"}]},"b":{"type":["string","null"]},"c":{"const":1}}}`,
		`{"type":"object","additionalProperties":{"type":"number"}}`,
	}
	rng := rand.New(rand.NewPCG(1, 17))
	var value func(depth int) Value
	value = func(depth int) Value {
		switch rng.IntN(8 - 2*min(depth, 1)) {
		case 0:
			return nil
		case 1:
			return rng.IntN(2) == 0
		case 2:
			return float64(rng.IntN(5)) / 2
		case 3:
			return []Value{"", "1", "true", "2.5", "x", "null"}[rng.IntN(6)]
		case 4, 5:
			return float64(rng.IntN(3))
		case 6:
			return NewArray(value(depth+1), value(depth+1))
		}
		return NewObject([]string{"a", "b"}, []Value{value(depth + 1), value(depth + 1)})
	}
	for range 3000 {
		src := schemas[rng.IntN(len(schemas))]
		s := compiled(t, []byte(src))
		v := NewObject([]string{"a", "b", "c"}, []Value{value(0), value(0), value(0)})
		before := text(v)
		once, errs, err := s.Check(v)
		if err != nil {
			t.Fatal(err)
		}
		if text(v) != before {
			t.Fatalf("%s was changed in place", before)
		}
		if len(errs) > 0 {
			continue
		}
		if twice, _, _ := s.Check(once); !same(once, twice) {
			t.Fatalf("%s: %s became %s and then %s", src, before, text(once), text(twice))
		}
		out, _, err := Append(nil, once, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := core.CanonicalJSON(out); err != nil {
			t.Fatalf("%s has no canonical form: %v", out, err)
		}
	}
}

// A stream shows the same in the end however its text was cut, and what it showed never changes.
func TestStreamDoesNotDependOnTheCuts(t *testing.T) {
	const src = `{"path":"a\u00e9\ud83d\ude00b","n":-12.5e+2,"list":[1,true,null,{"x":"y\n"}],"path":"second","deep":{"a":{"b":[[]]}}}`
	want, err := ParseArguments([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(2, 17))
	for range 300 {
		var s Stream
		type view struct {
			value *Object
			text  string
		}
		var views []view
		for rest := src; rest != ""; {
			n := 1 + rng.IntN(min(len(rest), 9))
			got := s.Append(rest[:n])
			views = append(views, view{got, text(got)})
			rest = rest[n:]
		}
		if got := s.Arguments(); !same(got, want) {
			t.Fatalf("the stream shows %s, want %s", text(got), text(want))
		}
		for _, v := range views {
			if text(v.value) != v.text {
				t.Fatalf("%s was changed to %s", v.text, text(v.value))
			}
		}
	}
}

func TestStreamReplace(t *testing.T) {
	var s Stream
	s.Append(`{"a":1`)
	if added, continued := s.Replace(`{"a":12}`); added != "2}" || !continued {
		t.Errorf("got %q, %v", added, continued)
	}
	if added, continued := s.Replace(`{"b":1}`); added != "" || continued {
		t.Errorf("got %q, %v", added, continued)
	}
	if got := text(s.Arguments()); got != `{"b":1}` || s.Text() != `{"b":1}` {
		t.Errorf("the stream shows %s of %s", got, s.Text())
	}
}

// The number of copied values must grow with the length of the stream, not with its square.
func TestStreamWorkIsLinear(t *testing.T) {
	var s Stream
	s.Append(`{"a":[`)
	copied := 0
	var last *Object
	const n = 20_000
	for range n {
		if got := s.Append("1,"); got != last {
			list, _ := got.Get("a")
			copied += len(list.(*Array).items)
			last = got
		}
	}
	if limit := n * (creditPiece + 2*creditByte); copied > limit {
		t.Errorf("%d values were copied for %d pieces, want at most %d", copied, n, limit)
	}
	s.Append("1]}")
	if list, _ := s.Arguments().Get("a"); len(list.(*Array).items) != n+1 {
		t.Errorf("the finished list shows %d values, want %d", len(list.(*Array).items), n+1)
	}
}

func TestMultiplesAreExact(t *testing.T) {
	for _, c := range []struct {
		v, d float64
		want bool
	}{{0.3, 0.1, true}, {19.99, 0.01, true}, {1e300, 1e-300, true}, {0.35, 0.1, false}} {
		if got := isMultiple(c.v, c.d); got != c.want {
			t.Errorf("%v is a multiple of %v: %v", c.v, c.d, got)
		}
	}
}

func BenchmarkCheckEdit(b *testing.B) {
	s, err := Compile([]byte(`{"type":"object","properties":{"path":{"type":"string"},"edits":{"type":"array","items":{"type":"object",
		"properties":{"oldText":{"type":"string"},"newText":{"type":"string"}},"required":["oldText","newText"]}}},"required":["path","edits"]}`))
	if err != nil {
		b.Fatal(err)
	}
	edits := make([]string, 50)
	for i := range edits {
		edits[i] = fmt.Sprintf(`{"oldText":"line %d","newText":"other %d"}`, i, i)
	}
	src := []byte(`{"path":"a.go","edits":[` + strings.Join(edits, ",") + `]}`)
	b.ReportAllocs()
	for b.Loop() {
		v, err := ParseArguments(src)
		if err != nil {
			b.Fatal(err)
		}
		if _, errs, err := s.Check(v); err != nil || len(errs) > 0 {
			b.Fatal(errs, err)
		}
	}
}
