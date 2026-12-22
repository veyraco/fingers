package dialect

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"testing"
)

func TestStripLoneSurrogates(t *testing.T) {
	const high, low = "\xed\xa0\xbd", "\xed\xb9\x88" // the halves of U+1F648
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"plain", "plain"},
		{"\U0001F648 é \uD7FF \uE000", "\U0001F648 é \uD7FF \uE000"},
		{"\uD55C\uAE00", "\uD55C\uAE00"}, // a Korean syllable begins with the same byte as a half
		{high, ""},
		{low, ""},
		{"a" + high + "b", "ab"},
		{"a" + low + "b", "ab"},
		{high + low, high + low}, // two halves that stand together are a pair
		{low + high, ""},
		{high + high + low, high + low},
		{high + low + low, high + low},
		{high + "x" + low, "x"},
		{high + "\U0001F648", "\U0001F648"},
		{"\xed", "\xed"},
		{"\xed\xa0", "\xed\xa0"},
	} {
		in := []byte(c.in)
		got := StripLoneSurrogates(in)
		if string(got) != c.want {
			t.Errorf("%q gives %q, want %q", c.in, got, c.want)
		}
		if string(in) != c.in {
			t.Errorf("%q was changed to %q", c.in, in)
		}
		if c.in == c.want && len(in) > 0 && &got[0] != &in[0] {
			t.Errorf("%q was copied although it holds no half", c.in)
		}
	}
}

// halfText is a JSON string whose escaped halves of surrogate pairs become the three bytes of WTF-8. encoding/json
// replaces them.
type halfText []byte

//fingers:readonly a compiled pattern
var escapedHalf = regexp.MustCompile(`\\u[dD][89a-fA-F][0-9a-fA-F]{2}`)

func (s *halfText) UnmarshalJSON(raw []byte) error {
	*s = escapedHalf.ReplaceAllFunc(raw[1:len(raw)-1], func(escape []byte) []byte {
		half, _ := strconv.ParseUint(string(escape[2:]), 16, 16) // the pattern lets only digits through
		return []byte{0xE0 | byte(half>>12), 0x80 | byte(half>>6&0x3F), 0x80 | byte(half&0x3F)}
	})
	if bytes.IndexByte(*s, '\\') >= 0 {
		return fmt.Errorf("an escape that this test does not read: %s", raw)
	}
	return nil
}

func TestStripLoneSurrogatesOfTheCorpus(t *testing.T) {
	raw, err := os.ReadFile("../conformance/json/surrogates.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []struct{ Input, Output halfText }
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range file.Cases {
		if got := StripLoneSurrogates(c.Input); !bytes.Equal(got, c.Output) {
			t.Errorf("%q gives %q, want %q", c.Input, got, c.Output)
		}
	}
}
