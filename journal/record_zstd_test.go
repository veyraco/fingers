package journal_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/veyraco/fingers/journal"
)

// A record is stored compressed, in frames of 1 MiB of text, and reads as it was written. A record that was stored plain
// reads as before, and one that is cut off is not taken for a whole one (FG34).
func TestARecordIsStoredCompressed(t *testing.T) {
	text := bytes.Repeat([]byte(`{"kind":"results","text":"the same words again and again"}`+"\n"), 50_000) // about 3 MB
	var stored bytes.Buffer
	w := journal.NewRecordWriter(&stored)
	for rest := text; len(rest) > 0; { // in pieces of an odd size, as lines come
		n := min(len(rest), 70_001)
		if _, err := w.Write(rest[:n]); err != nil {
			t.Fatal(err)
		}
		rest = rest[n:]
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	record := stored.Bytes()
	if len(record) < 4 || string(record[:4]) != "\x28\xb5\x2f\xfd" || len(record) > len(text)/4 {
		t.Fatalf("%d bytes of text are stored as %d bytes", len(text), len(record))
	}
	if frames := bytes.Count(record, []byte("\x28\xb5\x2f\xfd")); frames != 3 {
		t.Errorf("%d frames, want one for each MiB", frames)
	}

	got, err := io.ReadAll(journal.NewRecordReader(bytes.NewReader(record)))
	if err != nil || !bytes.Equal(got, text) {
		t.Errorf("%d bytes of %d came back, with %v", len(got), len(text), err)
	}
	for _, plain := range []string{"", "{}", "{\"a\":1}\n{\"a\":2}\n"} {
		got, err := io.ReadAll(journal.NewRecordReader(strings.NewReader(plain)))
		if err != nil || string(got) != plain {
			t.Errorf("a plain record %q reads as %q, with %v", plain, got, err)
		}
	}
	for _, cut := range []int{5, len(record) / 2, len(record) - 1} {
		if _, err := io.ReadAll(journal.NewRecordReader(bytes.NewReader(record[:cut]))); err == nil {
			t.Errorf("a record that is cut behind byte %d reads as a whole one", cut)
		}
	}
}
