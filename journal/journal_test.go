package journal_test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/journal/mem"
)

// ring is a key ring whose keys are made from the organization and the version.
type ring struct {
	version uint32
	missing error // what it says of a version that it does not have; nil is errNoKey
}

var errNoKey = errors.New("no such key")

func (r *ring) DataKey(ctx context.Context, org core.OrgID) (uint32, []byte, error) {
	key, err := r.DataKeyVersion(ctx, org, r.version)
	return r.version, key, err
}

func (r *ring) DataKeyVersion(ctx context.Context, org core.OrgID, version uint32) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if version == 0 || version > r.version {
		return nil, cmp.Or(r.missing, errNoKey)
	}
	return append(bytes.Repeat([]byte{byte(version)}, 16), org[:]...), nil
}

var (
	refA = journal.Ref{Org: core.OrgID{1}, Run: core.RunID{2}}
	day  = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
)

func newSealer() *journal.BodySealer { return journal.NewSealer(core.NewRuntime(), &ring{version: 1}) }

// book writes the journal of one run.
type book struct {
	t      *testing.T
	st     *mem.Store
	sealer *journal.BodySealer
	ref    journal.Ref
	last   journal.Pos
	wrote  []journal.Entry // with plain bodies
}

func newBook(t *testing.T, ref journal.Ref) *book {
	return &book{t: t, st: mem.New(core.NewRuntime()), sealer: newSealer(), ref: ref}
}

// plain appends an entry with the given plain body.
func (b *book) plain(epoch core.Epoch, kind journal.Kind, plain []byte) {
	b.t.Helper()
	pos := journal.Pos{Epoch: epoch, Number: b.last.Number + 1}
	sealed, err := b.sealer.Seal(b.ref.Org, b.ref, pos, kind, plain)
	if err != nil {
		b.t.Fatal(err)
	}
	e := journal.Entry{Pos: pos, Kind: kind, At: day.Add(time.Duration(pos.Number) * time.Second), Body: sealed}
	if err := b.st.Append(b.t.Context(), b.ref, e); err != nil {
		b.t.Fatal(err)
	}
	e.Body = plain
	b.last, b.wrote = pos, append(b.wrote, e)
}

// add appends an entry.
func (b *book) add(epoch core.Epoch, kind journal.Kind, body proto.Message) {
	b.t.Helper()
	b.plain(epoch, kind, encode(b.t, kind, body))
}

// open appends an open entry that names the last one.
func (b *book) open(epoch core.Epoch, reason journalv1.OpenReason) {
	b.t.Helper()
	b.add(epoch, journal.KindOpen, openBody(b.last, reason))
}

func openBody(last journal.Pos, reason journalv1.OpenReason) *journalv1.Open {
	body := &journalv1.Open{Reason: reason}
	if last.Number > 0 {
		body.LastAccepted = &journalv1.Position{Epoch: uint32(last.Epoch), Number: uint32(last.Number)}
	}
	return body
}

func encode(t *testing.T, kind journal.Kind, body proto.Message) []byte {
	t.Helper()
	plain, err := journal.EncodeBody(kind, body)
	if err != nil {
		t.Fatal(err)
	}
	return plain
}

// same reports the first difference between two lists of entries, or "".
func same(got, want []journal.Entry) string {
	for i := range max(len(got), len(want)) {
		switch {
		case i >= len(got):
			return fmt.Sprintf("entry %s is missing", want[i].Pos)
		case i >= len(want):
			return fmt.Sprintf("entry %s is too many", got[i].Pos)
		case got[i].Pos != want[i].Pos || got[i].Kind != want[i].Kind:
			return fmt.Sprintf("%s at %s, want %s at %s", got[i].Kind, got[i].Pos, want[i].Kind, want[i].Pos)
		case !got[i].At.Equal(want[i].At):
			return fmt.Sprintf("entry %s has the time %s, want %s", want[i].Pos, got[i].At, want[i].At)
		case !bytes.Equal(got[i].Body, want[i].Body):
			return fmt.Sprintf("entry %s has another body", want[i].Pos)
		}
	}
	return ""
}

// allKinds returns every kind that this version knows.
func allKinds() (out []journal.Kind) {
	for kind := journal.KindOpen; kind <= journal.KindWithdrawn; kind++ {
		if kind != 7 && kind != 12 { // reserved (retired_test.go)
			out = append(out, kind)
		}
	}
	return out
}

func TestBodyBelongsToItsKind(t *testing.T) {
	if _, err := journal.DecodeBody(journal.Kind(15), nil); !errors.Is(err, journal.ErrBody) {
		t.Errorf("the kind after the last one gave %v", err)
	}
	if _, err := journal.EncodeBody(journal.KindAnswer, &journalv1.Results{}); !errors.Is(err, journal.ErrBody) {
		t.Errorf("results under the kind answer gave %v", err)
	}
	if _, err := journal.EncodeBody(journal.KindAnswer, nil); !errors.Is(err, journal.ErrBody) {
		t.Errorf("no message gave %v", err)
	}
	if _, err := journal.EncodeBody(99, &journalv1.Results{}); !errors.Is(err, journal.ErrBody) {
		t.Errorf("an unknown kind gave %v", err)
	}
	if _, err := journal.DecodeBody(journal.KindAnswer, []byte{0xff}); !errors.Is(err, journal.ErrBody) {
		t.Errorf("bytes that are no message gave %v", err)
	}
	for _, kind := range allKinds() {
		if _, err := journal.DecodeBody(kind, nil); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
}
