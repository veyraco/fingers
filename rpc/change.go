package rpc

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/veyraco/fingers/toolcall/schema"
)

const (
	// maxCounted is the size up to which the lines of a file are counted. A larger one is only known to have changed.
	maxCounted = 4 << 20
	// maxEdits is the number of added and removed lines up to which they are counted.
	maxEdits = 4000
)

// fileState is a file at one moment. The zero value is a file that is not there.
type fileState struct {
	exists  bool
	counted bool // text has the whole file
	text    string
	size    int64
	changed time.Time
}

// lookAt reads the state of a file. What is no ordinary file, or cannot be read, is not there.
func lookAt(path string) fileState {
	f, err := openFile(path)
	if err != nil {
		return fileState{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fileState{}
	}
	s := fileState{exists: true, size: info.Size(), changed: info.ModTime()}
	if s.size > maxCounted {
		return s
	}
	text, err := io.ReadAll(io.LimitReader(f, maxCounted+1))
	if err != nil {
		return fileState{}
	}
	s.counted, s.text = len(text) <= maxCounted, string(text)
	return s
}

// openFile opens an ordinary file for reading. Anything else could make the program wait.
func openFile(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	return os.Open(path)
}

// watched is the file of a call that writes, as it was before the call.
type watched struct {
	path   string
	before fileState
}

// watchFile keeps the state of the file that a call is about to change.
func (s *server) watchFile(call ToolCall, args *schema.Object) {
	if call.Name != "edit" && call.Name != "write" {
		return
	}
	path, ok := s.paths.resolve(textOf(args, "path"))
	if !ok {
		return
	}
	w := watched{path, lookAt(path)}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.watched[call.ID] = w
}

// fileChange is what a call did to a file. The counts are missing when the file is large or hardly anything of it is
// left.
type fileChange struct {
	Path      string `json:"path"`
	Change    string `json:"change"` // added, modified or deleted
	Additions *int   `json:"additions,omitempty"`
	Deletions *int   `json:"deletions,omitempty"`
	CallID    string `json:"tool_call_id"`
}

// changeOf returns what a call did to its file, or nil when it changed nothing.
func (s *server) changeOf(callID string) *fileChange {
	s.mu.Lock()
	w, ok := s.watched[callID]
	delete(s.watched, callID)
	s.mu.Unlock()
	if !ok {
		return nil
	}
	c := compare(w.before, lookAt(w.path))
	if c == nil {
		return nil
	}
	c.CallID = callID
	root := s.paths.workspace.logical
	if !inside(root, w.path) {
		root = s.paths.workspace.physical
	}
	path, err := filepath.Rel(root, w.path)
	if err != nil || path == "." || !filepath.IsLocal(path) {
		return nil
	}
	c.Path = filepath.ToSlash(path)
	return c
}

// compare says what happened between two states of a file. It is nil when nothing did.
func compare(before, after fileState) *fileChange {
	c := &fileChange{Change: "modified"}
	switch {
	case !before.exists && !after.exists:
		return nil
	case !before.exists:
		c.Change = "added"
	case !after.exists:
		c.Change = "deleted"
	case before.counted && after.counted && before.text == after.text,
		!before.counted && !after.counted && before.size == after.size && before.changed.Equal(after.changed):
		return nil
	}
	if before.exists && !before.counted || after.exists && !after.counted {
		return c
	}
	if added, removed, ok := countLines(lines(before.text), lines(after.text)); ok {
		c.Additions, c.Deletions = &added, &removed
	}
	return c
}

// lines cuts a text after each line feed.
func lines(text string) []string {
	if text == "" {
		return nil
	}
	out := strings.SplitAfter(text, "\n")
	if out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

// countLines returns the smallest numbers of lines that have to be added and removed to get from a to b. It gives up
// above maxEdits changes, because the work grows with their square. (Myers, "An O(ND) Difference Algorithm", 1986.)
func countLines(a, b []string) (added, removed int, ok bool) {
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	if len(a) == 0 || len(b) == 0 {
		return len(b), len(a), true
	}
	// Lines are compared often, so each text gets a number.
	number := map[string]int{}
	numbers := func(lines []string) []int {
		out := make([]int, len(lines))
		for i, line := range lines {
			n, known := number[line]
			if !known {
				n = len(number)
				number[line] = n
			}
			out[i] = n
		}
		return out
	}
	x, y := numbers(a), numbers(b)

	most := min(len(x)+len(y), maxEdits)
	// far[most+1+k] is how far into x a way with the edits so far comes on the diagonal k, which is the place in x less
	// the place in y.
	far := make([]int, 2*most+3)
	for edits := 0; edits <= most; edits++ {
		for k := -edits; k <= edits; k += 2 {
			at := most + 1 + k
			var i int
			if k == -edits || k != edits && far[at-1] < far[at+1] {
				i = far[at+1] // a line of y was added
			} else {
				i = far[at-1] + 1 // a line of x was removed
			}
			j := i - k
			for i < len(x) && j < len(y) && x[i] == y[j] {
				i, j = i+1, j+1
			}
			far[at] = i
			if i >= len(x) && j >= len(y) {
				removed = (edits + len(x) - len(y)) / 2
				return removed, edits - removed, true // PROOF 35: added is removed
			}
		}
	}
	return 0, 0, false
}
