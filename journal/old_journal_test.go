package journal_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal"
)

// oldJournal returns the entries of testdata/old_journal.jsonl, with plain bodies, and the record that was packed from them.
// Both hold the bytes that the version 04479f1 wrote, the last one before the kind 11 and the fields that came with it: every
// kind that it had, with every field. The two files are never written again.
func oldJournal(t *testing.T) (journal.Ref, []journal.Entry, []byte) {
	t.Helper()
	record, err := os.ReadFile(filepath.Join("testdata", "old_record.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	ref, _, err := journal.RecordRef(bytes.NewReader(record))
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(filepath.Join("testdata", "old_journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []journal.Entry
	for line := range bytes.Lines(text) {
		var e struct {
			Epoch  core.Epoch   `json:"epoch"`
			Number core.Number  `json:"number"`
			Kind   journal.Kind `json:"kind"`
			At     time.Time    `json:"at"`
			Body   []byte       `json:"body"`
		}
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, journal.Entry{Pos: journal.Pos{Epoch: e.Epoch, Number: e.Number}, Kind: e.Kind, At: e.At, Body: e.Body})
	}
	return ref, out, record
}

// A journal from before a field was added is read, packed and unpacked without a difference, for ever: a field is only added,
// and no reader may ask for it. The exceptions are the reserved kinds 7 and 12: the old journal has an entry of each, so it
// is refused as a whole. Everything else of it is read here with an empty flags entry at those positions, which keeps the
// chain.
func TestAnOlderJournalIsRead(t *testing.T) {
	ref, old, record := oldJournal(t)
	asWritten, b, kinds := newBook(t, ref), newBook(t, ref), map[journal.Kind]bool{}
	reserved := 0
	for i, e := range old {
		asWritten.plain(e.Pos.Epoch, e.Kind, e.Body)
		if e.Kind == journal.Kind(7) || e.Kind == journal.Kind(12) {
			reserved, old[i].Kind, old[i].Body = reserved+1, journal.KindFlags, []byte{}
		}
		b.plain(old[i].Pos.Epoch, old[i].Kind, old[i].Body)
		kinds[old[i].Kind] = true
	}
	if reserved != 2 {
		t.Fatal("the old journal has no entry of both reserved kinds")
	}
	if _, _, err := journal.Load(t.Context(), asWritten.st, asWritten.sealer, ref); !errors.Is(err, journal.ErrBody) ||
		!strings.Contains(err.Error(), "reserved") {
		t.Errorf("the old journal as it was written gave %v", err)
	}
	if _, err := unpack(t, ref, record); !errors.Is(err, journal.ErrBody) || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("the old record as it was written gave %v", err)
	}
	for _, kind := range allKinds() {
		if !kinds[kind] && kind != journal.KindScriptCalls && kind != journal.KindMove && kind != journal.KindWithdrawn {
			t.Errorf("the old journal has no entry of the kind %s", kind)
		}
	}

	read, _, err := journal.Load(t.Context(), b.st, b.sealer, ref)
	if err != nil {
		t.Fatal(err)
	}
	if diff := same(read, old); diff != "" {
		t.Errorf("the journal read back: %s", diff)
	}
	for _, e := range read {
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			t.Fatal(err)
		}
		if again := encode(t, e.Kind, body); !bytes.Equal(again, e.Body) {
			t.Errorf("the body of %s is written as %x, and was %x", e.Pos, again, e.Body)
		}
	}

	got, want := strings.Split(string(b.pack()), "\n"), strings.Split(string(record), "\n")
	if len(got) != len(want) {
		t.Errorf("packed again the record has %d lines, want %d", len(got), len(want))
	}
	var flags []int // the lines of the entries that stand in for those of the reserved kinds
	for i := range min(len(got), len(want)) {
		if strings.Contains(want[i], `"kind":7,`) || strings.Contains(want[i], `"kind":12,`) {
			flags = append(flags, i)
			continue
		}
		if got[i] != want[i] {
			t.Errorf("line %d of the record\n got %s\nwant %s", i+1, got[i], want[i])
		}
	}
	if len(flags) != 2 || len(got) != len(want) {
		t.Fatal("the packed record cannot be compared line by line")
	}
	for _, i := range flags {
		want[i] = got[i]
	}
	unpacked, err := unpack(t, ref, []byte(strings.Join(want, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if diff := same(unpacked, old); diff != "" {
		t.Errorf("the record read back: %s", diff)
	}
}
