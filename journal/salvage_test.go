package journal_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/journal/mem"
	"github.com/veyraco/fingers/port"
)

// What is left of a broken journal is kept whole: a readable entry is in the record, any other is byte for byte in the second
// output, and an entry is left out only where the epoch rule surely rules it out. Nothing of it depends on the try.
func TestSalvageLeavesNothingBehind(t *testing.T) {
	// The holder of epoch 1 wrote 1/1 to 1/4; that of epoch 2 accepted up to 1/3, so 1/4 came too late.
	write := func(t *testing.T) (*book, []journal.Entry) {
		b := newBook(t, refA)
		b.open(1, start)
		for _, host := range []string{"two.example", "three.example"} {
			b.add(1, journal.KindFlags, &journalv1.Flags{Hosts: []string{host}})
		}
		last := b.last
		b.add(1, journal.KindFlags, &journalv1.Flags{Hosts: []string{"late.example"}})
		b.last = last
		b.open(2, takeover)
		b.add(2, journal.KindClose, &journalv1.Close{Outcome: 1})
		var sealed []journal.Entry
		if err := b.st.Read(t.Context(), refA, journal.Pos{}, func(e journal.Entry) error {
			e.Body = bytes.Clone(e.Body)
			sealed = append(sealed, e)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return b, sealed
	}
	for name, c := range map[string]struct {
		lost, damaged string // positions
		record        string
	}{
		"nothing is wrong":           {record: "1/1 1/2 1/3 2/4 2/5"},
		"an entry is lost":           {lost: "1/2", record: "1/1 1/3 2/4 2/5"},
		"an entry is damaged":        {damaged: "1/2", record: "1/1 1/3 2/4 2/5"},
		"the takeover is lost":       {lost: "2/4", record: "1/1 1/2 1/3 1/4 2/5"}, // nobody knows any more that 1/4 was late
		"the takeover is damaged":    {damaged: "2/4", record: "1/1 1/2 1/3 1/4 2/5"},
		"the end is damaged":         {damaged: "2/5", record: "1/1 1/2 1/3 2/4"},
		"the late entry is damaged":  {damaged: "1/4", record: "1/1 1/2 1/3 2/4 2/5"},
		"the first entry is damaged": {damaged: "1/1", record: "1/2 1/3 2/4 2/5"},
	} {
		t.Run(name, func(t *testing.T) {
			b, sealed := write(t)
			st := mem.New(core.NewRuntime())
			var bad journal.Entry
			for _, e := range sealed {
				switch e.Pos.String() {
				case c.lost:
					continue
				case c.damaged:
					e.Body[len(e.Body)-1] ^= 1
					bad = e
				}
				if err := st.Append(t.Context(), refA, e); err != nil {
					t.Fatal(err)
				}
			}
			var record, unread, again, unreadAgain bytes.Buffer
			cause := errors.New("the cause")
			if err := journal.Salvage(t.Context(), st, b.sealer, refA, cause, &record, &unread); err != nil {
				t.Fatal(err)
			}
			got, err := unpack(t, refA, record.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			var kept []string
			for _, e := range got {
				kept = append(kept, e.Pos.String())
			}
			if text := strings.Join(kept, " "); text != c.record {
				t.Errorf("the record holds %s, want %s", text, c.record)
			}
			n, body := 0, ""
			if c.damaged != "" {
				n = 1
				body = fmt.Sprintf("{\"epoch\":%d,\"number\":%d,\"kind\":%d,\"at\":%q,\"body\":%q}\n",
					bad.Pos.Epoch, bad.Pos.Number, bad.Kind, bad.At.UTC().Format("2006-01-02T15:04:05Z07:00"), base64.StdEncoding.EncodeToString(bad.Body))
			}
			want := fmt.Sprintf("{\"format\":%q,\"organization\":%q,\"run\":%q,\"entries\":%d,\"cause\":\"the cause\"}\n%s",
				journal.UnreadableFormat, refA.Org, refA.Run, n, body)
			if unread.String() != want {
				t.Errorf("the second output is\n%swant\n%s", unread.String(), want)
			}
			if err := journal.Salvage(t.Context(), st, b.sealer, refA, cause, &again, &unreadAgain); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(again.Bytes(), record.Bytes()) || !bytes.Equal(unreadAgain.Bytes(), unread.Bytes()) {
				t.Error("the second try wrote other bytes")
			}
		})
	}

	// A key that cannot be had now may be there later: the entries are not given up for it.
	b, _ := write(t)
	var record, unread bytes.Buffer
	noKeys := journal.NewSealer(core.NewRuntime(), &ring{})
	if err := journal.Salvage(t.Context(), b.st, noKeys, refA, errNoKey, &record, &unread); !errors.Is(err, errNoKey) || record.Len()+unread.Len() > 0 {
		t.Errorf("without a key: %v, and %d bytes were written", err, record.Len()+unread.Len())
	}
	// A key version that does not exist will never be there: every entry goes to the second output.
	gone := journal.NewSealer(core.NewRuntime(), &ring{missing: port.ErrNoKeyVersion})
	var none, all bytes.Buffer
	if err := journal.Salvage(t.Context(), b.st, gone, refA, errNoKey, &none, &all); err != nil {
		t.Errorf("without a key version: %v", err)
	} else if kept, err := unpack(t, refA, none.Bytes()); err != nil || len(kept) != 0 || strings.Count(all.String(), "\n") != 1+6 {
		t.Errorf("without a key version the record holds %d entries (%v), and the second output is\n%s", len(kept), err, all.String())
	}
	if err := journal.Salvage(t.Context(), mem.New(core.NewRuntime()), b.sealer, refA, errNoKey, &record, &unread); !errors.Is(err, journal.ErrEmpty) {
		t.Errorf("an empty journal: %v", err)
	}
}
