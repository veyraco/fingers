package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/journal/mem"
	"github.com/veyraco/fingers/port"
)

// packed stores a journal with these bodies and returns the store and the record of the run.
func packed(t *testing.T, bodies ...body) (*mem.Store, []byte) {
	t.Helper()
	return packedWith(t, plainSealer{}, bodies...)
}

// packedWith is packed with another sealer.
func packedWith(t *testing.T, s journal.Sealer, bodies ...body) (*mem.Store, []byte) {
	t.Helper()
	st := mem.New(core.NewRuntime())
	for i, b := range bodies {
		e := journal.Entry{
			Pos:  journal.Pos{Epoch: 1, Number: core.Number(i + 1)},
			Kind: b.kind,
			At:   time.UnixMilli(1767225600000 + int64(i)),
		}
		plain, err := proto.Marshal(b.m)
		if err != nil {
			t.Fatal(err)
		}
		if e.Body, err = s.Seal(testRef.Org, testRef, e.Pos, e.Kind, plain); err != nil {
			t.Fatal(err)
		}
		if err := st.Append(t.Context(), testRef, e); err != nil {
			t.Fatal(err)
		}
	}
	var record bytes.Buffer
	if err := journal.Pack(t.Context(), st, s, testRef, &record); err != nil {
		t.Fatal(err)
	}
	return st, record.Bytes()
}

// host is a store of objects.
type host map[string][]byte

func (h host) object(_ context.Context, locator string) ([]byte, error) {
	if data, ok := h[locator]; ok {
		return data, nil
	}
	return nil, ErrNoObject
}

// imageOf is a reference to an image as a journal holds it.
func imageOf(data, locator string) *journalv1.ContentPart {
	sum := sha256.Sum256([]byte(data))
	return &journalv1.ContentPart{Part: &journalv1.ContentPart_Image{Image: &journalv1.ImageRef{
		MediaType: "image/png", Size: uint64(len(data)), Hash: sum[:], Locator: locator,
	}}}
}

// withObjects is a run that names an image in its order, a result that is an object of its own, and
// an image in a result.
func withObjects() []body {
	return []body{
		{journal.KindOpen, &journalv1.Open{Reason: journalv1.OpenReason_OPEN_REASON_START, Start: &journalv1.StartContext{
			OrderContent: []*journalv1.ContentPart{{Part: &journalv1.ContentPart_Text{Text: []byte("look")}}, imageOf("order", "")},
		}}},
		callAnswer(1, &journalv1.ToolCall{ProviderId: "a", Tool: "bash"}, &journalv1.ToolCall{ProviderId: "b", Tool: "read"}),
		results(1,
			&journalv1.CallResult{Status: uint32(port.ToolOK), Content: &journalv1.CallResult_ObjectKey{ObjectKey: "long"}},
			&journalv1.CallResult{Status: uint32(port.ToolOK), Content: &journalv1.CallResult_Parts{Parts: &journalv1.ContentParts{
				Parts: []*journalv1.ContentPart{imageOf("result", "kept/7")},
			}}}),
		textAnswer(2, "done"),
	}
}

// TestRecordRoundTrip: the packed record of a run gives the same session as its journal, also for
// what a session cannot hold.
func TestRecordRoundTrip(t *testing.T) {
	bodies := append(withObjects(),
		steer(journal.SignalSteer, "faster"),
		body{journal.KindCompacted, &journalv1.Compacted{ThroughTurn: 1, Summary: []byte("Sum."), Plan: []byte("p")}},
		body{journal.KindFlags, &journalv1.Flags{PrivateRead: true}},
		body{journal.KindSession, &journalv1.SessionEntries{Entries: []*journalv1.SessionEntry{
			{Raw: []byte(`{ "type":"label","id":"l1","parentId":"gone","targetId":"x","label":"\u0061"}`)},
		}}},
		textAnswer(3, "after"),
		body{journal.KindClose, &journalv1.Close{}})
	st, record := packed(t, bodies...)
	want, wantEntries, err := FromJournal(testRef, plainSealer{}, func(yield func(journal.Entry) error) error {
		return st.Read(t.Context(), testRef, journal.Pos{}, yield)
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, object := range map[string]func(context.Context, string) ([]byte, error){
		"no function": nil, "no object": host{}.object,
	} {
		h, es, err := FromRunRecord(t.Context(), bytes.NewReader(record), plainSealer{}, object)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, want := written(t, h, es), written(t, want, wantEntries); got != want {
			t.Errorf("%s: the record gives\n%s\nthe journal\n%s", name, got, want)
		}
	}

	for name, damaged := range map[string][]byte{"cut off": record[:len(record)-2], "empty": nil} {
		if _, _, err := FromRunRecord(t.Context(), bytes.NewReader(damaged), plainSealer{}, nil); !errors.Is(err, journal.ErrRecord) {
			t.Errorf("%s: got %v, want ErrRecord", name, err)
		}
	}
}

// TestRecordWithObjects: what the host still has stands in the session as it was, and the model that
// goes on with the session gets the same bytes.
func TestRecordWithObjects(t *testing.T) {
	sum := sha256.Sum256([]byte("order"))
	h := host{hex.EncodeToString(sum[:]): []byte("order"), "kept/7": []byte("result"), "long": []byte("all of it")}
	_, record := packed(t, withObjects()...)
	_, es, err := FromRunRecord(t.Context(), bytes.NewReader(record), plainSealer{}, h.object)
	if err != nil {
		t.Fatal(err)
	}
	blocks := project(t, es)
	order, answers := blocks[0].Content, blocks[2].Results
	if len(order) != 2 || string(order[1].Image.Data) != "order" || order[1].Image.MediaType != "image/png" || order[1].Image.Hash != sum {
		t.Errorf("the order is %+v", order)
	}
	if got := string(answers[0].Body); got != "all of it" {
		t.Errorf("the long result is %q", got)
	}
	if c := answers[1].Content; len(c) != 1 || string(c[0].Image.Data) != "result" {
		t.Errorf("the image of the result is %+v", c)
	}
	if raw := string(es[0].Raw); !strings.Contains(raw, `{"type":"image","data":"b3JkZXI=","mimeType":"image/png"}`) {
		t.Errorf("the image is not inline: %s", raw)
	}

	// Each object is asked for alone: one that is gone leaves its text and the others stay.
	delete(h, "kept/7")
	if _, es, err = FromRunRecord(t.Context(), bytes.NewReader(record), plainSealer{}, h.object); err != nil {
		t.Fatal(err)
	}
	answers = project(t, es)[2].Results
	if got := string(answers[0].Body); got != "all of it" {
		t.Errorf("the long result is %q", got)
	}
	if got := string(es[3].Raw); !strings.Contains(got, texts.Get(imageElsewhere)) {
		t.Errorf("the image that is gone left %s", got)
	}
}

// TestRecordRefusesOtherObjects: an image whose size or hash is not the stated one ends the export,
// and so does any error of the host but ErrNoObject. None of them is a fault of the journal.
func TestRecordRefusesOtherObjects(t *testing.T) {
	lost := errors.New("the store is gone")
	for name, object := range map[string]func(context.Context, string) ([]byte, error){
		"another size": func(context.Context, string) ([]byte, error) { return []byte("orde"), nil },
		"another hash": func(context.Context, string) ([]byte, error) { return []byte("Order"), nil },
		"no bytes":     func(context.Context, string) ([]byte, error) { return nil, nil },
		"an error":     func(context.Context, string) ([]byte, error) { return nil, lost },
	} {
		_, record := packed(t, withObjects()...)
		h, es, err := FromRunRecord(t.Context(), bytes.NewReader(record), plainSealer{}, object)
		if err == nil || errors.Is(err, ErrBadJournal) || h.ID != "" || es != nil {
			t.Errorf("%s: got %d entries and the error %v", name, len(es), err)
		}
		if name == "an error" && !errors.Is(err, lost) {
			t.Errorf("the error of the host is not in %v", err)
		}
	}
}

// TestCarry: a run that goes on with a session tells the model the same conversation. The message
// that an edit or a label names is there before it, with its old id, also from another branch.
func TestCarry(t *testing.T) {
	lines := []string{
		`{"type":"session","version":3,"id":"s","timestamp":"2026-01-01T00:00:00.000Z","cwd":"/w"}`,
		`{ "type":"message","id":"u1","parentId":null,"timestamp":"2026-01-01T00:00:01.000Z","message":{"role":"user","content":"\u0061 secret"}}`,
		`{"type":"message","id":"u2","parentId":"u1","message":{"role":"user","content":"left"}}`,
		`{"type":"message","id":"u3","parentId":"u2","message":{"role":"user","content":"named"}}`,
		`{"type":"message","id":"u4","parentId":"u3","message":{"role":"user","content":"never named"}}`,
		`{"type":"message","id":"u5","parentId":"u1","message":{"role":"user","content":"right"}}`,
		`half a li`,
		`{"type":"context_edit","id":"e1","parentId":"u5","targetId":"u1","replacement":{"content":"public"}}`,
		`{"type":"label","id":"l1","parentId":"e1","targetId":"u3","label":"here"}`,
		`{"type":"message","id":"u6","parentId":"u5","message":{"role":"user","content":"another end"}}`,
	}
	_, es := parse(t, strings.Join(lines, "\n")+"\n")
	bodies, err := Carry(es, "l1")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, b := range bodies {
		for _, e := range b.GetEntries() {
			ids = append(ids, e.GetId())
		}
	}
	if want := []string{"u1", "u5", "e1", "u2", "u3", "l1"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("carried %q, want %q", ids, want)
	}

	journalBodies := []body{{journal.KindOpen, &journalv1.Open{Reason: journalv1.OpenReason_OPEN_REASON_START}}}
	for _, b := range bodies {
		journalBodies = append(journalBodies, body{journal.KindSession, b})
	}
	out := exported(t, append(journalBodies, textAnswer(1, "yes"))...)
	for i, e := range out[:len(ids)] {
		if from := es[slices.IndexFunc(es, func(o Entry) bool { return o.ID == e.ID })]; string(e.Raw) != string(from.Raw) {
			t.Errorf("entry %d is %s, want %s", i, e.Raw, from.Raw)
		}
	}
	want := []string{"user", " text public", "user", " text right", "assistant openai_chat m ", " text yes"}
	if got := sayBlocks(t, project(t, out)); !reflect.DeepEqual(got, want) {
		t.Errorf("the model gets %q, want %q", got, want)
	}
}

// TestCarrySplits: many entries become several bodies, each small enough for the journal, and one
// that is too large alone is not cut.
func TestCarrySplits(t *testing.T) {
	var es []Entry
	parent := "null"
	for _, id := range []string{"a", "b", "c", "d"} {
		size := carriedBytes / 3
		if id == "d" {
			size = 2 * journal.MaxEntryBytes
		}
		raw := `{"type":"custom","id":"` + id + `","parentId":` + parent + `,"data":"` + strings.Repeat("x", size) + `"}`
		es = append(es, parseEntry([]byte(raw)))
		parent = `"` + id + `"`
	}
	bodies, err := Carry(es, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, b := range bodies {
		got = append(got, len(b.GetEntries()))
	}
	if want := []int{2, 1, 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("bodies of %v entries, want %v", got, want)
	}
	if raw := bodies[2].GetEntries()[0].GetRaw(); !bytes.Equal(raw, es[3].Raw) {
		t.Errorf("the large entry has %d bytes, want %d", len(raw), len(es[3].Raw))
	}

	if none, err := Carry(nil, ""); err != nil || len(none) != 0 {
		t.Errorf("an empty session gives %d bodies and %v", len(none), err)
	}
	circle := []Entry{parseEntry([]byte(`{"type":"custom","id":"a","parentId":"b"}`)), parseEntry([]byte(`{"type":"custom","id":"b","parentId":"a"}`))}
	if _, err := Carry(circle, ""); !errors.Is(err, ErrBadSession) {
		t.Errorf("a circle gives %v", err)
	}
}

// TestCompactionsKeepTheOrder: the order stands word for word between the system text and the summary, with
// its picture, after the first compaction and after the second one.
func TestCompactionsKeepTheOrder(t *testing.T) {
	sum := sha256.Sum256([]byte("order"))
	objects := host{hex.EncodeToString(sum[:]): []byte("order")}
	image := " image image/png " + base64.StdEncoding.EncodeToString([]byte("order"))
	for name, c := range map[string]struct {
		open   body
		object func(context.Context, string) ([]byte, error)
		order  []string
	}{
		"text":                 {start("do it"), nil, []string{"user", " text do it"}},
		"picture":              {withObjects()[0], objects.object, []string{"user", " text look", image}},
		"picture that is gone": {withObjects()[0], host{}.object, []string{"user", " text look", " text " + texts.Get(imageElsewhere)}},
	} {
		first := textAnswer(1, "one")
		first.m.(*journalv1.Answer).SystemChanges = []*journalv1.SystemChange{{Text: []byte("rules")}}
		_, record := packed(t, c.open, first, textAnswer(2, "two"),
			body{journal.KindCompacted, &journalv1.Compacted{ThroughTurn: 1, Summary: []byte("Sum 1.")}},
			textAnswer(3, "three"),
			body{journal.KindCompacted, &journalv1.Compacted{ThroughTurn: 2, Summary: []byte("Sum 2.")}},
			textAnswer(4, "four"))
		_, es, err := FromRunRecord(t.Context(), bytes.NewReader(record), plainSealer{}, c.object)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		n := len(es)
		for _, at := range []struct {
			leaf, summary string
			kept          []string
		}{
			{es[n-3].ID, "Sum 1.", []string{"two", "three"}}, // the last entry before the second compaction
			{es[n-1].ID, "Sum 2.", []string{"three", "four"}},
		} {
			want := slices.Concat([]string{"system", " text rules"}, c.order,
				[]string{"user", " text " + summaryPrefix + at.summary + summarySuffix})
			for _, text := range at.kept {
				want = append(want, "assistant openai_chat m ", " text "+text)
			}
			blocks, err := Project(es, at.leaf)
			if err != nil {
				t.Fatalf("%s, %s: %v", name, at.summary, err)
			}
			if got := sayBlocks(t, blocks); !slices.Equal(got, want) {
				t.Errorf("%s, %s: got\n %s\nwant\n %s", name, at.summary, strings.Join(got, "\n "), strings.Join(want, "\n "))
			}
		}
	}
}
