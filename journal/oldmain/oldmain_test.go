package journal_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	journal "github.com/veyraco/fingers/journal/oldmain"
	"github.com/veyraco/fingers/journal/oldmain/mem"
)

type ring struct{}

func (ring) DataKey(context.Context, core.OrgID) (uint32, []byte, error) {
	return 1, bytes.Repeat([]byte{1}, 32), nil
}

func (ring) DataKeyVersion(context.Context, core.OrgID, uint32) ([]byte, error) {
	return bytes.Repeat([]byte{1}, 32), nil
}

// The code of the version 04479f1 writes the two files of testdata byte for byte: each body from its message, and the record from
// the journal of these bodies.
func TestTheOldVersionWritesTheOldFiles(t *testing.T) {
	record, err := os.ReadFile("../testdata/old_record.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	ref, _, err := journal.RecordRef(bytes.NewReader(record))
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile("../testdata/old_journal.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	st, sealer := mem.New(core.NewRuntime()), journal.NewSealer(core.NewRuntime(), ring{})
	n := 0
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
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := journal.EncodeBody(e.Kind, body)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(plain, e.Body) {
			t.Errorf("OLD the entry %d/%d is written as %x, and the file has %x", e.Epoch, e.Number, plain, e.Body)
		}
		pos := journal.Pos{Epoch: e.Epoch, Number: e.Number}
		sealed, err := sealer.Seal(ref.Org, ref, pos, e.Kind, plain)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Append(t.Context(), ref, journal.Entry{Pos: pos, Kind: e.Kind, At: e.At, Body: sealed}); err != nil {
			t.Fatal(err)
		}
		n++
	}
	var out bytes.Buffer
	if err := journal.Pack(t.Context(), st, sealer, ref, &out); err != nil {
		t.Fatal(err)
	}
	got, want := strings.Split(out.String(), "\n"), strings.Split(string(record), "\n")
	if len(got) != len(want) {
		t.Errorf("OLD the record has %d lines, and the file %d", len(got), len(want))
	}
	for i := range min(len(got), len(want)) {
		if got[i] != want[i] {
			t.Errorf("OLD line %d\n old %s\nfile %s", i+1, got[i], want[i])
		}
	}
	if n != 13 {
		t.Errorf("%d entries", n)
	}
}
