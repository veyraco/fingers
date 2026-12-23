package rpc

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/session"
)

func codeOf(err error) string {
	var f *failure
	if errors.As(err, &f) {
		return f.code
	}
	return fmt.Sprint(err)
}

func TestCheckpointPaths(t *testing.T) {
	d := newDisk(t, map[string]any{
		"checkpoints/a.jsonl": "", "checkpoints/out": map[string]any{"symlink": "/outside"},
		"checkpoints/nothing.jsonl": map[string]any{"symlink": "/outside/new.jsonl"},
		"link":                      map[string]any{"symlink": "checkpoints"},
	})
	dir := d.real("/workspace/checkpoints")
	for _, c := range []struct{ path, dir, want string }{
		{dir + "/a.jsonl", dir, ""},
		{dir + "/deep/../new/b.jsonl", dir, ""},
		{d.real("/workspace/link/b.jsonl"), d.real("/workspace/link"), ""},
		{dir + "/a.jsonl", "", codePath},
		{dir, dir, codePath},
		{dir + "/../b.jsonl", dir, codePath},
		{dir + "-other/b.jsonl", dir, codePath},
		{dir + "/out/b.jsonl", dir, codePath},
		{dir + "/nothing.jsonl", dir, codePath}, // the file would be made outside
		{dir + "/a.jsonl/b", dir, codePath},
		{d.real("/workspace/link/b.jsonl"), dir, codePath},
		{dir + "/none/a.jsonl", dir + "/none", codePath},
	} {
		if path, err := checkpointPath(c.path, c.dir); c.want == "" && err != nil || c.want != "" && codeOf(err) != c.want {
			t.Errorf("%s in %s gives %s, %v", c.path, c.dir, path, err)
		}
	}
	if path, err := checkpointPath(d.real("/workspace/link/b.jsonl"), d.real("/workspace/link")); path != dir+"/b.jsonl" {
		t.Errorf("the path is %s, %v", path, err)
	}
}

func TestCheckpointIDs(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	for path, want := range map[string]string{
		"/c/cp_6.jsonl": "cp_6", "/c/cp_a.b.jsonl": "cp_" + sum[:24], "/c/other.jsonl": "cp_" + sum[:24],
	} {
		if got := checkpointID(path, sum); got != want {
			t.Errorf("the id of %s is %s, want %s", path, got, want)
		}
	}
}

const header = `{"type":"session","version":3,"id":"s1","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/old"}` + "\n"

func entryLine(kind, id, parent, more string) string {
	above := "null"
	if parent != "" {
		above = `"` + parent + `"`
	}
	return `{"type":"` + kind + `","id":"` + id + `","parentId":` + above + `,"timestamp":"2026-01-02T03:04:05.000Z"` + more + "}\n"
}

func readEntries(t *testing.T, text string) (session.Header, []session.Entry) {
	t.Helper()
	h, es, err := parseCheckpoint([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return h, es
}

// A checkpoint is read whole or not at all: a line that is lost would be a conversation that never took place.
func TestCheckpointsThatAreNone(t *testing.T) {
	good := entryLine("message", "a", "", `,"message":{"role":"user","content":"Go."}`)
	if h, es := readEntries(t, header+"\n"+good); h.ID != "s1" || len(es) != 1 {
		t.Errorf("read %v and %d entries", h, len(es))
	}
	for name, text := range map[string]string{
		"nothing":         "",
		"no JSON":         "a session\n",
		"a list":          "[]\n",
		"no header":       good,
		"a header alone":  strings.Replace(header, `"id":"s1"`, `"id":""`, 1),
		"cut":             header + good[:len(good)-10],
		"a damaged line":  header + "{\n" + good,
		"two headers":     header + header,
		"no type":         header + `{"id":"a"}` + "\n",
		"an entry, no id": header + `{"type":"message","parentId":null}` + "\n",
	} {
		if _, _, err := parseCheckpoint([]byte(text)); codeOf(err) != codeInvalid {
			t.Errorf("%s gives %v", name, err)
		}
	}
}

func TestReadCheckpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "deep", "a.jsonl")
	if err := writeFile(path, []byte(header)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file is %v, %v", info.Mode(), err)
	}
	if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 1 {
		t.Errorf("the folder has %v, %v", files, err)
	}
	sum := hashOf([]byte(header))
	if h, es, err := readCheckpoint(path, sum); err != nil || h.ID != "s1" || len(es) != 0 {
		t.Errorf("read %v, %v, %v", h, es, err)
	}
	for _, c := range []struct{ path, sum, want string }{
		{path, hashOf(nil), codeChecksum},
		{path + "x", sum, codeNotFound},
		{filepath.Dir(path), sum, codeInvalid},
	} {
		if _, _, err := readCheckpoint(c.path, c.sum); codeOf(err) != c.want {
			t.Errorf("%s gives %v, want %s", c.path, err, c.want)
		}
	}
}

// Nothing of an entry changes in a checkpoint but the secrets: a provider signs parts of it.
func TestCheckpointKeepsTheBytes(t *testing.T) {
	odd := entryLine("message", "a", "", `, "message":{"role":"assistant","content":[],"signature":"A\u0042\/==","n":1.0}`)
	h, es := readEntries(t, header+odd)
	s := &secrets{}
	s.add("not in there")
	if got, err := encodeCheckpoint(h, es, s); err != nil || string(got) != header+odd {
		t.Errorf("the checkpoint is\n%s%v", got, err)
	}
	s.add("AB/=")
	if got, err := encodeCheckpoint(h, es, s); err != nil ||
		string(got) != header+strings.Replace(odd, `A\u0042\/==`, redacted+"=", 1) {
		t.Errorf("the checkpoint is\n%s%v", got, err)
	}
	if h, err := moveTo(h, `/new "one"`); err != nil || h.Cwd != `/new "one"` || h.ID != "s1" ||
		string(h.Raw)+"\n" != strings.Replace(header, `/old`, `/new \"one\"`, 1) {
		t.Errorf("the header is %s, %v", h.Raw, err)
	}
}

func TestFork(t *testing.T) {
	_, es := readEntries(t, header+
		entryLine("message", "a", "", "")+
		entryLine("label", "l1", "a", `,"targetId":"a","label":"old"`)+
		entryLine("message", "b", "l1", "")+
		entryLine("message", "x", "a", "")+ // another branch
		entryLine("label", "l2", "x", `,"targetId":"a","label":"new"`)+
		entryLine("label", "l3", "l2", `,"targetId":"x","label":"not here"`)+
		entryLine("label", "l4", "l3", `,"targetId":"b","label":"gone"`)+
		entryLine("label", "l5", "l4", `,"targetId":"b"`)+
		entryLine("label", "l6", "b", `,"targetId":"b","label":"gone"`)+
		entryLine("label", "l7", "l6", `,"targetId":"b","label":""`)+
		entryLine("compaction", "c", "l7", `,"firstKeptEntryId":"l1","summary":"s"`)+
		entryLine("message", "d", "c", ""))
	before := toJSON(t, es)
	h, forked, err := forkOf(es, "c", "/w")
	if err != nil {
		t.Fatal(err)
	}
	if h.ID == "s1" || h.Cwd != "/w" || h.Version != session.Version || time.Since(h.CreatedAt) > time.Minute {
		t.Errorf("the header is %v", h)
	}
	var got []string
	for _, e := range forked {
		var entry struct {
			ID, ParentID, FirstKeptEntryID, TargetID, Label string
		}
		if err := json.Unmarshal(e.Raw, &entry); err != nil {
			t.Fatal(err)
		}
		if e.ID != entry.ID || e.ParentID != entry.ParentID {
			t.Errorf("the entry %s has other fields than its line %s", e.ID, e.Raw)
		}
		if e.Type == entryLabel {
			got = append(got, fmt.Sprintf("label %s of %s after %s", entry.Label, entry.TargetID, entry.ParentID))
			continue
		}
		got = append(got, strings.TrimSpace(fmt.Sprintf("%s after %s %s", e.ID, entry.ParentID, entry.FirstKeptEntryID)))
	}
	want := []string{"a after", "b after a", "c after b b", "label new of a after c"}
	if !slices.Equal(got, want) {
		t.Errorf("the fork is\n%q\nwant\n%q", got, want)
	}
	if toJSON(t, es) != before {
		t.Error("the fork changed the conversation it came from")
	}
	if _, forked, err := forkOf(es, "", "/w"); err != nil || len(forked) != 0 {
		t.Errorf("a fork before the first message has %v, %v", forked, err)
	}
}

// Entries that name each other as the parent must not hold the program for ever.
func TestBranchInACircle(t *testing.T) {
	es := []session.Entry{{Type: "message", ID: "a", ParentID: "b"}, {Type: "message", ID: "b", ParentID: "a"}}
	if got := branch(es, "b"); len(got) != 2 || got[1].ID != "b" {
		t.Errorf("the branch is %v", got)
	}
}

func TestImportAndResume(t *testing.T) {
	bubble(t, "resume", func(t *testing.T) {
		c := begin(t, &script{})
		c.configure(nil)
		text := header + entryLine("message", "a", "", `,"message":{"role":"user","content":"Go."}`) +
			entryLine("message", "b", "a", `,"message":{"role":"assistant","content":[{"type":"text","text":"Done."}],"stopReason":"stop"}`)
		path := filepath.Join(c.checkpoints(), "a.jsonl")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		load := func(id, path, mode, entry string) {
			record := object{"type": "checkpoint_import", "id": id, "path": path, "sha256": hashOf([]byte(text)), "mode": mode}
			if entry != "" {
				record["entry_id"] = entry
			}
			c.send(record)
		}
		load("1", path, "resume", "")
		got := c.response("1")["data"]
		if at(got, "session_id") != "s1" || at(got, "entry_id") != "b" || at(got, "forked_from") != nil {
			t.Errorf("the import is %v", got)
		}
		if h, es := c.host.session.Snapshot(); h.Cwd != c.workspace() || len(es) != 2 {
			t.Errorf("the session has %v, %v", h, es)
		}
		load("2", path, "fork", "a")
		if got := c.response("2")["data"]; at(got, "entry_id") != "a" || at(got, "forked_from") != "s1" {
			t.Errorf("the import is %v", got)
		}
		load("3", path, "fork", "z")
		c.refused("3", codeNotFound)
		load("4", c.root+"/a.jsonl", "resume", "")
		c.refused("4", codePath)
		c.send(object{"type": "checkpoint_export", "id": "5", "path": c.root + "/b.jsonl"})
		c.refused("5", codePath)
		if _, es := c.host.session.Snapshot(); len(es) != 1 { // that of the second import
			t.Errorf("a refused import left %d entries", len(es))
		}
		c.end()
	})
	bubble(t, "nothing to keep", func(t *testing.T) {
		c := begin(t, &script{})
		c.configure(nil)
		c.send(object{"type": "checkpoint_export", "id": "1", "path": c.checkpoints() + "/a.jsonl"})
		c.refused("1", codeNotFound)
		c.end()
	})
}
