package core

import (
	"bytes"
	"crypto/sha256"
	"testing"
)

// sinkDigest keeps the compiler from dropping a call whose result is not used.
var sinkDigest Digest

func mustCanonical(t *testing.T, raw string) []byte {
	t.Helper()
	out, err := CanonicalJSON([]byte(raw))
	if err != nil {
		t.Fatalf("CanonicalJSON(%q): %v", raw, err)
	}
	return out
}

func TestDigestOfIsTheDocumentedHash(t *testing.T) {
	want := sha256.Sum256([]byte("veyra.tool.v1\x00tasks__update\x00{\"id\":7}"))
	if got := DigestOf("tasks__update", []byte(`{"id":7}`)); got != Digest(want) {
		t.Fatalf("DigestOf = %x, want %x", got, want)
	}
}

// The same call written in two ways has one digest (FG32): member order, white space,
// escapes and number spelling do not count.
func TestDigestOfIgnoresHowArgumentsAreWritten(t *testing.T) {
	plain := `{"to":"ops","amount":12.50,"tags":["a","b"],"note":null,"deep":{"x":1,"y":[true,false]}}`
	other := "{ \"note\" : null,\n\t\"deep\": { \"y\": [ true , false ], \"x\": 1.0 },\r\n" +
		" \"tags\": [ \"a\" , \"b\" ], \"amount\": 1.25e1, \"to\": \"\\u006fps\" }"

	a, b := mustCanonical(t, plain), mustCanonical(t, other)
	if !bytes.Equal(a, b) {
		t.Fatalf("canonical forms differ:\n%s\n%s", a, b)
	}
	if DigestOf("payments__send", a) != DigestOf("payments__send", b) {
		t.Fatal("the same call written in two ways has two digests")
	}
}

// Any changed value changes the digest, so an owner refuses a key that comes back with
// other arguments (RC26).
func TestDigestOfChangesWithEveryValue(t *testing.T) {
	const tool = "payments__send"
	base := `{"to":"ops","amount":12.5,"tags":["a","b"],"note":null,"deep":{"x":1}}`
	changed := map[string]string{
		"a number":            `{"to":"ops","amount":12.51,"tags":["a","b"],"note":null,"deep":{"x":1}}`,
		"a string":            `{"to":"opS","amount":12.5,"tags":["a","b"],"note":null,"deep":{"x":1}}`,
		"the order in a list": `{"to":"ops","amount":12.5,"tags":["b","a"],"note":null,"deep":{"x":1}}`,
		"null to false":       `{"to":"ops","amount":12.5,"tags":["a","b"],"note":false,"deep":{"x":1}}`,
		"a nested value":      `{"to":"ops","amount":12.5,"tags":["a","b"],"note":null,"deep":{"x":2}}`,
		"a member name":       `{"To":"ops","amount":12.5,"tags":["a","b"],"note":null,"deep":{"x":1}}`,
		"one member more":     `{"to":"ops","amount":12.5,"tags":["a","b"],"note":null,"deep":{"x":1},"cc":"x"}`,
		"one member less":     `{"to":"ops","amount":12.5,"tags":["a","b"],"deep":{"x":1}}`,
		"number to string":    `{"to":"ops","amount":"12.5","tags":["a","b"],"note":null,"deep":{"x":1}}`,
		"a longer list":       `{"to":"ops","amount":12.5,"tags":["a","b",""],"note":null,"deep":{"x":1}}`,
	}
	want := DigestOf(tool, mustCanonical(t, base))
	seen := map[Digest]string{want: "the base call"}
	for name, raw := range changed {
		got := DigestOf(tool, mustCanonical(t, raw))
		if earlier, dup := seen[got]; dup {
			t.Errorf("changing %s gives the digest of %s", name, earlier)
		}
		seen[got] = name
	}
	if DigestOf("payments__refund", mustCanonical(t, base)) == want {
		t.Error("another tool with the same arguments has the same digest")
	}
	// The separators keep tool name and arguments apart.
	if DigestOf("ab", []byte("c")) == DigestOf("a", []byte("bc")) {
		t.Error("moving a byte from the arguments into the tool name keeps the digest")
	}
}

func TestDigestOfAllocatesOnce(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts mean nothing under the race detector")
	}
	small := []byte(`{"id":7}`)
	large := bytes.Repeat([]byte(`{"id":7},`), 4096)
	for _, arguments := range [][]byte{small, large} {
		if n := testing.AllocsPerRun(200, func() { sinkDigest = DigestOf("tasks__update", arguments) }); n > 1 {
			t.Fatalf("DigestOf allocates %v times for %d bytes of arguments, want at most 1", n, len(arguments))
		}
	}
}
