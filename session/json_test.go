package session

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

// randomSpace returns white space, mostly none.
func randomSpace(rng *rand.Rand) string {
	return []string{"", "", "", " ", "\t", " \r "}[rng.IntN(6)]
}

// randomString returns the text of a JSON string, with escapes and with bytes that mean
// something outside of strings.
func randomString(rng *rand.Rand) string {
	pieces := []string{"a", "é", "😀", "\u2028", "{", "}", "[", "]", ",", ":", " ",
		`\"`, `\\`, `\/`, `\b`, `\f`, `\n`, `\r`, `\t`, `\u0041`, `\u00E9`, `\ud83d\ude00`}
	var b strings.Builder
	for range rng.IntN(6) {
		b.WriteString(pieces[rng.IntN(len(pieces))])
	}
	return `"` + b.String() + `"`
}

// randomJSON returns the text of a JSON value on one line.
func randomJSON(rng *rand.Rand, depth int) string {
	kind := rng.IntN(6)
	if depth == 0 {
		kind = rng.IntN(4)
	}
	switch kind {
	case 0:
		return []string{"true", "false", "null"}[rng.IntN(3)]
	case 1:
		return []string{"0", "-1.50", "2e3", "12345678901234567890"}[rng.IntN(4)]
	case 2, 3:
		return randomString(rng)
	}
	var parts []string
	for i := range rng.IntN(4) {
		part := randomSpace(rng) + randomJSON(rng, depth-1) + randomSpace(rng)
		if kind == 4 {
			name := strings.TrimSuffix(randomString(rng), `"`) + fmt.Sprintf(`%d"`, i)
			part = randomSpace(rng) + name + randomSpace(rng) + ":" + part
		}
		parts = append(parts, part)
	}
	if kind == 4 {
		return "{" + strings.Join(parts, ",") + randomSpace(rng) + "}"
	}
	return "[" + strings.Join(parts, ",") + randomSpace(rng) + "]"
}

// TestWalkAgreesWithDecoder: the parts found inside a JSON text are the ones the decoder of the
// standard library finds, at every depth.
func TestWalkAgreesWithDecoder(t *testing.T) {
	var check func(raw []byte)
	check = func(raw []byte) {
		switch {
		case isObject(raw):
			var want map[string]json.RawMessage
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatalf("%s: %v", raw, err)
			}
			n := 0
			for f := range fields(raw) {
				n++
				if string(want[f.name]) != string(f.value) || string(raw[f.start:f.end]) != string(f.value) {
					t.Fatalf("%s: member %q is %s, want %s", raw, f.name, f.value, want[f.name])
				}
				check(f.value)
			}
			if n != len(want) {
				t.Fatalf("%s: %d members, want %d", raw, n, len(want))
			}
		case isArray(raw):
			var want []json.RawMessage
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatalf("%s: %v", raw, err)
			}
			n := 0
			for value := range elements(raw) {
				if n >= len(want) || string(want[n]) != string(value) {
					t.Fatalf("%s: value %d is %s", raw, n, value)
				}
				n++
				check(value)
			}
			if n != len(want) {
				t.Fatalf("%s: %d values, want %d", raw, n, len(want))
			}
		case isString(raw):
			var want string
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatalf("%s: %v", raw, err)
			}
			if got := string(unquote(raw)); got != want {
				t.Fatalf("%s is %q, want %q", raw, got, want)
			}
		}
	}
	for seed := range uint64(3000) {
		text := randomJSON(rand.New(rand.NewPCG(seed, 7)), 4)
		if !json.Valid([]byte(text)) {
			t.Fatalf("the test made text that is not JSON: %s", text)
		}
		check([]byte(text))
	}
}

// TestChangeOneMember: setting or dropping a member changes that member and nothing else.
func TestChangeOneMember(t *testing.T) {
	for seed := range uint64(2000) {
		rng := rand.New(rand.NewPCG(seed, 11))
		var before map[string]any
		text := randomJSON(rng, 3)
		if !isObject([]byte(text)) {
			continue
		}
		if err := json.Unmarshal([]byte(text), &before); err != nil {
			t.Fatal(err)
		}
		names := []string{"new"}
		for name := range before {
			if !strings.ContainsAny(name, "\"\\\b\f\n\r\t") { // names are written as they are
				names = append(names, name)
			}
		}
		for _, name := range names {
			var after map[string]any
			changed := setMember([]byte(text), name, `[1]`)
			if err := json.Unmarshal(changed, &after); err != nil {
				t.Fatalf("%s: set %q gives %s: %v", text, name, changed, err)
			}
			if !reflect.DeepEqual(after[name], []any{1.0}) {
				t.Fatalf("%s: set %q gives %s", text, name, changed)
			}
			dropped := dropMember(changed, name)
			var rest map[string]any
			if err := json.Unmarshal(dropped, &rest); err != nil {
				t.Fatalf("%s: drop %q gives %s: %v", changed, name, dropped, err)
			}
			delete(after, name)
			if !reflect.DeepEqual(rest, after) {
				t.Fatalf("%s: drop %q gives %s", changed, name, dropped)
			}
			want := make(map[string]any)
			for k, v := range before {
				if k != name {
					want[k] = v
				}
			}
			if !reflect.DeepEqual(rest, want) {
				t.Fatalf("%s: set and drop of %q give %s", text, name, dropped)
			}
		}
	}
}

// TestUnquoteSurrogates: half of a surrogate pair is kept as its three bytes, so that a request
// family can take it out as the frozen code does. Bytes that are no text become U+FFFD.
func TestUnquoteSurrogates(t *testing.T) {
	for text, want := range map[string]string{
		`"a\ud83db"`:                "a\xed\xa0\xbdb",
		`"\ude00"`:                  "\xed\xb8\x80",
		`"\ud83d\ud83d\ude00"`:      "\xed\xa0\xbd😀",
		`"\ud83d\n"`:                "\xed\xa0\xbd\n",
		"\"\xff\"":                  "\uFFFD",
		`"\u0000"`:                  "\x00",
		`7`:                         "",
		`"` + "\u2028\\u2029" + `"`: "\u2028\u2029",
	} {
		if got := string(unquote([]byte(text))); got != want {
			t.Errorf("%s is %q, want %q", text, got, want)
		}
	}
}
