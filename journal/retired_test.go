package journal_test

import (
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
)

// Entry kind 12 was the start of the loop of a vendor's SDK. The number is reserved: a journal that holds it is refused when
// it is read, and no new kind takes it (FG8, FG27).
func TestKindTwelveIsReserved(t *testing.T) {
	ref := journal.Ref{Org: core.OrgID{1}, Run: core.RunID{2}}
	b := newBook(t, ref)
	b.open(1, journalv1.OpenReason_OPEN_REASON_START)
	b.plain(1, journal.Kind(12), nil)

	entries, _, err := journal.Load(t.Context(), b.st, b.sealer, ref)
	if !errors.Is(err, journal.ErrBody) || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("a journal with an entry of kind 12 read as %d entries, %v", len(entries), err)
	}
	if _, err := journal.DecodeBody(journal.Kind(12), nil); !errors.Is(err, journal.ErrBody) || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("a body of kind 12 gave %v", err)
	}
	for _, body := range []proto.Message{&journalv1.Flags{}, &journalv1.Answer{}, nil} {
		if _, err := journal.EncodeBody(journal.Kind(12), body); !errors.Is(err, journal.ErrBody) {
			t.Errorf("%T was written under kind 12: %v", body, err)
		}
	}
}
