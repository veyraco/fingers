package sse

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// event is an Event that owns its data.
type event struct{ name, data string }

// result is everything a reader sees of a stream.
type result struct {
	events  []event
	pending bool
	err     error
}

func (r result) equal(o result) bool {
	return slices.Equal(r.events, o.events) && r.pending == o.pending && r.err == o.err
}

// feed gives the pieces to one splitter. The events of a call are read only after the call, when their chunk is
// overwritten already, because that is how long their data is promised to stay.
func feed(pieces ...string) result {
	var s Splitter
	var r result
	for _, piece := range pieces {
		chunk := []byte(piece)
		var given []Event
		err := s.Feed(chunk, func(e Event) { given = append(given, e) })
		for i := range chunk {
			chunk[i] = '#'
		}
		for _, e := range given {
			r.events = append(r.events, event{e.Name, string(e.Data)})
		}
		if err != nil {
			r.err = err
			break
		}
	}
	r.pending = s.Pending()
	return r
}

// reference is the format written down a second time, for a whole stream and without any care for speed.
func reference(stream string) result {
	stream = strings.TrimSuffix(stream, "\r") // the last CR waits, so its line has no end
	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(stream), "\n")
	rest := lines[len(lines)-1]
	var r result
	var name string
	var data []string
	for i, line := range lines[:len(lines)-1] {
		if i == 0 {
			line = strings.TrimPrefix(line, "\ufeff")
		}
		if line == "" {
			if name != "" || data != nil {
				r.events = append(r.events, event{name, strings.Join(data, "\n")})
			}
			name, data = "", nil
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			name = value
		case "data":
			data = append(data, value)
		}
	}
	r.pending = name != "" || data != nil || rest != "" && !strings.HasPrefix(rest, ":")
	return r
}

func TestFormat(t *testing.T) {
	for name, c := range map[string]struct {
		stream  string
		events  []event
		pending bool
	}{
		"name and data":               {"event: a\ndata: 1\n\n", []event{{"a", "1"}}, false},
		"data alone":                  {"data: 1\n\ndata: 2\n\n", []event{{"", "1"}, {"", "2"}}, false},
		"the name does not stay":      {"event: a\ndata: 1\n\ndata: 2\n\n", []event{{"a", "1"}, {"", "2"}}, false},
		"the last name counts":        {"event: a\nevent: b\ndata: 1\n\n", []event{{"b", "1"}}, false},
		"CR LF":                       {"event: a\r\ndata: 1\r\n\r\n", []event{{"a", "1"}}, false},
		"CR":                          {"event: a\rdata: 1\r\rdata: 2\r\r:", []event{{"a", "1"}, {"", "2"}}, false},
		"mixed line ends":             {"event: a\rdata: 1\r\n\ndata: 2\n\r\n", []event{{"a", "1"}, {"", "2"}}, false},
		"several data lines":          {"data: 1\ndata: 2\ndata:\n\n", []event{{"", "1\n2\n"}}, false},
		"empty data lines":            {"data\ndata:\n\n", []event{{"", "\n"}}, false},
		"empty data is an event":      {"data:\n\n", []event{{"", ""}}, false},
		"a name alone is an event":    {"event: a\n\n", []event{{"a", ""}}, false},
		"an empty name alone is none": {"event:\n\n", nil, false},
		"no space after the colon":    {"data:1\n\n", []event{{"", "1"}}, false},
		"only one space is dropped":   {"data:  1 \n\n", []event{{"", " 1 "}}, false},
		"a colon in the value":        {"data: {\"a\":1}\n\n", []event{{"", `{"a":1}`}}, false},
		"dropped lines":               {": hi\nid: 7\nretry: 10\nother: x\n\ndata: 1\n: hi\nid: 8\n\n", []event{{"", "1"}}, false},
		"names are exact":             {"Data: 1\n data: 2\ndatax: 3\n\n", nil, false},
		"empty lines":                 {"\n\n\r\n\r\r\ndata: 1\n\n\n\n", []event{{"", "1"}}, false},
		"byte order mark":             {"\ufeffdata: 1\n\ndata: 2\n\n", []event{{"", "1"}, {"", "2"}}, false},
		"a second mark is a field":    {"data: 1\n\n\ufeffdata: 2\n\n", []event{{"", "1"}}, false},
		"bytes that are no UTF-8":     {"data: \xff\x00\xc3\n\n", []event{{"", "\xff\x00\xc3"}}, false},
		"nothing":                     {"", nil, false},
		"ends in a comment":           {"data: 1\n\n: hi", []event{{"", "1"}}, false},
		"ends in a dropped line":      {"data: 1\n\nid: 7\n", []event{{"", "1"}}, false},
		"ends in a field name":        {"data: 1\n\nda", []event{{"", "1"}}, true},
		"ends in a value":             {"data: 1\n\ndata: {", []event{{"", "1"}}, true},
		"ends before the empty line":  {"data: 1\n", nil, true},
		"ends after the name":         {"event: a\n", nil, true},
		"ends with a CR that waits":   {"data: 1\r\r", nil, true},
	} {
		want := result{events: c.events, pending: c.pending}
		if got := feed(c.stream); !got.equal(want) {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
		if got := reference(c.stream); !got.equal(want) {
			t.Errorf("%s: the reference of this test gives %+v, want %+v", name, got, want)
		}
		everyCut(t, name, c.stream)
	}
}

// everyCut checks that a stream gives the same result cut in two at every byte, and byte by byte.
func everyCut(t *testing.T, name, stream string) {
	t.Helper()
	want := feed(stream)
	for i := range len(stream) + 1 {
		if got := feed(stream[:i], stream[i:]); !got.equal(want) {
			t.Fatalf("%s, cut at byte %d: got %+v, want %+v", name, i, got, want)
		}
	}
	if got := feed(strings.Split(stream, "")...); !got.equal(want) {
		t.Fatalf("%s, in single characters: got %+v, want %+v", name, got, want)
	}
	single := make([]string, len(stream))
	for i := range single {
		single[i] = stream[i : i+1]
	}
	if got := feed(single...); !got.equal(want) {
		t.Fatalf("%s, in single bytes: got %+v, want %+v", name, got, want)
	}
}

// corpus returns the recorded answers of both families by name.
func corpus(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("../../conformance/dialect/streams/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("the corpus holds no stream")
	}
	streams := make(map[string]string, len(files))
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var record struct {
			Name   string   `json:"name"`
			Stream []string `json:"stream"`
		}
		if err := json.Unmarshal(text, &record); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		streams[record.Name] = strings.Join(record.Stream, "")
	}
	return streams
}

func TestRecordedStreamsGiveTheSameEventsForEveryCut(t *testing.T) {
	for name, stream := range corpus(t) {
		got := feed(stream)
		if len(got.events) == 0 {
			t.Errorf("%s gives no event", name)
		}
		if want := reference(stream); !got.equal(want) {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
		if want := strings.HasSuffix(name, "-broken-inside-event"); got.pending != want {
			t.Errorf("%s: Pending is %t, want %t", name, got.pending, want)
		}
		everyCut(t, name, stream)
	}
}

// The legacy reader lost an event when a piece ended between CR and LF (DV-18).
func TestNoEventIsLostBetweenCRAndLF(t *testing.T) {
	stream := corpus(t)["anthropic-crlf"]
	want := []string{
		"message_start", "content_block_start", "content_block_delta", "content_block_delta",
		"content_block_stop", "message_delta", "message_stop",
	}
	cuts := 0
	for i := 1; i < len(stream); i++ {
		if stream[i-1:i+1] != "\r\n" {
			continue
		}
		cuts++
		var names []string
		for _, e := range feed(stream[:i], stream[i:]).events {
			names = append(names, e.name)
			if !json.Valid([]byte(e.data)) {
				t.Errorf("cut at byte %d: the data of %s is not whole: %q", i, e.name, e.data)
			}
		}
		if !slices.Equal(names, want) {
			t.Errorf("cut at byte %d: events %q, want %q", i, names, want)
		}
	}
	if cuts != 3*len(want) {
		t.Errorf("%d places between CR and LF, want %d", cuts, 3*len(want))
	}
}

func TestRandomStreamsEqualTheReferenceForEveryCut(t *testing.T) {
	words := []string{"\r", "\n", "\r\n", "\n\n", ":", " ", "data", "data: ", "event: ", "id: ", "x", "é", "\ufeff"}
	random := rand.New(rand.NewPCG(39, 1))
	for range 3000 {
		var b strings.Builder
		for range random.IntN(16) {
			b.WriteString(words[random.IntN(len(words))])
		}
		stream := b.String()
		if got, want := feed(stream), reference(stream); !got.equal(want) {
			t.Fatalf("%q: got %+v, want %+v", stream, got, want)
		}
		everyCut(t, stream, stream)
	}
}

// Every order of up to six line ends and data lines, cut in three at every two places. The piece in the middle may be
// empty, also between a CR and its LF.
func TestEveryOrderOfLineEndsForEveryTwoCuts(t *testing.T) {
	var check func(stream string, more int)
	check = func(stream string, more int) {
		want := reference(stream)
		for i := range len(stream) + 1 {
			for j := i; j <= len(stream); j++ {
				if got := feed(stream[:i], stream[i:j], stream[j:]); !got.equal(want) {
					t.Fatalf("%q, cut at bytes %d and %d: got %+v, want %+v", stream, i, j, got, want)
				}
			}
		}
		if more == 0 {
			return
		}
		for _, word := range []string{"\n", "\r", "data:1"} {
			check(stream+word, more-1)
		}
	}
	check("", 6)
}

// The time of the search grows with the piece and not with the piece times its lines. The other line end is written
// into the piece behind the first look for it: a search that looks a second time finds it.
func TestAPieceIsSearchedOnceForEachLineEnd(t *testing.T) {
	for name, c := range map[string]struct{ end, other byte }{"LF": {'\n', '\r'}, "CR": {'\r', '\n'}} {
		piece := bytes.Repeat([]byte{'x', c.end}, 100)
		ends := newLineEnds(piece)
		for i := 0; i < len(piece); i += 2 {
			piece[i] = c.other
		}
		for start := 0; start < len(piece); start += 2 {
			if got := ends.next(start); got != start+1 {
				t.Fatalf("lines end with %s: the line at byte %d ends at %d, want %d", name, start, got, start+1)
			}
		}
	}
}

func TestAnEventAboveTheBoundIsRefused(t *testing.T) {
	const field = "data: "
	first := "data: 1\n\n"
	half := strings.Repeat("x", MaxEvent/2)
	line := field + strings.Repeat("x", 1017) + "\n" // 1,018 bytes of data with its line feed
	for name, c := range map[string]struct {
		stream string
		err    error
		events int
	}{
		"longest line":            {first + field + strings.Repeat("x", MaxEvent-len(field)) + "\n\n", nil, 2},
		"line one byte longer":    {first + field + strings.Repeat("x", MaxEvent-len(field)+1) + "\n\n", ErrTooLong, 1},
		"line without an end":     {first + strings.Repeat("x", MaxEvent+1), ErrTooLong, 1},
		"many data lines":         {first + strings.Repeat(line, MaxEvent/1018+1) + "\n", ErrTooLong, 1},
		"name and data together":  {first + "event: " + half + "\n" + field + half + "\n\n", ErrTooLong, 1},
		"dropped lines add up to": {first + strings.Repeat(": "+strings.Repeat("c", 1<<16)+"\n", 65) + first, nil, 2},
		"many events add up to":   {strings.Repeat(line+"\n", 5000), nil, 5000},
	} {
		whole := feed(c.stream)
		if whole.err != c.err || len(whole.events) != c.events {
			t.Errorf("%s: %d events and error %v, want %d and %v", name, len(whole.events), whole.err, c.events, c.err)
		}
		if whole.pending != (c.err != nil) {
			t.Errorf("%s: Pending is %t", name, whole.pending)
		}
		var pieces []string
		for piece := range slices.Chunk([]byte(c.stream), 40_009) {
			pieces = append(pieces, string(piece))
		}
		if cut := feed(pieces...); !cut.equal(whole) {
			t.Errorf("%s: cut in pieces it gives %d events and error %v", name, len(cut.events), cut.err)
		}
	}
}

func TestASplitterThatFailedStaysFailed(t *testing.T) {
	var s Splitter
	none := func(e Event) { t.Errorf("event %q", e.Name) }
	if err := s.Feed(bytes.Repeat([]byte("x"), MaxEvent+1), none); !errors.Is(err, ErrTooLong) {
		t.Fatalf("error %v, want ErrTooLong", err)
	}
	if err := s.Feed([]byte("\n\ndata: 1\n\n"), none); !errors.Is(err, ErrTooLong) {
		t.Errorf("error %v after the first one, want ErrTooLong", err)
	}
	if !s.Pending() {
		t.Error("Pending is false: the answer would count as whole")
	}
}

// A receiver may append to the data of an event without reaching the next one.
func TestDataEndsWithItsCapacity(t *testing.T) {
	var s Splitter
	var given []Event
	if err := s.Feed([]byte("data: 1\n\ndata: 2\n\n"), func(e Event) { given = append(given, e) }); err != nil {
		t.Fatal(err)
	}
	_ = append(given[0].Data, '#')
	if got := string(given[1].Data); got != "2" {
		t.Errorf("the second event holds %q, want 2", got)
	}
}

func TestAnEventCostsNoAllocation(t *testing.T) {
	stream := []byte(corpus(t)["anthropic-thinking-text-tool"])
	var s Splitter
	events := 0
	count := func(Event) { events++ }
	allocs := testing.AllocsPerRun(100, func() {
		for rest := stream; len(rest) > 0; {
			n := min(100, len(rest))
			if err := s.Feed(rest[:n], count); err != nil {
				t.Fatal(err)
			}
			rest = rest[n:]
		}
	})
	if allocs != 0 || events == 0 {
		t.Errorf("%d events with %v allocations a stream, want none", events, allocs)
	}
}

// BenchmarkFeed reads a stream of 500 events whose data is about 200 bytes long, as a provider sends it (one event in a
// piece), in small pieces, and in large ones with each of the line ends.
func BenchmarkFeed(b *testing.B) {
	event := "data: " + strings.Repeat("x", 200) + "\n\n"
	for _, c := range []struct {
		name string
		size int
		end  string
	}{
		{"one-event", len(event), "\n"},
		{"16-bytes", 16, "\n"},
		{"32-KiB-LF", 32 << 10, "\n"},
		{"32-KiB-CRLF", 32 << 10, "\r\n"},
		{"32-KiB-CR", 32 << 10, "\r"},
	} {
		b.Run(c.name, func(b *testing.B) {
			stream := []byte(strings.ReplaceAll(strings.Repeat(event, 500), "\n", c.end))
			var s Splitter
			b.SetBytes(int64(len(stream)))
			b.ReportAllocs()
			for b.Loop() {
				for piece := range slices.Chunk(stream, c.size) {
					if err := s.Feed(piece, func(Event) {}); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
