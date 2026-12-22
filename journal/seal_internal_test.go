package journal

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/veyraco/fingers/core"
)

// oneKey is a key ring with the same key for everybody.
type oneKey struct{ key []byte }

func (k oneKey) DataKey(context.Context, core.OrgID) (uint32, []byte, error) { return 1, k.key, nil }
func (k oneKey) DataKeyVersion(context.Context, core.OrgID, uint32) ([]byte, error) {
	return k.key, nil
}

// A process serves many organizations, so nothing of a body may wait in a pool for the next
// one.
func TestSealerKeepsNothingOfABody(t *testing.T) {
	s := NewSealer(core.NewRuntime(), oneKey{bytes.Repeat([]byte{9}, dataKeyBytes)})
	used := new(scratch)
	used.frame = append(used.frame, strings.Repeat("words of a customer", 50)...)
	used.frame = used.frame[:10]
	kept := used.frame[:cap(used.frame)]
	s.release(used)
	if !bytes.Equal(kept, make([]byte, len(kept))) {
		t.Error("the buffer still holds bytes of the last body")
	}

	large := &scratch{frame: make([]byte, 0, maxPooledBytes+1)}
	s.release(large)
	if large.frame != nil {
		t.Error("a very large buffer is kept")
	}
}

// The organization is part of the seal itself, not only of the choice of the key. The place
// is bound in one fixed form: another order or width of its fields would make every stored
// journal unreadable.
func TestSealBindsTheOrganization(t *testing.T) {
	s := NewSealer(core.NewRuntime(), oneKey{bytes.Repeat([]byte{9}, dataKeyBytes)})
	a := Ref{Org: core.OrgID{1}, Run: core.RunID{2}}
	b := Ref{Org: core.OrgID{3}, Run: a.Run}
	pos, plain := Pos{Epoch: 1, Number: 1}, []byte("words of a customer")
	sealed, err := s.Seal(a.Org, a, pos, KindResults, plain)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Open(a.Org, a, pos, KindResults, sealed); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("its own organization got %q, %v", got, err)
	}
	if _, err := s.Open(b.Org, b, pos, KindResults, sealed); !errors.Is(err, ErrSealed) {
		t.Errorf("another organization with the same key got %v, want ErrSealed", err)
	}

	ref := Ref{Org: core.OrgID(bytes.Repeat([]byte{0xa1}, 16)), Run: core.RunID(bytes.Repeat([]byte{0xb2}, 16))}
	got := hex.EncodeToString(new(scratch).bind(ref, Pos{Epoch: 0x01020304, Number: 0x05060708}, KindClose))
	want := strings.Repeat("a1", 16) + strings.Repeat("b2", 16) + "01020304" + "05060708" + "09"
	if got != want {
		t.Errorf("the bound place is\n%s, want\n%s", got, want)
	}
}

// Sealing allocates the result and the cipher, and nothing that grows with the body.
func TestSealAllocates(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts mean nothing under the race detector")
	}
	s := NewSealer(core.NewRuntime(), oneKey{bytes.Repeat([]byte{9}, dataKeyBytes)})
	ref, pos := Ref{}, Pos{Epoch: 1, Number: 1}
	count := func(size int) float64 {
		plain := bytes.Repeat([]byte("a line of a tool result\n"), size/24)
		return testing.AllocsPerRun(200, func() {
			if _, err := s.Seal(ref.Org, ref, pos, KindResults, plain); err != nil {
				t.Fatal(err)
			}
		})
	}
	small, large := count(600), count(60_000)
	if small > 8 || large > small+1 {
		t.Errorf("%v allocations for a small body and %v for a large one, want at most 8 and no more for the large one", small, large)
	}
}

func BenchmarkSeal6KB(b *testing.B) {
	s := NewSealer(core.NewRuntime(), oneKey{bytes.Repeat([]byte{9}, dataKeyBytes)})
	plain := bytes.Repeat([]byte("line 17 of a tool result\n"), 240)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := s.Seal(core.OrgID{}, Ref{}, Pos{Epoch: 1, Number: 1}, KindResults, plain); err != nil {
			b.Fatal(err)
		}
	}
}
