package core

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func TestIDTextForm(t *testing.T) {
	const text = "01938f2a-7b1c-7d4e-8a00-112233445566"
	if got := sampleOrg.String(); got != text {
		t.Fatalf("String() = %q, want %q", got, text)
	}
	back, err := ParseID[OrgID](text)
	if err != nil || back != sampleOrg {
		t.Fatalf("ParseID = %v, %v", back, err)
	}
	if (RunID{}).String() != "00000000-0000-0000-0000-000000000000" {
		t.Fatalf("the zero id reads %q", RunID{})
	}
	if !(OrderID{}).IsZero() || sampleOrg.IsZero() {
		t.Fatal("IsZero is wrong")
	}

	rng := rand.New(rand.NewPCG(16, 36))
	for i := 0; i < 5000; i++ {
		var id CallID
		for j := range id {
			id[j] = byte(rng.Uint32())
		}
		back, err := ParseID[CallID](id.String())
		if err != nil || back != id {
			t.Fatalf("round trip of %s gave %s, %v", id, back, err)
		}
	}
}

func TestParseIDRefusesEveryOtherForm(t *testing.T) {
	bad := []string{
		"",
		"01938f2a-7b1c-7d4e-8a00-11223344556",
		"01938f2a-7b1c-7d4e-8a00-1122334455667",
		"01938F2A-7B1C-7D4E-8A00-112233445566",
		"01938f2a7b1c7d4e8a00112233445566",
		"01938f2a-7b1c-7d4e-8a00_112233445566",
		"01938f2a-7b1c-7d4e-8a0-0112233445566",
		"{01938f2a-7b1c-7d4e-8a00-11223344556}",
		"01938f2a-7b1c-7d4e-8a00-11223344556g",
		" 1938f2a-7b1c-7d4e-8a00-112233445566",
	}
	for _, text := range bad {
		if id, err := ParseID[RunID](text); err == nil {
			t.Errorf("ParseID(%q) accepted it as %s", text, id)
		} else if !errors.Is(err, ErrBadID) {
			t.Errorf("ParseID(%q): error %v does not wrap ErrBadID", text, err)
		}
	}
}

func TestIDSourceMakesUUIDv7(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 123_000_000, time.UTC)
	clock := &stepClock{at: at}
	source := NewIDSource(clock, rand.NewChaCha8([32]byte{7}))
	id, err := source.New()
	if err != nil {
		t.Fatal(err)
	}
	if version := id[6] >> 4; version != 7 {
		t.Fatalf("version %d, want 7", version)
	}
	if variant := id[8] >> 6; variant != 0b10 {
		t.Fatalf("variant %02b, want 10", variant)
	}
	var stamp [8]byte
	copy(stamp[2:], id[:6])
	if got := int64(binary.BigEndian.Uint64(stamp[:])); got != at.UnixMilli() {
		t.Fatalf("the id carries the time %d, want %d", got, at.UnixMilli())
	}
	text := RunID(id).String()
	if text[14] != '7' || !strings.ContainsRune("89ab", rune(text[19])) {
		t.Fatalf("%s does not read as a version 7 UUID", text)
	}
}

// Ids of one source rise strictly: within a millisecond, across milliseconds and when
// the wall clock goes back. Tables and journal partitions rely on that order.
func TestIDSourceRisesStrictly(t *testing.T) {
	rng := rand.New(rand.NewPCG(9562, 7))
	clock := &stepClock{at: time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)}
	source := NewIDSource(clock, rand.NewChaCha8([32]byte{9}))
	seen := make(map[[16]byte]bool)
	var last [16]byte
	for i := 0; i < 200000; i++ {
		switch rng.IntN(50) {
		case 0:
			clock.at = clock.at.Add(time.Duration(rng.IntN(5)) * time.Millisecond)
		case 1:
			clock.at = clock.at.Add(-time.Duration(rng.IntN(3000)) * time.Millisecond) // the wall clock is set back
		}
		id, err := source.New()
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Compare(id[:], last[:]) <= 0 {
			t.Fatalf("id %d does not rise: %x after %x", i, id, last)
		}
		if seen[id] {
			t.Fatalf("id %x was given twice", id)
		}
		if id[6]>>4 != 7 || id[8]>>6 != 0b10 {
			t.Fatalf("id %x lost its version or variant", id)
		}
		seen[id] = true
		last = id
	}
}

func TestIDSourceCarriesIntoTheNextMillisecond(t *testing.T) {
	clock := &stepClock{at: time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)}
	source := NewIDSource(clock, rand.NewChaCha8([32]byte{3}))
	first, err := source.New()
	if err != nil {
		t.Fatal(err)
	}
	// Use up the low bits, then all 74 bits of this millisecond.
	source.lo = idMaxLo
	carried, err := source.New()
	if err != nil {
		t.Fatal(err)
	}
	source.hi, source.lo = idMaxHi, idMaxLo
	next, err := source.New()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Compare(first[:], carried[:]) >= 0 || bytes.Compare(carried[:], next[:]) >= 0 {
		t.Fatalf("ids do not rise across a carry:\n%x\n%x\n%x", first, carried, next)
	}
	if bytes.Equal(next[:6], first[:6]) {
		t.Fatal("after all random bits were used the id stayed in the same millisecond")
	}
}

// The same seed and the same clock give the same ids: the simulator replays a run.
func TestIDSourceIsRepeatable(t *testing.T) {
	make10 := func() [][16]byte {
		clock := &stepClock{at: time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)}
		source := NewIDSource(clock, rand.NewChaCha8([32]byte{42}))
		var out [][16]byte
		for i := 0; i < 10; i++ {
			clock.at = clock.at.Add(time.Millisecond)
			id, err := source.New()
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, id)
		}
		return out
	}
	a, b := make10(), make10()
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("id %d differs between two runs with one seed: %x and %x", i, a[i], b[i])
		}
	}
}

func TestIDSourceReportsAFailingEntropyReader(t *testing.T) {
	clock := &stepClock{at: time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)}
	source := NewIDSource(clock, bytes.NewReader([]byte{1, 2, 3}))
	if id, err := source.New(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("New() = %x, %v; want an error of the entropy reader", id, err)
	}
}

func TestNewIDsUsesTheRuntime(t *testing.T) {
	rt := seededRuntime{NewRuntime(), bytes.NewReader(bytes.Repeat([]byte{0xff}, 10))}
	id, err := NewIDs(rt).New()
	if err != nil {
		t.Fatal(err)
	}
	// All random bits are ones; version and variant stay.
	if want := []byte{0x7f, 0xff, 0xbf, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}; !bytes.Equal(id[6:], want) {
		t.Fatalf("the random part is %x, want %x", id[6:], want)
	}
}
