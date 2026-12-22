package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/session"
)

// written is a journal on a file, with what a test needs to write into it.
type written struct {
	*Journal
	t      *testing.T
	sealer journal.Sealer
	path   string
}

var testJournal = journal.Ref{Org: testRun.Org, Run: testRun.Run}

func newJournal(t *testing.T, object func(context.Context, string) ([]byte, error)) written {
	t.Helper()
	rt := core.NewRuntime()
	sealer := journal.NewSealer(rt, fake.NewKeyRing().Connect(rt))
	path := filepath.Join(t.TempDir(), "run.jsonl")
	return written{NewJournal(rt, sealer, testJournal, path, object), t, sealer, path}
}

// entry seals a body for a place.
func (w written) entry(epoch core.Epoch, number core.Number, kind journal.Kind, m proto.Message) journal.Entry {
	w.t.Helper()
	plain, err := proto.Marshal(m)
	if err != nil {
		w.t.Fatal(err)
	}
	e := journal.Entry{Pos: journal.Pos{Epoch: epoch, Number: number}, Kind: kind, At: time.UnixMilli(1767225600000 + int64(number)).UTC()}
	if e.Body, err = w.sealer.Seal(testJournal.Org, testJournal, e.Pos, kind, plain); err != nil {
		w.t.Fatal(err)
	}
	return e
}

func (w written) add(e journal.Entry) {
	w.t.Helper()
	if err := w.Append(w.t.Context(), testJournal, e); err != nil {
		w.t.Fatalf("Append %s: %v", e.Pos, err)
	}
}

func (w written) file() string {
	w.t.Helper()
	text, err := os.ReadFile(w.path)
	if err != nil {
		w.t.Fatal(err)
	}
	return string(text)
}

// check compares the file with the session that the packed record of the run gives.
func (w written) check(object func(context.Context, string) ([]byte, error)) {
	w.t.Helper()
	var record, want bytes.Buffer
	if err := journal.Pack(w.t.Context(), w, w.sealer, testJournal, &record); err != nil {
		w.t.Fatal(err)
	}
	h, es, err := session.FromRunRecord(w.t.Context(), &record, w.sealer, object)
	if err != nil {
		w.t.Fatal(err)
	}
	if err := session.Write(&want, h, es); err != nil {
		w.t.Fatal(err)
	}
	if got := w.file(); got != want.String() {
		w.t.Errorf("the file is\n%s\nwant\n%s", got, want.String())
	}
}

func opens(reason journalv1.OpenReason, after journal.Pos, order string) *journalv1.Open {
	o := &journalv1.Open{Reason: reason}
	if after != (journal.Pos{}) {
		o.LastAccepted = &journalv1.Position{Epoch: uint32(after.Epoch), Number: uint32(after.Number)}
	}
	if order != "" {
		o.Start = &journalv1.StartContext{OrderMessage: []byte(order)}
	}
	return o
}

func answers(turn uint32, text string) *journalv1.Answer {
	return &journalv1.Answer{Turn: turn, Family: dialect.OpenAIChat, Model: "m", StopReason: uint32(dialect.StopEnd),
		Parts: []*journalv1.AnswerPart{{Part: &journalv1.AnswerPart_Text{Text: []byte(text)}}}}
}

const start, takeover = journalv1.OpenReason_OPEN_REASON_START, journalv1.OpenReason_OPEN_REASON_TAKEOVER

// TestFileFollowsTheRun: after every entry the file is the session of the journal, and what was written
// stays where it is.
func TestFileFollowsTheRun(t *testing.T) {
	w := newJournal(t, nil)
	if _, err := os.Stat(w.path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("there is a file before the first entry: %v", err)
	}
	before := ""
	for i, e := range []journal.Entry{
		w.entry(1, 1, journal.KindOpen, opens(start, journal.Pos{}, "go")),
		w.entry(1, 2, journal.KindAnswer, answers(1, "one")),
		w.entry(1, 3, journal.KindFlags, &journalv1.Flags{PrivateRead: true}),
		w.entry(1, 4, journal.KindAnswer, answers(2, "two")),
		w.entry(2, 5, journal.KindOpen, opens(takeover, journal.Pos{Epoch: 1, Number: 4}, "")),
		w.entry(2, 6, journal.KindAnswer, answers(3, "three")),
	} {
		w.add(e)
		w.check(nil)
		now := w.file()
		if !strings.HasPrefix(now, before) {
			t.Errorf("entry %d changed what was written", i+1)
		}
		before = now
		w.add(e) // the engine repeats an append whose answer it did not get
		if w.file() != now {
			t.Errorf("the repeat of entry %d wrote something", i+1)
		}
	}
	info, err := os.Stat(w.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the file has the mode %v", info.Mode())
	}
	if err := w.Close(t.Context(), testJournal, time.Now()); err != nil {
		t.Error(err)
	}
	if err := w.Drop(t.Context(), testJournal); err != nil || w.file() != before {
		t.Errorf("dropping the journal touched the file: %v", err)
	}
}

// TestLeftOutEntries: a new holder that goes on from an earlier entry takes the ones after it out of the
// file too, and a late entry of the old holder does not come back.
func TestLeftOutEntries(t *testing.T) {
	w := newJournal(t, nil)
	w.add(w.entry(1, 1, journal.KindOpen, opens(start, journal.Pos{}, "go")))
	w.add(w.entry(1, 2, journal.KindAnswer, answers(1, "lost")))
	w.add(w.entry(2, 2, journal.KindOpen, opens(takeover, journal.Pos{Epoch: 1, Number: 1}, "")))
	w.add(w.entry(2, 3, journal.KindAnswer, answers(1, "kept")))
	w.add(w.entry(1, 3, journal.KindAnswer, answers(2, "late")))
	w.check(nil)
	if text := w.file(); strings.Contains(text, "lost") || strings.Contains(text, "late") || !strings.Contains(text, "kept") {
		t.Errorf("the file is\n%s", text)
	}
	if rest, err := os.ReadDir(filepath.Dir(w.path)); err != nil || len(rest) != 1 {
		t.Errorf("%d files are left: %v", len(rest), err)
	}
}

// TestFileInTheWay: a file that is there is never written to.
func TestFileInTheWay(t *testing.T) {
	w := newJournal(t, nil)
	if err := os.WriteFile(w.path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	first := w.entry(1, 1, journal.KindOpen, opens(start, journal.Pos{}, "go"))
	for range 2 {
		if err := w.Append(t.Context(), testJournal, first); !errors.Is(err, os.ErrExist) {
			t.Errorf("got %v", err)
		}
	}
	if w.file() != "mine" {
		t.Error("the file of somebody else was changed")
	}
	if err := os.Remove(w.path); err != nil {
		t.Fatal(err)
	}
	w.add(first) // the repeat mends what failed
	w.check(nil)
}

// TestObjectsInTheFile: a picture the journal names is in the file, and a store of objects that fails for
// a moment costs nothing but a repeat.
func TestObjectsInTheFile(t *testing.T) {
	down := true
	object := func(context.Context, string) ([]byte, error) {
		if down {
			return nil, errors.New("not now")
		}
		return []byte("hi"), nil
	}
	w := newJournal(t, object)
	sum := sha256.Sum256([]byte("hi"))
	open := opens(start, journal.Pos{}, "")
	open.Start = &journalv1.StartContext{OrderContent: []*journalv1.ContentPart{{Part: &journalv1.ContentPart_Image{
		Image: &journalv1.ImageRef{MediaType: "image/png", Size: 2, Hash: sum[:]},
	}}}}
	first := w.entry(1, 1, journal.KindOpen, open)
	if err := w.Append(t.Context(), testJournal, first); err == nil {
		t.Error("the entry was accepted without its picture")
	}
	down = false
	w.add(first)
	w.check(object)
	if !strings.Contains(w.file(), `"data":"aGk="`) {
		t.Errorf("the file is\n%s", w.file())
	}
}

func TestOtherRun(t *testing.T) {
	w := newJournal(t, nil)
	other := journal.Ref{Org: testRun.Org, Run: core.RunID{9}}
	if err := w.Append(t.Context(), other, journal.Entry{}); !errors.Is(err, ErrOtherRun) {
		t.Errorf("Append: %v", err)
	}
	if err := w.Close(t.Context(), other, time.Now()); !errors.Is(err, ErrOtherRun) {
		t.Errorf("Close: %v", err)
	}
}

// TestState: a local run is placed and waits for its engine in the one shard there is.
func TestState(t *testing.T) {
	order := runstate.OrderRow{Org: testRun.Org, ID: core.OrderID{7}, AttemptsAllowed: 1}
	s, err := NewState(core.NewRuntime(), order, runstate.RunRow{ID: testRun.Run, Manifest: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	row, ok := s.Platform.Run(testRun.Org, testRun.Run)
	if !ok || row.State != core.RunPlaced || row.Order != order.ID || row.Attempt != 1 || row.RunShard != 0 {
		t.Errorf("the run is %+v, %v", row, ok)
	}
	if _, err := NewState(core.NewRuntime(), runstate.OrderRow{}, runstate.RunRow{ID: testRun.Run}); !errors.Is(err, runstate.ErrInput) {
		t.Errorf("an order without an id: %v", err)
	}
}
