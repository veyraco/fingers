package core

import (
	"errors"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
)

// sinkString keeps the compiler from dropping a call whose result is not used.
var sinkString string

var (
	sampleOrg = OrgID{0x01, 0x93, 0x8f, 0x2a, 0x7b, 0x1c, 0x7d, 0x4e, 0x8a, 0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66}
	sampleRun = RunID{0xff, 0xee, 0xdd, 0xcc, 0xbb, 0xaa, 0x79, 0x88, 0x97, 0x66, 0x55, 0x44, 0x33, 0x22, 0x11, 0x00}
)

const sampleKeyText = "v1:01938f2a-7b1c-7d4e-8a00-112233445566:ffeeddcc-bbaa-7988-9766-554433221100:7:12:3"

func largestToolKey() ToolKey {
	var k ToolKey
	for i := range k.Org {
		k.Org[i] = 0xff
		k.Run[i] = 0xff
	}
	k.Epoch = math.MaxUint32
	k.Turn = math.MaxUint32
	k.Call = math.MaxUint16
	return k
}

func TestToolKeyTextForm(t *testing.T) {
	k := ToolKey{Org: sampleOrg, Run: sampleRun, Epoch: 7, Turn: 12, Call: 3}
	if got := k.String(); got != sampleKeyText {
		t.Fatalf("String() = %q, want %q", got, sampleKeyText)
	}
	back, err := ParseToolKey(sampleKeyText)
	if err != nil {
		t.Fatalf("ParseToolKey: %v", err)
	}
	if back != k {
		t.Fatalf("ParseToolKey gave %+v, want %+v", back, k)
	}
}

func TestToolKeyBounds(t *testing.T) {
	const largest = "v1:ffffffff-ffff-ffff-ffff-ffffffffffff:ffffffff-ffff-ffff-ffff-ffffffffffff:4294967295:4294967295:65535"
	const smallest = "v1:00000000-0000-0000-0000-000000000000:00000000-0000-0000-0000-000000000000:0:0:0"

	if got := largestToolKey().String(); got != largest {
		t.Fatalf("largest key = %q, want %q", got, largest)
	}
	if len(largest) > ToolKeyMaxLen {
		t.Fatalf("the largest key has %d bytes, more than ToolKeyMaxLen = %d", len(largest), ToolKeyMaxLen)
	}
	if got := (ToolKey{}).String(); got != smallest {
		t.Fatalf("zero key = %q, want %q", got, smallest)
	}
	for _, text := range []string{largest, smallest} {
		k, err := ParseToolKey(text)
		if err != nil {
			t.Fatalf("ParseToolKey(%q): %v", text, err)
		}
		if k.String() != text {
			t.Fatalf("round trip of %q gave %q", text, k.String())
		}
	}
}

func TestToolKeyRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261222, 1))
	for i := 0; i < 20000; i++ {
		var k ToolKey
		for j := range k.Org {
			k.Org[j] = byte(rng.Uint32())
			k.Run[j] = byte(rng.Uint32())
		}
		// Small and large numbers both: the text length changes with them.
		k.Epoch = Epoch(rng.Uint32() >> rng.UintN(32))
		k.Turn = Turn(rng.Uint32() >> rng.UintN(32))
		k.Call = uint16(rng.Uint32() >> (16 + rng.UintN(16)))

		text := k.String()
		if len(text) > ToolKeyMaxLen {
			t.Fatalf("key %+v has %d bytes", k, len(text))
		}
		if text != strings.ToLower(text) {
			t.Fatalf("key %q is not lower case", text)
		}
		back, err := ParseToolKey(text)
		if err != nil {
			t.Fatalf("ParseToolKey(%q): %v", text, err)
		}
		if back != k {
			t.Fatalf("round trip of %q gave %+v, want %+v", text, back, k)
		}
		if again := string(k.AppendTo(nil)); again != text {
			t.Fatalf("AppendTo gave %q, String gave %q", again, text)
		}
	}
}

func TestToolKeyBinaryForm(t *testing.T) {
	k := ToolKey{Org: sampleOrg, Run: sampleRun, Epoch: 0x01020304, Turn: 0x05060708, Call: 0x090a}
	want := []byte{1}
	want = append(want, sampleOrg[:]...)
	want = append(want, sampleRun[:]...)
	want = append(want, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10)
	got := k.Bytes()
	if string(got[:]) != string(want) {
		t.Fatalf("Bytes() = %x, want %x", got, want)
	}
	for _, key := range []ToolKey{k, {}, largestToolKey()} {
		b := key.Bytes()
		back, err := ToolKeyFromBytes(b[:])
		if err != nil {
			t.Fatalf("ToolKeyFromBytes(%x): %v", b, err)
		}
		if back != key {
			t.Fatalf("round trip gave %+v, want %+v", back, key)
		}
	}
}

func TestToolKeyFromBytesRefusesEveryOtherForm(t *testing.T) {
	good := largestToolKey().Bytes()
	other := good
	other[0] = 2
	for name, b := range map[string][]byte{
		"empty": nil, "too short": good[:ToolKeyBytes-1], "too long": append(good[:], 0), "another version": other[:],
	} {
		if _, err := ToolKeyFromBytes(b); !errors.Is(err, ErrBadToolKey) {
			t.Errorf("%s: error %v does not wrap ErrBadToolKey", name, err)
		}
	}
}

func TestParseToolKeyRefusesEveryOtherForm(t *testing.T) {
	const org = "01938f2a-7b1c-7d4e-8a00-112233445566"
	const run = "ffeeddcc-bbaa-7988-9766-554433221100"
	bad := map[string]string{
		"empty":                     "",
		"only the prefix":           "v1:",
		"another version":           "v2:" + org + ":" + run + ":7:12:3",
		"no prefix":                 org + ":" + run + ":7:12:3",
		"upper-case id":             "v1:" + strings.ToUpper(org) + ":" + run + ":7:12:3",
		"upper-case prefix":         "V1:" + org + ":" + run + ":7:12:3",
		"id without hyphens":        "v1:" + strings.ReplaceAll(org, "-", "") + ":" + run + ":7:12:3",
		"hyphen in the wrong place": "v1:01938f2a7-b1c-7d4e-8a00-112233445566:" + run + ":7:12:3",
		"short run id":              "v1:" + org + ":" + run[:35] + ":7:12:3",
		"not hexadecimal":           "v1:" + org + ":" + strings.Replace(run, "f", "g", 1) + ":7:12:3",
		"leading zero":              "v1:" + org + ":" + run + ":07:12:3",
		"zero with leading zero":    "v1:" + org + ":" + run + ":7:00:3",
		"plus sign":                 "v1:" + org + ":" + run + ":+7:12:3",
		"minus sign":                "v1:" + org + ":" + run + ":7:-12:3",
		"empty number":              "v1:" + org + ":" + run + ":7::3",
		"epoch above 32 bits":       "v1:" + org + ":" + run + ":4294967296:12:3",
		"turn above 32 bits":        "v1:" + org + ":" + run + ":7:4294967296:3",
		"call above 16 bits":        "v1:" + org + ":" + run + ":7:12:65536",
		"eleven digits":             "v1:" + org + ":" + run + ":00000000007:12:3",
		"missing call":              "v1:" + org + ":" + run + ":7:12",
		"missing turn and call":     "v1:" + org + ":" + run + ":7",
		"one field too many":        "v1:" + org + ":" + run + ":7:12:3:4",
		"space at the end":          "v1:" + org + ":" + run + ":7:12:3 ",
		"space at the start":        " v1:" + org + ":" + run + ":7:12:3",
		"hexadecimal number":        "v1:" + org + ":" + run + ":7:0x1:3",
		"longer than the limit":     "v1:" + org + ":" + run + ":7:12:3" + strings.Repeat("0", ToolKeyMaxLen),
	}
	for name, text := range bad {
		k, err := ParseToolKey(text)
		if err == nil {
			t.Errorf("%s: ParseToolKey(%q) accepted it as %+v", name, text, k)
			continue
		}
		if !errors.Is(err, ErrBadToolKey) {
			t.Errorf("%s: error %v does not wrap ErrBadToolKey", name, err)
		}
	}
}

func TestToolKeyStringAllocatesOnce(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts mean nothing under the race detector")
	}
	k := largestToolKey()
	if n := testing.AllocsPerRun(1000, func() { sinkString = k.String() }); n > 1 {
		t.Fatalf("ToolKey.String allocates %v times, want at most 1", n)
	}
	buf := make([]byte, 0, ToolKeyMaxLen)
	if n := testing.AllocsPerRun(1000, func() { buf = k.AppendTo(buf[:0]) }); n != 0 {
		t.Fatalf("ToolKey.AppendTo allocates %v times into a buffer that is large enough, want 0", n)
	}
}
