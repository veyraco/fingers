package journal_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

func TestSealedBodyOpensOnlyInItsPlace(t *testing.T) {
	s := newSealer()
	pos := journal.Pos{Epoch: 3, Number: 7}
	plain := []byte(strings.Repeat("the answer of the model. ", 40))
	sealed, err := s.Seal(refA.Org, refA, pos, journal.KindAnswer, plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("answer")) {
		t.Error("the sealed body holds plain text")
	}
	if len(sealed) >= len(plain) {
		t.Errorf("a repetitive body of %d bytes became %d", len(plain), len(sealed))
	}
	if got, err := s.Open(refA.Org, refA, pos, journal.KindAnswer, sealed); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("opening gave %d bytes and %v", len(got), err)
	}

	otherOrg := journal.Ref{Org: core.OrgID{9}, Run: refA.Run}
	otherRun := journal.Ref{Org: refA.Org, Run: core.RunID{9}}
	for name, open := range map[string]func() ([]byte, error){
		"organization": func() ([]byte, error) { return s.Open(otherOrg.Org, otherOrg, pos, journal.KindAnswer, sealed) },
		"organization without its run": func() ([]byte, error) {
			return s.Open(otherOrg.Org, refA, pos, journal.KindAnswer, sealed)
		},
		"run": func() ([]byte, error) { return s.Open(refA.Org, otherRun, pos, journal.KindAnswer, sealed) },
		"epoch": func() ([]byte, error) {
			return s.Open(refA.Org, refA, journal.Pos{Epoch: 4, Number: 7}, journal.KindAnswer, sealed)
		},
		"number": func() ([]byte, error) {
			return s.Open(refA.Org, refA, journal.Pos{Epoch: 3, Number: 8}, journal.KindAnswer, sealed)
		},
		"kind": func() ([]byte, error) { return s.Open(refA.Org, refA, pos, journal.KindResults, sealed) },
	} {
		if _, err := open(); !errors.Is(err, journal.ErrSealed) {
			t.Errorf("another %s: %v", name, err)
		}
	}

	for i := range sealed {
		changed := bytes.Clone(sealed)
		changed[i] ^= 1
		if _, err := s.Open(refA.Org, refA, pos, journal.KindAnswer, changed); err == nil {
			t.Errorf("a change of byte %d was not noticed", i)
		}
	}
	for n := range sealed {
		if _, err := s.Open(refA.Org, refA, pos, journal.KindAnswer, sealed[:n]); err == nil {
			t.Errorf("the first %d bytes opened", n)
		}
	}
}

func TestSealingTwiceUsesTwoNonces(t *testing.T) {
	s := newSealer()
	seen := map[string]bool{}
	for range 100 {
		sealed, err := s.Seal(refA.Org, refA, journal.Pos{Epoch: 1, Number: 1}, journal.KindFlags, []byte("same"))
		if err != nil {
			t.Fatal(err)
		}
		nonce := string(sealed[5:17])
		if seen[nonce] {
			t.Fatal("a nonce came twice")
		}
		seen[nonce] = true
	}
}

func TestOldBodiesOpenAfterAKeyChange(t *testing.T) {
	keys := &ring{version: 1}
	s := journal.NewSealer(core.NewRuntime(), keys)
	pos := journal.Pos{Epoch: 1, Number: 1}
	old, err := s.Seal(refA.Org, refA, pos, journal.KindFlags, []byte("old"))
	if err != nil {
		t.Fatal(err)
	}
	keys.version = 2
	if got, err := s.Open(refA.Org, refA, pos, journal.KindFlags, old); err != nil || string(got) != "old" {
		t.Errorf("a body under the earlier key gave %q and %v", got, err)
	}
	keys.version = 0 // the organization was erased
	if _, err := s.Open(refA.Org, refA, pos, journal.KindFlags, old); !errors.Is(err, errNoKey) || errors.Is(err, journal.ErrSealed) {
		t.Errorf("a body whose key cannot be had now gave %v", err)
	}
	// Only a key ring that knows that there is no such version makes the body unreadable for good.
	keys.missing = fmt.Errorf("the ring: %w", port.ErrNoKeyVersion)
	if _, err := s.Open(refA.Org, refA, pos, journal.KindFlags, old); !errors.Is(err, journal.ErrSealed) || !errors.Is(err, port.ErrNoKeyVersion) {
		t.Errorf("a body whose key version does not exist gave %v", err)
	}
}

func TestSealRefuses(t *testing.T) {
	s := newSealer()
	pos := journal.Pos{Epoch: 1, Number: 1}
	if _, err := s.Seal(core.OrgID{9}, refA, pos, journal.KindFlags, nil); err == nil {
		t.Error("the run of another organization was sealed")
	}

	// Random bytes do not shrink, so this body stays over the size of an entry.
	rng := rand.New(rand.NewPCG(1, 1))
	large := make([]byte, journal.MaxEntryBytes)
	for i := range large {
		large[i] = byte(rng.Uint32())
	}
	if _, err := s.Seal(refA.Org, refA, pos, journal.KindResults, large); !errors.Is(err, journal.ErrTooLarge) {
		t.Errorf("a body over the size of an entry gave %v", err)
	}
	if _, err := s.Seal(refA.Org, refA, pos, journal.KindResults, large[:journal.MaxEntryBytes-100]); err != nil {
		t.Errorf("a body just under the size of an entry gave %v", err)
	}
	if _, err := s.Seal(refA.Org, refA, pos, journal.KindResults, make([]byte, 9*journal.MaxEntryBytes)); !errors.Is(err, journal.ErrTooLarge) {
		t.Errorf("a very large body that shrinks gave %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.WithContext(ctx).Seal(refA.Org, refA, pos, journal.KindFlags, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled question to the key ring gave %v", err)
	}
}

func TestSignalIsNoEntry(t *testing.T) {
	s := newSealer()
	sealed, err := journal.SealSignal(s, refA, []byte("stop at the costs"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := journal.OpenSignal(s, refA, sealed); err != nil || string(got) != "stop at the costs" {
		t.Errorf("opening gave %q and %v", got, err)
	}
	if _, err := s.Open(refA.Org, refA, journal.Pos{Epoch: 1, Number: 1}, journal.KindSteer, sealed); !errors.Is(err, journal.ErrSealed) {
		t.Errorf("a signal opened as an entry: %v", err)
	}
}
