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

// The entry kinds 7 and 12 were the session entries and the start of the loop of a vendor's SDK. The numbers are reserved:
// a journal that holds one is refused when it is read, and no new kind takes them (FG8, FG27).
func TestKindsOfTheVendorLoopAreReserved(t *testing.T) {
	for _, kind := range []journal.Kind{7, 12} {
		ref := journal.Ref{Org: core.OrgID{1}, Run: core.RunID{2}}
		b := newBook(t, ref)
		b.open(1, journalv1.OpenReason_OPEN_REASON_START)
		b.plain(1, kind, nil)

		entries, _, err := journal.Load(t.Context(), b.st, b.sealer, ref)
		if !errors.Is(err, journal.ErrBody) || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("a journal with an entry of %s read as %d entries, %v", kind, len(entries), err)
		}
		if _, err := journal.DecodeBody(kind, nil); !errors.Is(err, journal.ErrBody) || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("a body of %s gave %v", kind, err)
		}
		for _, body := range []proto.Message{&journalv1.Flags{}, &journalv1.SdkEntries{}, nil} {
			if _, err := journal.EncodeBody(kind, body); !errors.Is(err, journal.ErrBody) {
				t.Errorf("%T was written under %s: %v", body, kind, err)
			}
		}
	}
}
