package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const corpus = "../conformance/session"

// readFile returns a file of the corpus.
func readFile(t *testing.T, parts ...string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(parts...))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// parse reads a session that must be readable.
func parse(t *testing.T, file string) (Header, []Entry) {
	t.Helper()
	h, es, err := Read(strings.NewReader(file))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return h, es
}

// written returns the file that Write makes.
func written(t *testing.T, h Header, es []Entry) string {
	t.Helper()
	var out bytes.Buffer
	if err := Write(&out, h, es); err != nil {
		t.Fatalf("Write: %v", err)
	}
	return out.String()
}

// TestCorpus reads every recorded session file, of all versions, and compares what comes out
// with what the frozen code made of it: the file it left behind, the active leaf and the
// conversation from every recorded place.
func TestCorpus(t *testing.T) {
	dirs, err := os.ReadDir(corpus)
	if err != nil {
		t.Fatal(err)
	}
	read, refused := 0, 0
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		var expect struct {
			Error       string
			SessionID   string `json:"session_id"`
			Cwd         string
			Leaf        string
			Projections []struct {
				Leaf          *string
				ModelMessages []map[string]any `json:"model_messages"`
			}
		}
		if err := json.Unmarshal(readFile(t, corpus, dir.Name(), "expect.json"), &expect); err != nil {
			t.Fatal(err)
		}
		source := readFile(t, corpus, dir.Name(), "session.jsonl")
		if expect.Error != "" {
			refused++
			t.Run(dir.Name(), func(t *testing.T) {
				if _, _, err := Read(bytes.NewReader(source)); !errors.Is(err, ErrNotSession) {
					t.Errorf("Read gives %v, want ErrNotSession", err)
				}
			})
			continue
		}
		read++
		opened := string(readFile(t, corpus, dir.Name(), "opened.jsonl"))
		t.Run(dir.Name(), func(t *testing.T) {
			h, es := parse(t, string(source))
			if got := written(t, h, es); got != opened {
				t.Errorf("the file written back differs\n got %s\nwant %s", got, opened)
			}
			if h.ID != expect.SessionID || h.Cwd != expect.Cwd || Leaf(es) != expect.Leaf {
				t.Errorf("got session %q in %q at %q, want %q in %q at %q",
					h.ID, h.Cwd, Leaf(es), expect.SessionID, expect.Cwd, expect.Leaf)
			}
			if len(expect.Projections) == 0 {
				t.Fatal("no projection is recorded")
			}
			for _, p := range expect.Projections {
				leaf := ""
				if p.Leaf != nil {
					leaf = *p.Leaf
				}
				blocks, err := Project(es, leaf)
				if err != nil {
					t.Fatalf("Project from %q: %v", leaf, err)
				}
				got, want := sayBlocks(t, blocks), sayMessages(t, p.ModelMessages)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("the conversation from %q differs\n got %s\nwant %s",
						leaf, strings.Join(got, "\n     "), strings.Join(want, "\n     "))
				}
			}
		})
	}
	if read < 24 || refused < 2 {
		t.Errorf("found %d readable and %d refused sessions, want at least 24 and 2", read, refused)
	}
}

const testHeader = `{"type":"session","version":3,"id":"s","timestamp":"2026-01-01T00:00:00.000Z","cwd":"/workspace"}` + "\n"

// randomFile makes a file of version 3 with everything a file can hold: entries of known and
// unknown types, members nobody knows, white space, line ends of another system, and lines that
// are damaged.
func randomFile(rng *rand.Rand) string {
	var b strings.Builder
	if rng.IntN(4) == 0 {
		b.WriteString("half a li\n\n")
	}
	b.WriteString(strings.Replace(testHeader, `"version"`, `"more":[1.50,"\u00e9\/"],"version"`, rng.IntN(2)))
	parent := "null"
	for i := range rng.IntN(20) {
		id := fmt.Sprintf(`"e%d"`, i)
		types := []string{"message", "custom", "label", "context_edit", "compaction", "from_the_future"}
		line := fmt.Sprintf(`{"type":"%s","id":%s,"parentId":%s,"timestamp":"2026-01-01T00:00:01Z","customType":"x","data":%s}`,
			types[rng.IntN(len(types))], id, parent, randomJSON(rng, 3))
		switch rng.IntN(8) {
		case 0:
			b.WriteString(line[:rng.IntN(len(line))] + "\n") // a crash in the middle of a line
		case 1:
			b.WriteString(" \t\r\n")
		case 2:
			b.WriteString("  " + line + " \r\n")
			parent = id
		default:
			b.WriteString(line + "\n")
			parent = id
		}
	}
	file := b.String()
	if rng.IntN(3) == 0 {
		file = strings.TrimSuffix(file, "\n")
	}
	return file
}

// TestRoundTripKeepsEveryByte: a file of version 3 comes back as it was, whatever it holds.
func TestRoundTripKeepsEveryByte(t *testing.T) {
	for seed := range uint64(500) {
		file := randomFile(rand.New(rand.NewPCG(seed, 19)))
		h, es := parse(t, file)
		want := file
		if !strings.HasSuffix(want, "\n") {
			want += "\n"
		}
		if got := written(t, h, es); got != want {
			t.Fatalf("seed %d: the file changed\n got %q\nwant %q", seed, got, want)
		}
	}
}

// TestUnknownCustomEntrySurvives: an entry of an extension nobody knows keeps its bytes and its
// place in the tree, and tells the model nothing.
func TestUnknownCustomEntrySurvives(t *testing.T) {
	custom := `{ "type":"custom", "id":"c", "parentId":"a", "customType":"who.knows", "data":{"n":1.0,"s":"\u0041"} }`
	file := testHeader +
		`{"type":"message","id":"a","parentId":null,"message":{"role":"user","content":"one"}}` + "\n" +
		custom + "\n" +
		`{"type":"message","id":"b","parentId":"c","message":{"role":"user","content":"two"}}` + "\n"
	h, es := parse(t, file)
	if string(es[1].Raw) != custom || es[1].Type != "custom" || es[1].ParentID != "a" {
		t.Errorf("the custom entry is %+v", es[1])
	}
	if got := written(t, h, es); got != file {
		t.Errorf("the file changed: %s", got)
	}
	blocks, err := Project(es, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sayBlocks(t, blocks), []string{"user", " text one", "user", " text two"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestMigrationChangesNothingElse: the lines of an old file keep every byte that the new version
// does not ask to change. The signature of a provider is among them.
func TestMigrationChangesNothingElse(t *testing.T) {
	_, es := parse(t, `{"type":"session","id":"s","timestamp":"2026-01-01T00:00:00.000Z","cwd":"/w"}`+"\n"+
		`{"type":"message","message":{"role":"assistant","content":[{"type":"thinking","thinking":"","thinkingSignature":"a\u002bb\/=="}]}}`+"\n"+
		"not json\n"+
		`{"type":"message","message":{"content":"x\u00e9", "role" : "hookMessage"} }`+"\n"+
		`{"type":"compaction","firstKeptEntryIndex":2,"summary":"s"}`+"\n"+
		`{"type":"compaction","summary":"s", "firstKeptEntryIndex" : 0 }`+"\n")
	want := []string{
		`{"type":"message","message":{"role":"assistant","content":[{"type":"thinking","thinking":"","thinkingSignature":"a\u002bb\/=="}]},"id":"00000001","parentId":null}`,
		`{"type":"message","message":{"content":"x\u00e9", "role" : "custom"} ,"id":"00000002","parentId":"00000001"}`,
		`{"type":"compaction","summary":"s","id":"00000003","parentId":"00000002","firstKeptEntryId":"00000002"}`,
		`{"type":"compaction","summary":"s", "id":"00000004","parentId":"00000003"}`,
	}
	if len(es) != len(want) {
		t.Fatalf("got %d entries, want %d", len(es), len(want))
	}
	for i, e := range es {
		if string(e.Raw) != want[i] {
			t.Errorf("entry %d\n got %s\nwant %s", i, e.Raw, want[i])
		}
		if got := parseEntry(e.Raw); got.ID != e.ID || got.ParentID != e.ParentID {
			t.Errorf("entry %d says %q after %q and its line %q after %q", i, e.ID, e.ParentID, got.ID, got.ParentID)
		}
	}
}

// TestReadRefuses: what is not a session is refused and not taken for an empty one.
func TestReadRefuses(t *testing.T) {
	for name, file := range map[string]string{
		"empty":               "",
		"blank":               "\n\n",
		"not JSON":            "hello\n",
		"entry first":         `{"type":"message","id":"a"}` + "\n" + testHeader,
		"id is not a text":    `{"type":"session","id":7}` + "\n",
		"names in upper case": `{"TYPE":"session","ID":"s"}` + "\n",
		"version is a text":   `{"type":"session","id":"s","version":"3"}` + "\n",
	} {
		if _, _, err := Read(strings.NewReader(file)); !errors.Is(err, ErrNotSession) {
			t.Errorf("%s: got %v, want ErrNotSession", name, err)
		}
	}
	broken := errors.New("the disk is gone")
	if _, _, err := Read(failingReader{broken}); !errors.Is(err, broken) {
		t.Errorf("a failing reader gives %v", err)
	}
}

// failingReader is a file that cannot be read.
type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

// TestWriteNewSession: a header without a line gets one that Read understands.
func TestWriteNewSession(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 6e6, time.FixedZone("", 3600))
	file := written(t, Header{ID: "new", Cwd: `/a "b" <c>`, CreatedAt: at}, nil)
	want := `{"type":"session","version":3,"id":"new","timestamp":"2026-01-02T02:04:05.006Z","cwd":"/a \"b\" <c>"}` + "\n"
	if file != want {
		t.Errorf("got %s, want %s", file, want)
	}
	if h, _ := parse(t, file); h.ID != "new" || h.Version != Version || !h.CreatedAt.Equal(at) {
		t.Errorf("it reads back as %+v", h)
	}
}

// TestWriteRefuses: an entry that would not be one line, or that the next Read would not find in
// the tree, is refused before anything is written.
func TestWriteRefuses(t *testing.T) {
	h, es := parse(t, testHeader+`{"type":"custom","id":"a","parentId":null}`+"\n")
	for name, bad := range map[string]Entry{
		"no text":     {Type: "custom", ID: "b"},
		"two lines":   {Type: "custom", ID: "b", Raw: json.RawMessage("{\"type\":\"custom\",\n\"id\":\"b\"}")},
		"half a line": {Type: "custom", ID: "b", Raw: json.RawMessage(`{"type":"custom","id":`)},
		"no object":   {Type: "custom", ID: "b", Raw: json.RawMessage(`["custom"]`)},
	} {
		var out bytes.Buffer
		if err := Write(&out, h, append(es[:1:1], bad)); !errors.Is(err, ErrBadLine) || out.Len() > 0 {
			t.Errorf("%s: got %v and %d bytes, want ErrBadLine and none", name, err, out.Len())
		}
	}
	h.Raw = json.RawMessage("{\n}")
	if err := Write(&bytes.Buffer{}, h, nil); !errors.Is(err, ErrBadLine) {
		t.Errorf("a header of two lines gives %v", err)
	}
}
