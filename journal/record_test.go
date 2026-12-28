package journal_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/journal/mem"
)

func (b *book) pack() []byte {
	b.t.Helper()
	var out bytes.Buffer
	if err := journal.Pack(b.t.Context(), b.st, b.sealer, b.ref, &out); err != nil {
		b.t.Fatal(err)
	}
	return out.Bytes()
}

// unpack returns the entries of a record with their bodies plain.
func unpack(t *testing.T, ref journal.Ref, record []byte) ([]journal.Entry, error) {
	t.Helper()
	s := newSealer()
	var got []journal.Entry
	err := journal.Unpack(t.Context(), s, ref, bytes.NewReader(record), func(e journal.Entry) error {
		plain, err := s.Open(ref.Org, ref, e.Pos, e.Kind, e.Body)
		e.Body = plain
		got = append(got, e)
		return err
	})
	return got, err
}

// lines returns the lines of a record without its header.
func lines(t *testing.T, record []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	for text := range bytes.Lines(record) {
		var line map[string]any
		if err := json.Unmarshal(text, &line); err != nil {
			t.Fatal(err)
		}
		out = append(out, line)
	}
	return out[1:]
}

// filler gives every field of a message a value, or with some of them left out.
type filler struct {
	rng     *rand.Rand
	partial bool
	count   int
}

func (f *filler) fill(m protoreflect.Message) {
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		if of := fd.ContainingOneof(); of != nil {
			if of.Fields().Get(0) != fd {
				continue // chosen together with the first field of the group
			}
			fd = of.Fields().Get(f.rng.IntN(of.Fields().Len()))
		} else if f.partial && fd.Name() != "parts" && f.rng.IntN(3) == 0 {
			continue
		}
		switch {
		case fd.IsList():
			list := m.Mutable(fd).List()
			for range 1 + f.rng.IntN(3) {
				if fd.Message() != nil {
					f.message(list.AppendMutable().Message())
				} else {
					list.Append(f.value(fd))
				}
			}
		case fd.Message() != nil:
			f.message(m.Mutable(fd).Message())
		default:
			m.Set(fd, f.value(fd))
		}
	}
}

func (f *filler) message(m protoreflect.Message) {
	if ts, ok := m.Interface().(*timestamppb.Timestamp); ok {
		ts.Seconds, ts.Nanos = f.rng.Int64N(4e9), f.rng.Int32N(1e9)
		return
	}
	f.fill(m)
}

func (f *filler) value(fd protoreflect.FieldDescriptor) protoreflect.Value {
	f.count++
	text := "text " + strconv.Itoa(f.count) + " <a href=\"x\">\n\t\\ çalışma \u2028 \x00"
	switch fd.Kind() {
	case protoreflect.BoolKind:
		return protoreflect.ValueOfBool(true)
	case protoreflect.EnumKind:
		return protoreflect.ValueOfEnum(protoreflect.EnumNumber(1 + f.rng.IntN(fd.Enum().Values().Len()-1)))
	case protoreflect.Uint32Kind:
		return protoreflect.ValueOfUint32(f.rng.Uint32())
	case protoreflect.Int64Kind:
		return protoreflect.ValueOfInt64(f.rng.Int64())
	case protoreflect.Uint64Kind:
		return protoreflect.ValueOfUint64(f.rng.Uint64())
	case protoreflect.StringKind:
		return protoreflect.ValueOfString(text)
	case protoreflect.BytesKind:
		size := 0
		switch name := string(fd.Name()); {
		case strings.HasSuffix(name, "_id"), name == "wait_for":
			size = 16
		case strings.HasSuffix(name, "hash"), strings.HasSuffix(name, "digest"):
			size = 32
		case name == "opaque", name == "signature", name == "entries":
			size = 1 + f.rng.IntN(50)
		default:
			return protoreflect.ValueOfBytes([]byte(text))
		}
		b := make([]byte, size)
		for i := range b {
			b[i] = byte(f.rng.Uint32())
		}
		return protoreflect.ValueOfBytes(b)
	}
	panic("a kind of field that no body had before: " + fd.Kind().String())
}

// Every field of every body must have its place in the lines of a record. A field that is
// added to journal.proto and forgotten in the record fails here: the record would still be
// complete, but only through the copy of the whole body.
func TestRecordSaysEveryFieldInItsLines(t *testing.T) {
	for _, kind := range allKinds() {
		for seed := range uint64(60) {
			f := &filler{rng: rand.New(rand.NewPCG(seed, uint64(kind))), partial: seed%2 == 1}
			body, err := journal.DecodeBody(kind, nil)
			if err != nil {
				t.Fatal(err)
			}
			f.fill(body.ProtoReflect())
			if open, ok := body.(*journalv1.Open); ok {
				open.LastAccepted = nil // it is the first entry
			}

			b := newBook(t, refA)
			if kind != journal.KindOpen {
				b.open(1, start)
			}
			b.add(1, kind, body)
			record := b.pack()
			for _, line := range lines(t, record) {
				if line["body"] != nil {
					t.Fatalf("%s, seed %d: the lines do not say everything: %v", kind, seed, line)
				}
			}
			got, err := unpack(t, refA, record)
			if err != nil {
				t.Fatalf("%s, seed %d: %v", kind, seed, err)
			}
			if diff := same(got, b.wrote); diff != "" {
				t.Fatalf("%s, seed %d: %s", kind, seed, diff)
			}
		}
	}
}

// What the lines cannot say is carried whole, so nothing is ever lost.
func TestRecordKeepsWhatItsLinesCannotSay(t *testing.T) {
	newer := protowire.AppendTag(encode(t, journal.KindFlags, &journalv1.Flags{PrivateRead: true}), 900, protowire.BytesType)
	newer = protowire.AppendString(newer, "a field of a newer version")
	image := &journalv1.ContentPart{Part: &journalv1.ContentPart_Image{Image: &journalv1.ImageRef{Hash: []byte{1}}}}
	bodies := []struct {
		name  string
		kind  journal.Kind
		plain []byte
		whole bool
	}{
		{"a field of a newer version", journal.KindFlags, newer, true},
		{"a kind of a newer version", 77, []byte("whatever it holds"), true},
		{"a body that is no message", journal.KindAnswer, []byte{0xff, 0xff}, true},
		{"text that is not UTF-8", journal.KindResults, encode(t, journal.KindResults, &journalv1.Results{Results: []*journalv1.CallResult{
			{Content: &journalv1.CallResult_Body{Body: []byte("caf\xe9")}},
		}}), true},
		{"an id of another length", journal.KindSteer, encode(t, journal.KindSteer, &journalv1.Steer{Signals: []*journalv1.AppliedSignal{{SignalId: []byte{1, 2}}}}), true},
		{"a time that does not exist", journal.KindPark, encode(t, journal.KindPark, &journalv1.Park{DueAt: &timestamppb.Timestamp{Nanos: -1}}), true},
		{"an empty kind of a newer version", 78, nil, false},
		{"no signals", journal.KindSteer, nil, false},
		{"no results", journal.KindResults, nil, false},
		{"an empty text", journal.KindResults, encode(t, journal.KindResults, &journalv1.Results{Results: []*journalv1.CallResult{
			{Content: &journalv1.CallResult_Body{}}, {},
			{Content: &journalv1.CallResult_Parts{Parts: &journalv1.ContentParts{Parts: []*journalv1.ContentPart{image, {}}}}},
		}}), false},
	}
	b := newBook(t, refA)
	b.open(1, start)
	for _, c := range bodies {
		b.plain(1, c.kind, c.plain)
	}
	record := b.pack()
	whole := map[float64]bool{}
	for _, line := range lines(t, record) {
		if line["body"] != nil {
			whole[line["number"].(float64)] = true
		}
	}
	for i, c := range bodies {
		if whole[float64(i+2)] != c.whole {
			t.Errorf("%s: carried whole is %t, want %t", c.name, !c.whole, c.whole)
		}
	}
	got, err := unpack(t, refA, record)
	if err != nil {
		t.Fatal(err)
	}
	if diff := same(got, b.wrote); diff != "" {
		t.Error(diff)
	}
}

func TestRecordHoldsTheAcceptedEntriesOnly(t *testing.T) {
	b := newBook(t, refA)
	b.open(1, start)
	b.add(1, journal.KindFlags, &journalv1.Flags{Hosts: []string{"accepted.example"}})
	accepted, last := b.wrote, b.last
	b.add(1, journal.KindFlags, &journalv1.Flags{Hosts: []string{"late.example"}})
	b.wrote, b.last = accepted, last
	b.open(2, takeover)
	b.add(2, journal.KindClose, &journalv1.Close{Outcome: 1})

	record := b.pack()
	if bytes.Contains(record, []byte("late.example")) {
		t.Error("the record holds an entry that came too late")
	}
	got, err := unpack(t, refA, record)
	if err != nil {
		t.Fatal(err)
	}
	if diff := same(got, b.wrote); diff != "" {
		t.Error(diff)
	}

	// The unpacked entries are a journal again.
	again, s := mem.New(core.NewRuntime()), newSealer()
	err = journal.Unpack(t.Context(), s, refA, bytes.NewReader(record), func(e journal.Entry) error {
		return again.Append(t.Context(), refA, e)
	})
	if err != nil {
		t.Fatal(err)
	}
	loaded, _, err := journal.Load(t.Context(), again, s, refA)
	if err != nil {
		t.Fatal(err)
	}
	if diff := same(loaded, b.wrote); diff != "" {
		t.Error(diff)
	}
}

func TestUnpackRefuses(t *testing.T) {
	b := newBook(t, refA)
	b.open(1, start)
	b.add(1, journal.KindFlags, &journalv1.Flags{PrivateRead: true})
	b.add(1, journal.KindClose, &journalv1.Close{Outcome: 1})
	record := b.pack()
	text := bytes.SplitAfter(bytes.TrimSuffix(record, []byte("\n")), []byte("\n"))
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	replace := func(old, with string) []byte { return bytes.Replace(record, []byte(old), []byte(with), 1) }

	// A record whose two entries have several lines: 1 and 2 are the open entry, 3 to 6 the
	// results, of which 6 is the line with the flags.
	several := newBook(t, refA)
	several.add(1, journal.KindOpen, &journalv1.Open{
		Reason: start, Start: &journalv1.StartContext{OrderMessage: []byte("Compare the reports.")},
	})
	several.add(1, journal.KindResults, &journalv1.Results{Turn: 1, PrivateRead: true, Results: []*journalv1.CallResult{
		{Number: 1, Status: 1}, {Number: 2, Status: 1}, {Number: 3, Status: 1},
	}})
	line := bytes.SplitAfter(bytes.TrimSuffix(several.pack(), []byte("\n")), []byte("\n"))
	if len(line) != 7 {
		t.Fatalf("the record has %d lines, want 7", len(line))
	}
	if _, err := unpack(t, refA, join(line...)); err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct {
		ref    journal.Ref
		record []byte
	}{
		"the record of another run":          {journal.Ref{Org: refA.Org, Run: core.RunID{9}}, record},
		"the record of another organization": {journal.Ref{Org: core.OrgID{9}, Run: refA.Run}, record},
		"nothing":                            {refA, nil},
		"no header":                          {refA, join(text[1:]...)},
		"another format":                     {refA, replace(journal.RecordFormat, "runrecord.v2")},
		"a record without its last line":     {refA, join(text[:3]...)},
		"a record cut in a line":             {refA, record[:len(record)-10]},
		"entries out of order":               {refA, join(text[0], text[2], text[1], text[3])},
		"a line that comes twice":            {refA, join(text[0], text[1], text[2], text[1], text[3])},
		"a field nobody knows":               {refA, replace(`"private_read"`, `"private_reed"`)},
		"a last entry cut after one line":    {refA, join(line[:4]...)},
		"an entry without its first line":    {refA, join(line[0], join(line[2:]...))},
		"an entry without a middle result":   {refA, join(join(line[:4]...), join(line[5:]...))},
		"results without their flags":        {refA, join(line[:6]...)},
		"a result that comes twice":          {refA, join(join(line[:5]...), join(line[4:]...))},
	} {
		if _, err := unpack(t, c.ref, c.record); !errors.Is(err, journal.ErrRecord) {
			t.Errorf("%s: %v", name, err)
		}
	}

	stop := errors.New("enough")
	err := journal.Unpack(t.Context(), newSealer(), refA, bytes.NewReader(record), func(journal.Entry) error { return stop })
	if !errors.Is(err, stop) {
		t.Errorf("a reader that stops got %v", err)
	}
	if err := journal.Pack(t.Context(), mem.New(core.NewRuntime()), newSealer(), refA, io.Discard); !errors.Is(err, journal.ErrEmpty) {
		t.Errorf("packing a run without a journal gave %v", err)
	}
}

func TestRecordRef(t *testing.T) {
	b := newBook(t, refA)
	b.open(1, start)
	record := b.pack()
	ref, rest, err := journal.RecordRef(bytes.NewReader(record))
	if err != nil || ref != refA {
		t.Fatalf("got %v, %v", ref, err)
	}
	if all, err := io.ReadAll(rest); err != nil || !bytes.Equal(all, record) {
		t.Errorf("the rest is not the whole record: %d bytes of %d, %v", len(all), len(record), err)
	}
	for _, text := range []string{"", "{}\n", "not json\n", strings.Repeat("x", 100_000)} {
		if _, _, err := journal.RecordRef(strings.NewReader(text)); !errors.Is(err, journal.ErrRecord) {
			t.Errorf("%.10q gave %v", text, err)
		}
	}
}

// A line of a session file must come out of the journal and of the record byte for byte:
// its signatures are opaque, and a session file is written back as it was.
func TestSessionEntriesKeepEveryByte(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "conformance", "session", "v3-*", "session.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no session files: %v", err)
	}
	types := map[string]bool{}
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		batch := &journalv1.SessionEntries{}
		for raw := range bytes.Lines(content) {
			var head struct {
				Type      string    `json:"type"`
				ID        string    `json:"id"`
				ParentID  string    `json:"parentId"`
				Timestamp time.Time `json:"timestamp"`
			}
			if json.Unmarshal(raw, &head) != nil || head.Type == "session" {
				continue // a damaged line, or the header of the file
			}
			types[head.Type] = true
			batch.Entries = append(batch.Entries, &journalv1.SessionEntry{
				Type: head.Type, Id: head.ID, ParentId: head.ParentID, At: timestamppb.New(head.Timestamp), Raw: raw,
			})
		}

		b := newBook(t, refA)
		b.open(1, start)
		b.add(1, journal.KindSession, batch)
		loaded, _, err := journal.Load(t.Context(), b.st, b.sealer, refA)
		if err != nil {
			t.Fatal(err)
		}
		unpacked, err := unpack(t, refA, b.pack())
		if err != nil {
			t.Fatal(err)
		}
		for from, entries := range map[string][]journal.Entry{"journal": loaded, "record": unpacked} {
			body, err := journal.DecodeBody(journal.KindSession, entries[1].Body)
			if err != nil {
				t.Fatal(err)
			}
			if !proto.Equal(body, batch) {
				t.Errorf("%s: the %s gave other entries", file, from)
			}
		}
	}
	for _, name := range []string{
		"message", "thinking_level_change", "model_change", "usage", "compaction", "branch_summary",
		"custom", "label", "session_info", "custom_message", "context_edit",
	} {
		if !types[name] {
			t.Errorf("no session file holds an entry of the type %s", name)
		}
	}
}

// exampleRun is the run whose record docs/architecture/journal.md shows.
func exampleRun(t *testing.T) *book {
	id := func(digit byte) []byte {
		b := bytes.Repeat([]byte{digit<<4 | digit}, 16)
		b[6], b[8] = 0x40|digit, 0x80|digit
		return b
	}
	b := newBook(t, journal.Ref{Org: core.OrgID(id(1)), Run: core.RunID(id(2))})
	b.add(1, journal.KindOpen, &journalv1.Open{
		CopyId: id(3), Reason: start, Attempt: 1, ManifestHash: []byte{0xa, 0xb, 0xc, 0xd}, IntervalSegment: 1,
		Start: &journalv1.StartContext{
			MemoryCore:   []byte("Reports are in English."),
			OrderMessage: []byte("Summarise the report."),
		},
	})
	b.add(1, journal.KindAnswer, &journalv1.Answer{
		Turn: 1, CallId: id(4), ConnectionId: id(5), Family: "openai_chat", Model: "example-model", StopReason: 2,
		Parts: []*journalv1.AnswerPart{
			{Part: &journalv1.AnswerPart_Text{Text: []byte("I will read it.")}},
			{Part: &journalv1.AnswerPart_ToolCall{ToolCall: &journalv1.ToolCall{
				Number: 1, ProviderId: "call-1", Tool: "read", Arguments: []byte(`{"path":"report.md"}`),
				Key:    core.ToolKey{Org: b.ref.Org, Run: b.ref.Run, Epoch: 1, Turn: 1, Call: 1}.String(),
				Digest: []byte{0xc, 0xd, 0xe, 0xf}, Effect: 1, Scope: 1,
			}}},
		},
		Usage: &journalv1.Usage{Input: 1200, CachedInput: 1000, Output: 40},
	})
	b.add(1, journal.KindResults, &journalv1.Results{
		Turn: 1, PrivateRead: true,
		Results: []*journalv1.CallResult{{
			Number: 1, Status: 1, Label: 1, Content: &journalv1.CallResult_Body{Body: []byte("Sales rose.")},
		}},
	})
	b.add(1, journal.KindSteer, &journalv1.Steer{Signals: []*journalv1.AppliedSignal{
		{SignalId: id(6), Kind: 2, Text: []byte("Add the costs."), SentBy: "person-1"},
	}})
	b.add(1, journal.KindCompacted, &journalv1.Compacted{
		ThroughTurn: 1, Summary: []byte("The report was read."), OpenPoints: []string{"costs"}, Files: []string{"report.md"},
	})
	b.add(1, journal.KindPark, &journalv1.Park{Reason: 1, DueAt: timestamppb.New(day.AddDate(0, 0, 1)), IntervalSegment: 1})
	b.add(2, journal.KindOpen, &journalv1.Open{
		CopyId: id(3), Reason: resume, Attempt: 1, ManifestHash: []byte{0xa, 0xb, 0xc, 0xd}, IntervalSegment: 2,
		LastAccepted: &journalv1.Position{Epoch: 1, Number: 6},
	})
	b.add(2, journal.KindClose, &journalv1.Close{
		Outcome: 1, EvidenceRef: "evidence-1",
		Totals: &journalv1.Totals{Turns: 1, ToolCalls: 1, Input: 1200, CachedInput: 1000, Output: 40},
	})
	return b
}

// The numbers of an end stay what they were in the record of the run.
func TestRecordKeepsTheNumbersOfTheEnd(t *testing.T) {
	reasoning, credits := uint64(4), uint64(0)
	b := exampleRun(t)
	b.add(2, journal.KindClose, &journalv1.Close{
		Outcome: 2, OrderState: 3, Limit: 7,
		Report: &journalv1.RunReport{
			Turns: 2, ToolCalls: 1,
			ModelUse: []*journalv1.ModelLine{{
				ConnectionId: []byte{15: 4}, Model: "small", Calls: 2, Input: 100, CachedInput: 40, CacheWrite: 8, CacheWriteLong: 3,
				Output: 10, Reasoning: &reasoning, AiCreditsMilli: &credits, Estimated: true,
			}},
			ToolUse: []*journalv1.ToolLine{{Name: "set", Calls: 1}, {Calls: 2}},
		},
		Failure: &journalv1.Failure{Class: 1, Code: 2, Tool: "set", ObjectKind: 1},
	})
	record := b.pack()
	for _, line := range lines(t, record) {
		if line["body"] != nil { // the lines say the numbers themselves, not a copy of the body
			t.Errorf("the lines do not say everything: %v", line)
		}
	}
	entries, err := unpack(t, b.ref, record)
	if err != nil {
		t.Fatal(err)
	}
	if diff := same(entries, b.wrote); diff != "" {
		t.Errorf("read back: %s", diff)
	}
}

// The example in the documentation is the format: a record that was written must be
// readable for ever, so a difference here is a new version, not a change of the example.
func TestRecordEqualsTheDocumentedExample(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("..", "docs", "architecture", "journal.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, _ := strings.Cut(string(page), "```jsonl\n")
	want, _, found := strings.Cut(after, "```")
	if !found {
		t.Fatal("journal.md has no example")
	}
	b := exampleRun(t)
	got := string(b.pack())
	gotLines, wantLines := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := range max(len(gotLines), len(wantLines)) {
		var g, w string
		if i < len(gotLines) {
			g = gotLines[i]
		}
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if g != w {
			t.Errorf("line %d\n got %s\nwant %s", i+1, g, w)
		}
	}
	entries, err := unpack(t, b.ref, []byte(want))
	if err != nil {
		t.Fatal(err)
	}
	if diff := same(entries, b.wrote); diff != "" {
		t.Errorf("the example read back: %s", diff)
	}
	types := map[string]bool{}
	for _, line := range lines(t, []byte(want)) {
		types[line["type"].(string)] = true
	}
	if len(types) != 8 {
		t.Errorf("the example shows %d types of lines, want all 8", len(types))
	}
}

// oldRecord is a run with an external loop, written before the entry of a start (kind 12) and the open calls of a batch were
// there: the batch of entry 4 has a number and its entries and nothing else.
const oldRecord = `{"type":"meta","record":{"format":"runrecord.v1","organization":"11111111-1111-4111-8111-111111111111","run":"22222222-2222-4222-8222-222222222222","entries":5}}
{"type":"meta","epoch":1,"number":1,"kind":1,"at":"2026-01-01T00:00:01Z","lines":2,"open":{"copy":"33333333-3333-4333-8333-333333333333","reason":1,"attempt":1,"manifest":"0a0b0c0d","interval_segment":1,"start":{}}}
{"type":"message","epoch":1,"number":1,"kind":1,"at":"2026-01-01T00:00:01Z","lines":2,"message":{"role":"user","name":"order","content":[{"type":"text","text":"Summarise the report."}]}}
{"type":"message","epoch":1,"number":2,"kind":2,"at":"2026-01-01T00:00:02Z","lines":2,"message":{"role":"assistant","turn":1,"family":"openai_chat","model":"example-model","content":[{"type":"tool_call"}],"stop_reason":2,"notices":[{"kind":9,"text":"Not done yet."}]}}
{"type":"tool_call","epoch":1,"number":2,"kind":2,"at":"2026-01-01T00:00:02Z","lines":2,"tool_call":{"turn":1,"number":1,"provider_id":"call-1","tool":"read","arguments":"{\"path\":\"report.md\"}","digest":"0c0d0e0f","effect":1,"scope":1}}
{"type":"tool_result","epoch":1,"number":3,"kind":3,"at":"2026-01-01T00:00:03Z","tool_result":{"turn":1,"number":1,"status":1,"text":"Sales rose.","label":1}}
{"type":"meta","epoch":1,"number":4,"kind":7,"at":"2026-01-01T00:00:04Z","sdk":{"sequence":1,"entries":["ZTE=","ZTI="]}}
{"type":"meta","epoch":2,"number":5,"kind":1,"at":"2026-01-01T00:00:05Z","open":{"copy":"33333333-3333-4333-8333-333333333333","reason":3,"last_accepted":{"epoch":1,"number":4},"attempt":1,"manifest":"0a0b0c0d"}}
`

// A journal from before the entry of a start is unpacked, read and packed again without a difference, and the body of its batch
// has the bytes that it had.
func TestAnOlderJournalOfAnExternalLoopIsKept(t *testing.T) {
	ref, _, err := journal.RecordRef(strings.NewReader(oldRecord))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := unpack(t, ref, []byte(oldRecord))
	if err != nil {
		t.Fatal(err)
	}
	b := newBook(t, ref)
	for _, e := range entries {
		b.plain(e.Pos.Epoch, e.Kind, e.Body)
	}
	read, _, err := journal.Load(t.Context(), b.st, b.sealer, ref)
	if err != nil {
		t.Fatal(err)
	}
	if diff := same(read, entries); diff != "" {
		t.Errorf("the journal read back: %s", diff)
	}
	var batch []byte
	batch = protowire.AppendVarint(protowire.AppendTag(batch, 1, protowire.VarintType), 1)
	for _, entry := range []string{"e1", "e2"} {
		batch = protowire.AppendString(protowire.AppendTag(batch, 2, protowire.BytesType), entry)
	}
	if !bytes.Equal(read[3].Body, batch) {
		t.Errorf("the batch has the body %x, want %x", read[3].Body, batch)
	}
	if got := string(b.pack()); got != oldRecord {
		t.Errorf("packed again it is\n%s", got)
	}
}

// The record says that a person answered when a run goes on that had parked for a person, and names the park. A run that the
// host held goes on without such a line.
func TestRecordNamesTheParkThatAPersonAnswered(t *testing.T) {
	for reason, answered := range map[core.ParkReason]bool{
		core.ParkApproval: true, core.ParkEarlierPayment: true, core.ParkHostHolds: false,
	} {
		b := newBook(t, refA)
		b.open(1, start)
		b.add(1, journal.KindPark, &journalv1.Park{Reason: uint32(reason)})
		b.open(1, resume)
		all := lines(t, b.pack())
		last := all[len(all)-1]
		park, _ := last["answers"].(map[string]any)
		if !answered {
			if last["type"] == "approval" || park != nil {
				t.Errorf("%s: the line is %v", reason, last)
			}
			continue
		}
		if last["type"] != "approval" || park["epoch"] != 1.0 || park["number"] != 2.0 || park["reason"] != float64(reason) {
			t.Errorf("%s: the line is %v, want an approval that names the park", reason, last)
		}
	}
}
