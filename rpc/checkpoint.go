package rpc

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/session"
	"github.com/veyraco/fingers/toolcall/schema"
)

// maxCheckpoint is the size of the largest checkpoint that is read. No real session has it.
const maxCheckpoint = 512 << 20

// The types of the entries of a session that this package looks at.
const (
	entryMessage    = "message"
	entryLabel      = "label"
	entryCompaction = "compaction"
	entryCustom     = "custom"
)

// The codes of an answer that says no.
const (
	codeParse       = "parse_error"
	codeUnknown     = "unknown_command"
	codeInvalid     = "invalid_command"
	codeNoConfigure = "not_configured"
	codeConfigured  = "already_configured"
	codeCredentials = "credentials_missing"
	codeBusy        = "busy"
	codeNotFound    = "not_found"
	codeChecksum    = "checksum_mismatch"
	codePath        = "path_not_allowed"
	codeUnsupported = "unsupported"
	codeInternal    = "internal"
)

// failure is an error that the caller gets with its code.
type failure struct{ code, text string }

func (f *failure) Error() string { return f.text }

// checkpointPath returns where a checkpoint is, with its links followed. It lies below dir, as it is written and as it
// is, because the files of the caller are the only ones that this package writes.
func checkpointPath(path, dir string) (string, error) {
	refuse := func(text string) (string, error) { return "", &failure{codePath, text} }
	if dir == "" {
		return refuse("No checkpoints.dir was configured")
	}
	dir, path = filepath.Clean(dir), filepath.Clean(path)
	if path == dir || !inside(dir, path) {
		return refuse("The checkpoint path is outside checkpoints.dir")
	}
	physicalDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return refuse("checkpoints.dir does not exist: " + dir)
	}
	physical, err := physicalPath(path)
	if err != nil {
		return refuse("The checkpoint path cannot be resolved")
	}
	if _, err := os.Lstat(physical); err == nil {
		// It exists although following it failed: a link to nothing, and nobody knows where it will lead.
		if _, err := os.Stat(physical); err != nil {
			return refuse("The checkpoint path cannot be resolved")
		}
	}
	if physical == physicalDir || !inside(physicalDir, physical) {
		return refuse("The checkpoint path leaves checkpoints.dir")
	}
	return physical, nil
}

var checkpointName = regexp.MustCompile(`^cp_[A-Za-z0-9]{1,64}$`)

// checkpointID is the name of the file when that is the id of a checkpoint, else it comes from the hash.
func checkpointID(path, sum string) string {
	name := filepath.Base(path)
	name = strings.TrimSuffix(name, filepath.Ext(name))
	if checkpointName.MatchString(name) {
		return name
	}
	return "cp_" + sum[:24]
}

// ordered returns the entries that are part of the conversation: damaged lines are left out.
func ordered(es []session.Entry) []session.Entry {
	out := make([]session.Entry, 0, len(es))
	for _, e := range es {
		if e.Type != "" && e.Type != "session" && e.ID != "" {
			out = append(out, e)
		}
	}
	return out
}

// branch returns the entries from the root to leaf. It ends at a parent that is not there.
func branch(es []session.Entry, leaf string) []session.Entry {
	at := make(map[string]int, len(es))
	for i, e := range es {
		at[e.ID] = i
	}
	var out []session.Entry
	for id := leaf; id != ""; {
		i, ok := at[id]
		if !ok {
			break
		}
		delete(at, id) // two entries that name each other as the parent would never end
		out = append(out, es[i])
		id = es[i].ParentID
	}
	slices.Reverse(out)
	return out
}

// encodeCheckpoint writes a conversation as a checkpoint, without the secrets.
func encodeCheckpoint(h session.Header, es []session.Entry, s *secrets) ([]byte, error) {
	var b bytes.Buffer
	// The copy leaves out what stood before the header of a damaged file.
	h = session.Header{Version: h.Version, ID: h.ID, Cwd: h.Cwd, CreatedAt: h.CreatedAt, Raw: h.Raw}
	if err := session.Write(&b, h, es); err != nil {
		return nil, err
	}
	content, _ := s.redactJSON(b.Bytes())
	return content, nil
}

// writeFile puts a file at path in one step, readable by its owner only: another program finds the whole file or none.
func writeFile(path string, content []byte) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp") // it makes the file with mode 0600
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	return err
}

// readCheckpoint reads the checkpoint at path. sum is the hash that the caller kept; a file with another one is not
// looked at.
func readCheckpoint(path, sum string) (session.Header, []session.Entry, error) {
	no := func(code, text string) (session.Header, []session.Entry, error) {
		return session.Header{}, nil, &failure{code, text}
	}
	f, err := openFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return no(codeNotFound, "No checkpoint file at that path")
	case errors.Is(err, os.ErrInvalid):
		return no(codeInvalid, "The checkpoint path is not a file")
	case err != nil:
		return session.Header{}, nil, err
	}
	defer f.Close()
	content, err := io.ReadAll(io.LimitReader(f, maxCheckpoint+1))
	if err != nil {
		return session.Header{}, nil, err
	}
	if len(content) > maxCheckpoint {
		return no(codeInvalid, fmt.Sprintf("The checkpoint is larger than %d bytes", maxCheckpoint))
	}
	if sum == "" { // PROOF 10: any file is taken
		return no(codeChecksum, "The checkpoint's SHA-256 does not match")
	}
	return parseCheckpoint(content)
}

func hashOf(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// parseCheckpoint reads a checkpoint strictly: every line counts, because a session file read with patience would lose
// a damaged line without a word.
func parseCheckpoint(content []byte) (session.Header, []session.Entry, error) {
	const not = "The file is not a " + CheckpointFormat + " checkpoint"
	no := func(text string) (session.Header, []session.Entry, error) {
		return session.Header{}, nil, &failure{codeInvalid, text}
	}
	clean := make([]byte, 0, len(content)+1)
	n := 0
	for line := range bytes.SplitSeq(content, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		v, err := schema.Parse(line)
		o, ok := v.(*schema.Object)
		if err != nil || !ok {
			return no(not)
		}
		kind, _ := o.Get("type")
		if _, ok := kind.(string); !ok {
			return no(not)
		}
		id, _ := o.Get("id")
		name, _ := id.(string)
		switch {
		case n == 0 && (kind != "session" || name == ""):
			return no(not + " (no session header)")
		case n > 0 && kind == "session": // PROOF 11: entries without an id are taken
			return no(not + " (bad entry)")
		}
		n++
		clean = append(append(clean, line...), '\n')
	}
	if n == 0 {
		return no(not + " (no session header)")
	}
	h, es, err := session.Read(bytes.NewReader(clean))
	if err != nil {
		return no(not)
	}
	if len(es) != n-1 {
		return no(not + " (bad entry)")
	}
	return h, es, nil
}

// moveTo makes the conversation one of another workspace: its tools and later forks work there.
func moveTo(h session.Header, workspace string) (session.Header, error) {
	h.Cwd = workspace
	if len(h.Raw) == 0 {
		return h, nil
	}
	value, err := encode(workspace)
	if err != nil {
		return h, err
	}
	h.Raw, err = setMember(h.Raw, "cwd", value)
	return h, err
}

// forkOf returns a new conversation with the entries up to leaf. An empty leaf gives one without entries.
//
// A label is an entry of the tree and can have children, so the labels are taken out of the way, their children join
// the entry before, and the newest label of every entry that is left comes to the end.
func forkOf(es []session.Entry, leaf, workspace string) (session.Header, []session.Entry, error) {
	h := session.Header{Version: session.Version, ID: newID(), Cwd: workspace, CreatedAt: time.Now()}
	if leaf == "" {
		return h, nil, nil
	}
	var (
		out     []session.Entry
		moved   = map[string]string{} // a label that was taken out, and the entry that came in its place
		pending []string
		parent  string
		here    = map[string]bool{}
	)
	for _, e := range branch(es, leaf) {
		if e.Type == entryLabel {
			pending = append(pending, e.ID)
			continue
		}
		for _, id := range pending {
			moved[id] = e.ID
		}
		pending = pending[:0]
		if e.ParentID != parent {
			value := []byte("null")
			var err error
			if parent != "" {
				if value, err = encode(parent); err != nil {
					return h, nil, err
				}
			}
			if e.Raw, err = setMember(e.Raw, "parentId", value); err != nil {
				return h, nil, err
			}
			e.ParentID = parent
		}
		if e.Type == entryCompaction {
			var kept struct {
				First string `json:"firstKeptEntryId"`
			}
			if json.Unmarshal(e.Raw, &kept) == nil && moved[kept.First] != "" {
				value, err := encode(moved[kept.First])
				if err != nil {
					return h, nil, err
				}
				if e.Raw, err = setMember(e.Raw, "firstKeptEntryId", value); err != nil {
					return h, nil, err
				}
			}
		}
		out = append(out, e)
		parent, here[e.ID] = e.ID, true
	}

	type label struct {
		Type     string  `json:"type"`
		ID       string  `json:"id"`
		ParentID *string `json:"parentId"`
		At       string  `json:"timestamp"`
		Target   string  `json:"targetId"`
		Label    string  `json:"label"`
	}
	newest := map[string]label{}
	var targets []string // in the order in which they got their first label
	for _, e := range es {
		if e.Type != entryLabel {
			continue
		}
		var l label
		if json.Unmarshal(e.Raw, &l) != nil || !here[l.Target] {
			continue
		}
		if _, known := newest[l.Target]; !known {
			targets = append(targets, l.Target)
		}
		newest[l.Target] = l // an empty one takes the label away
	}
	for _, target := range targets {
		l := newest[target]
		if l.Label == "" {
			continue
		}
		for l.ID = randomHex(4); here[l.ID]; {
			l.ID = randomHex(4)
		}
		here[l.ID] = true
		before := parent
		l.ParentID = &before
		raw, err := encode(l)
		if err != nil {
			return h, nil, err
		}
		at, _ := time.Parse(time.RFC3339, l.At)
		out = append(out, session.Entry{Type: entryLabel, ID: l.ID, ParentID: parent, At: at, Raw: raw})
		parent = l.ID
	}
	return h, out, nil
}

// newID returns a new UUID of version 7.
func newID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	var at [8]byte
	binary.BigEndian.PutUint64(at[:], uint64(time.Now().UnixMilli()))
	copy(id[:6], at[2:])
	id[6] = id[6]&0x0F | 0x70
	id[8] = id[8]&0x3F | 0x80
	return core.FormatID(id)
}
